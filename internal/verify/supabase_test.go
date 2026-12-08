package verify

import (
	"context"
	"strings"
	"testing"
)

func TestSupabasePreludeCreatesOnlyWhatTheDumpLacks(t *testing.T) {
	publicOnly := strings.Join([]string{
		"; Dumped from database version: 17.6",
		"5; 2615 2200 SCHEMA - public pg_database_owner",
		"301; 1259 17001 TABLE public profiles postgres",
	}, "\n")
	sql, warnings := supabasePrelude(publicOnly)
	if !strings.Contains(sql, "DROP SCHEMA public;") {
		t.Fatal("a dump that creates public needs the empty schema dropped first")
	}
	if strings.Contains(supabaseSQL(t, "1; 1259 1 TABLE public x y"), "DROP SCHEMA") {
		t.Fatal("public dropped although the dump does not create it")
	}
	for _, want := range []string{"'authenticated'", "CREATE SCHEMA extensions;", `CREATE EXTENSION "pgcrypto" WITH SCHEMA extensions;`, "CREATE SCHEMA auth;", "CREATE FUNCTION auth.uid()", "CREATE FUNCTION auth.jwt()", "CREATE TABLE auth.users (id uuid PRIMARY KEY);"} {
		if !strings.Contains(sql, want) {
			t.Fatalf("prelude lacks %q:\n%s", want, sql)
		}
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "-n auth") {
		t.Fatalf("missing auth.users should warn, got %q", warnings)
	}

	withUsers := publicOnly + "\n302; 1259 16500 TABLE auth users supabase_auth_admin\n303; 1255 16400 FUNCTION auth uid() supabase_auth_admin\n4; 2615 16390 SCHEMA - extensions postgres\n"
	sql, warnings = supabasePrelude(withUsers)
	if len(warnings) != 0 {
		t.Fatalf("dump with auth.users should not warn: %q", warnings)
	}
	for _, unwanted := range []string{"CREATE TABLE auth.users", "CREATE FUNCTION auth.uid()", "CREATE SCHEMA extensions", "CREATE EXTENSION"} {
		if strings.Contains(sql, unwanted) {
			t.Fatalf("prelude repeats %q that the dump creates:\n%s", unwanted, sql)
		}
	}
	if !strings.Contains(sql, "CREATE SCHEMA auth;") || !strings.Contains(sql, "CREATE FUNCTION auth.role()") {
		t.Fatalf("prelude should still create what is missing:\n%s", sql)
	}
	ownAuth := withUsers + "6; 2615 16380 SCHEMA - auth supabase_admin\n"
	sql, warnings = supabasePrelude(ownAuth)
	if strings.Contains(sql, "auth.") || len(warnings) != 0 {
		t.Fatalf("a dump with its own auth schema must not get auth objects first:\n%s %q", sql, warnings)
	}
	if !strings.Contains(sql, "'authenticated'") {
		t.Fatal("roles are still needed")
	}
	_, warnings = supabasePrelude(strings.Replace(ownAuth, "TABLE auth users", "TABLE auth sessions", 1))
	if len(warnings) != 1 {
		t.Fatal("an auth schema without users should still warn")
	}
	// A table that merely starts with "users" is not auth.users.
	if listed("1; 1259 1 TABLE auth users_archive x", "TABLE", "auth", "users") {
		t.Fatal("prefix match accepted")
	}
}

func TestConfigAcceptsOnlyKnownCompatibility(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Compatibility = CompatibilitySupabase
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.Compatibility = "firebase"
	if err := cfg.Validate(); err == nil {
		t.Fatal("unknown compatibility accepted")
	}
}

func TestSupabaseModeRunsPreludeBeforeRestore(t *testing.T) {
	for _, mode := range []string{"", CompatibilitySupabase} {
		backup, work := fakeBackup(t)
		d := &fakeDocker{queryOutput: "t\n"}
		cfg := DefaultConfig()
		cfg.Compatibility = mode
		cfg.Checks = []Check{{Name: "rows", SQL: "SELECT true"}}
		report := (Runner{Docker: d, WorkDir: work}).Run(context.Background(), backup, cfg)
		prelude, restore := -1, -1
		for i, call := range d.calls {
			joined := strings.Join(call, " ")
			if strings.Contains(joined, "CREATE SCHEMA auth;") {
				prelude = i
			}
			if strings.Contains(joined, "pg_restore --username") {
				restore = i
			}
		}
		if mode == "" && (prelude != -1 || report.Compatibility != "") {
			t.Fatal("plain mode must not touch the database before restore")
		}
		if mode == CompatibilitySupabase && (prelude == -1 || prelude > restore || report.Compatibility != CompatibilitySupabase) {
			t.Fatalf("prelude at %d, restore at %d, report %q", prelude, restore, report.Compatibility)
		}
		bypass := false
		for _, call := range d.calls {
			bypass = bypass || strings.Contains(strings.Join(call, " "), "restivra_verifier BYPASSRLS")
		}
		if bypass != (mode == CompatibilitySupabase) {
			t.Fatalf("mode %q: verifier BYPASSRLS = %v", mode, bypass)
		}
		if report.Status != "passed" {
			t.Fatalf("mode %q: %+v", mode, report)
		}
	}
}

func supabaseSQL(t *testing.T, listing string) string {
	t.Helper()
	sql, _ := supabasePrelude(listing)
	return sql
}
