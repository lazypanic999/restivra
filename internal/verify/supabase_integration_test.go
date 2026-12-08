package verify

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A small stand-in for a Supabase project: roles, an auth schema with users and
// auth.uid(), extensions in their own schema, and public tables that reference
// auth.users, call auth.uid() in RLS policies and fill a profile from a trigger.
const supabaseFixture = `
CREATE ROLE anon NOLOGIN; CREATE ROLE authenticated NOLOGIN; CREATE ROLE supabase_auth_admin NOLOGIN;
CREATE SCHEMA extensions; CREATE EXTENSION pgcrypto WITH SCHEMA extensions;
CREATE SCHEMA auth AUTHORIZATION supabase_auth_admin;
CREATE TABLE auth.users (id uuid PRIMARY KEY, email varchar(255), encrypted_password varchar(255), created_at timestamptz DEFAULT now());
CREATE FUNCTION auth.uid() RETURNS uuid LANGUAGE sql STABLE AS $$ SELECT nullif(current_setting('request.jwt.claim.sub', true), '')::uuid $$;
CREATE TABLE public.profiles (id uuid PRIMARY KEY REFERENCES auth.users(id) ON DELETE CASCADE, display_name text);
CREATE TABLE public.trips (id uuid PRIMARY KEY DEFAULT extensions.gen_random_uuid(), owner_id uuid NOT NULL REFERENCES auth.users(id), place text NOT NULL);
ALTER TABLE public.trips ENABLE ROW LEVEL SECURITY;
CREATE POLICY trips_owner ON public.trips FOR ALL TO authenticated USING (auth.uid() = owner_id) WITH CHECK (auth.uid() = owner_id);
GRANT SELECT, INSERT ON public.trips TO authenticated;
CREATE FUNCTION public.handle_new_user() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = '' AS $$ BEGIN INSERT INTO public.profiles(id) VALUES (new.id); RETURN new; END $$;
CREATE TRIGGER on_auth_user_created AFTER INSERT ON auth.users FOR EACH ROW EXECUTE FUNCTION public.handle_new_user();
INSERT INTO auth.users(id, email) VALUES ('11111111-1111-4111-8111-111111111111', 'ada@example.com'), ('22222222-2222-4222-8222-222222222222', 'deniz@example.com');
INSERT INTO public.trips(owner_id, place) VALUES ('11111111-1111-4111-8111-111111111111', 'Rome'), ('22222222-2222-4222-8222-222222222222', 'Izmir'), ('22222222-2222-4222-8222-222222222222', 'Kars');
`

func TestIntegrationSupabaseCompatibility(t *testing.T) {
	if os.Getenv("RESTIVRA_INTEGRATION") != "1" {
		t.Skip("set RESTIVRA_INTEGRATION=1; docker pull " + Image)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	d := Docker{}
	id := make([]byte, 8)
	if _, err := rand.Read(id); err != nil {
		t.Fatal(err)
	}
	name := "restivra-supabase-fixture-" + hex.EncodeToString(id)
	defer func() {
		clean, stop := context.WithTimeout(context.Background(), 20*time.Second)
		defer stop()
		if _, err := d.Run(clean, nil, "rm", "--force", "--volumes", name); err != nil {
			t.Error("fixture cleanup failed")
		}
	}()
	if _, err := d.Run(ctx, nil, "run", "--detach", "--name", name, "--network", "none", "--memory", "512m", "--cpus", "1", "--pids-limit", "128", "--env", "POSTGRES_HOST_AUTH_METHOD=trust", Image); err != nil {
		t.Fatal("fixture start failed; ensure Docker and image are available")
	}
	for {
		_, err := d.Run(ctx, nil, "exec", name, "sh", "-c", `test "$(cat /proc/1/comm)" = postgres && pg_isready -q -U postgres`)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("fixture readiness timed out")
		}
		time.Sleep(250 * time.Millisecond)
	}
	if _, err := d.Run(ctx, nil, "exec", name, "psql", "-X", "-U", "postgres", "-v", "ON_ERROR_STOP=1", "-c", supabaseFixture); err != nil {
		t.Fatal("fixture schema failed")
	}
	dir := t.TempDir()
	dump := func(file string, args ...string) string {
		out, err := d.Run(ctx, nil, append([]string{"exec", name, "pg_dump", "-U", "postgres", "-Fc"}, append(args, "postgres")...)...)
		if err != nil {
			t.Fatalf("fixture dump %s failed", file)
		}
		path := filepath.Join(dir, file)
		if err := os.WriteFile(path, []byte(out), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	withAuth := dump("with-auth.dump", "-n", "public", "-n", "auth")
	publicOnly := dump("public-only.dump", "-n", "public")

	checks := []Check{
		{Name: "trips restored", SQL: "SELECT count(*) = 3 FROM public.trips"},
		{Name: "profiles came with users", SQL: "SELECT count(*) = 2 FROM public.profiles"},
		{Name: "policy kept", SQL: "SELECT count(*) = 1 FROM pg_policies WHERE tablename = 'trips' AND 'authenticated' = ANY(roles)"},
	}
	for _, tc := range []struct {
		name, backup, mode, status, restore string
		warns                               bool
	}{
		{"plain mode cannot restore a Supabase dump", withAuth, "", "failed", "failed", false},
		{"supabase mode restores public and auth", withAuth, CompatibilitySupabase, "passed", "passed", false},
		{"supabase mode explains a dump without auth", publicOnly, CompatibilitySupabase, "failed", "failed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.TimeoutSeconds = 90
			cfg.Compatibility = tc.mode
			cfg.Checks = checks
			report := (Runner{WorkDir: filepath.Join(dir, "snapshots")}).Run(ctx, tc.backup, cfg)
			if report.Status != tc.status || report.RestoreStatus != tc.restore || report.CleanupStatus != "passed" {
				t.Fatalf("unexpected result: %+v", report)
			}
			warned := strings.Contains(strings.Join(report.Warnings, "\n"), "no auth.users table")
			if warned != tc.warns {
				t.Fatalf("auth.users warning = %v, want %v: %q", warned, tc.warns, report.Warnings)
			}
			if tc.status == "passed" {
				for _, check := range report.Checks {
					if check.Status != "passed" {
						t.Fatalf("check %q: %+v", check.Name, check)
					}
				}
			}
		})
	}
}
