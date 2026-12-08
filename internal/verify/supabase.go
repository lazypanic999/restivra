package verify

import (
	"regexp"
	"strings"
)

// CompatibilitySupabase prepares a plain postgres:17 database so that a dump of
// a Supabase project's own schemas can be restored into it. Supabase tables
// usually reference auth.users, RLS policies call auth.uid() and name roles
// such as authenticated. None of those exist in the upstream image.
const CompatibilitySupabase = "supabase"

var supabaseRoles = []string{"anon", "authenticated", "service_role", "authenticator", "supabase_admin", "supabase_auth_admin", "supabase_storage_admin", "dashboard_user"}

// The archive listing names every object the dump will create. Anything the
// dump creates itself is left out of the prelude, because pg_restore runs with
// --exit-on-error and a second CREATE would stop the restore.
func listed(listing, kind, schema, name string) bool {
	pattern := `(?m)^\d+; \d+ \d+ ` + regexp.QuoteMeta(kind) + ` ` + regexp.QuoteMeta(schema) + ` ` + regexp.QuoteMeta(name) + `( |$)`
	return regexp.MustCompile(pattern).MatchString(listing)
}

// supabasePrelude returns the SQL to run before pg_restore and any warnings to
// add to the report. It is a pure function of the archive listing.
func supabasePrelude(listing string) (string, []string) {
	var sql strings.Builder
	var warnings []string
	sql.WriteString("DO $restivra$ DECLARE r text; BEGIN FOREACH r IN ARRAY ARRAY['")
	sql.WriteString(strings.Join(supabaseRoles, "','"))
	sql.WriteString("'] LOOP IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = r) THEN EXECUTE format('CREATE ROLE %I NOLOGIN NOINHERIT', r); END IF; END LOOP; END $restivra$;\n")
	sql.WriteString("ALTER ROLE service_role BYPASSRLS;\n")
	if listed(listing, "SCHEMA", "-", "public") {
		// pg_dump -n public writes CREATE SCHEMA public. The new database's
		// public schema is still empty, so it is dropped for the dump to create.
		sql.WriteString("DROP SCHEMA public;\n")
	}
	if !listed(listing, "SCHEMA", "-", "extensions") {
		sql.WriteString("CREATE SCHEMA extensions;\n")
		for _, extension := range []string{"pgcrypto", "uuid-ossp"} {
			if !listed(listing, "EXTENSION", "-", extension) {
				sql.WriteString(`CREATE EXTENSION "` + extension + `" WITH SCHEMA extensions;` + "\n")
			}
		}
	}
	missingUsers := "Supabase compatibility: the dump has no auth.users table. Foreign keys to auth.users fail on restore unless the dump includes the auth schema (pg_dump -n public -n auth)."
	if listed(listing, "SCHEMA", "-", "auth") {
		// The dump brings its own auth schema; objects cannot be added to it
		// before pg_restore creates it.
		if !listed(listing, "TABLE", "auth", "users") {
			warnings = append(warnings, missingUsers)
		}
		return sql.String(), warnings
	}
	sql.WriteString("CREATE SCHEMA auth;\n")
	// Outside a request there are no JWT claims, so these return NULL, as they
	// do for a direct database connection on Supabase.
	functions := []struct{ name, body string }{
		{"uid()", "CREATE FUNCTION auth.uid() RETURNS uuid LANGUAGE sql STABLE AS $f$ SELECT nullif(coalesce(nullif(current_setting('request.jwt.claim.sub', true), ''), (nullif(current_setting('request.jwt.claims', true), '')::jsonb ->> 'sub')), '')::uuid $f$;"},
		{"role()", "CREATE FUNCTION auth.role() RETURNS text LANGUAGE sql STABLE AS $f$ SELECT coalesce(nullif(current_setting('request.jwt.claim.role', true), ''), (nullif(current_setting('request.jwt.claims', true), '')::jsonb ->> 'role')) $f$;"},
		{"email()", "CREATE FUNCTION auth.email() RETURNS text LANGUAGE sql STABLE AS $f$ SELECT coalesce(nullif(current_setting('request.jwt.claim.email', true), ''), (nullif(current_setting('request.jwt.claims', true), '')::jsonb ->> 'email')) $f$;"},
		{"jwt()", "CREATE FUNCTION auth.jwt() RETURNS jsonb LANGUAGE sql STABLE AS $f$ SELECT coalesce(nullif(current_setting('request.jwt.claim', true), ''), nullif(current_setting('request.jwt.claims', true), ''))::jsonb $f$;"},
	}
	for _, function := range functions {
		if !listed(listing, "FUNCTION", "auth", function.name) {
			sql.WriteString(function.body + "\n")
		}
	}
	if !listed(listing, "TABLE", "auth", "users") {
		sql.WriteString("CREATE TABLE auth.users (id uuid PRIMARY KEY);\n")
		warnings = append(warnings, missingUsers)
	}
	return sql.String(), warnings
}
