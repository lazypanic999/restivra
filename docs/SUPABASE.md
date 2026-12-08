# Supabase projects

Supabase runs PostgreSQL, so its dumps restore into Postgres 17 like any other.
What a plain `postgres:17` image lacks is the part around your tables. Supabase
tables usually reference `auth.users`, RLS policies call `auth.uid()` and name
roles such as `authenticated`, and column defaults live in the `extensions`
schema. With `--exit-on-error`, the first missing piece stops the restore.

Set the project's **Database** field to **Supabase** (`"compatibility": "supabase"`
in the project config). Before `pg_restore`, Restivra then creates in the
throwaway database:

- the roles `anon`, `authenticated`, `service_role`, `authenticator`,
  `supabase_admin`, `supabase_auth_admin`, `supabase_storage_admin` and
  `dashboard_user`, without login;
- the `extensions` schema with `pgcrypto` and `uuid-ossp`;
- when the dump has no `auth` schema of its own: the schema, `auth.uid()`,
  `auth.role()`, `auth.email()` and `auth.jwt()`, which return NULL as they do
  outside an API request, and an empty `auth.users (id uuid)` table.

It reads the archive's table of contents first and skips anything the dump
creates itself.

In this mode the read-only role that runs your checks also has `BYPASSRLS`.
Supabase keeps RLS on every table with policies written for API roles, so
without it `SELECT count(*)` sees no rows.

## Taking the dump

Your Postgres version must be 17 (Settings, Infrastructure in the Supabase
dashboard), and so must the `pg_dump` you run. Use the session pooler or the
direct connection string from Connect in the dashboard:

```sh
pg_dump "postgresql://postgres.<project-ref>:<password>@aws-0-<region>.pooler.supabase.com:5432/postgres" \
  -Fc -n public -n auth -f "supabase-$(date +%F).dump"
```

- `-n public -n auth` takes your tables and the users they point at. The dump
  then holds your users' e-mail addresses and password hashes, as any useful
  backup of a Supabase app does. Keep it where you keep your other backups.
- With `-n public` alone, foreign keys to `auth.users` fail on restore. The
  report says why.
- Add `-n storage` if your tables reference `storage.objects`. File contents
  are not in the database and are not tested.
- Do not use `supabase db dump`: it writes plain SQL, and Restivra reads only
  custom-format archives.

## A first set of checks

```sql
SELECT count(*) > 0 FROM auth.users
SELECT NOT EXISTS (SELECT 1 FROM public.profiles p LEFT JOIN auth.users u ON u.id = p.id WHERE u.id IS NULL)
SELECT max(updated_at) > now() - interval '26 hours' FROM public.trips
```

## What it does not prove

A passing run means your schemas and rows restore into Postgres 17 and your
checks hold. It does not test Supabase's API, Auth, Storage, Realtime or Edge
Functions, the extensions Supabase adds beyond `pgcrypto` and `uuid-ossp`
(a dump that creates `pg_graphql`, `pg_net`, `pgsodium`, `vector` or similar
fails with `extension_unavailable`), or that your policies behave as they do
behind the API. A restore into a new Supabase project remains the full test.

If a Supabase dump fails in this mode for a reason not listed here, please open
an issue with the report's error code and stage.
