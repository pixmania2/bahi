-- Bahi database bootstrap: creates the five database roles (design §11).
--
-- Run once per database, by a superuser, BEFORE the goose migrations. It is
-- idempotent: running it again creates nothing new and resets each role's
-- attributes and password to the values below.
--
-- Passwords come from psql variables, so they never live in this file:
--
--   psql "$SUPERUSER_URL" -v ON_ERROR_STOP=1 \
--     -v owner_password=... -v app_password=... -v relay_password=... \
--     -v maint_password=... -v verify_password=... \
--     -f deploy/bootstrap.sql
--
-- `make migrate` does this for you with the passwords from .env.
--
-- This file only creates roles and lets bahi_owner create objects. Table
-- grants (who may SELECT/INSERT/UPDATE what) belong to the migrations that
-- create the tables.

\set ON_ERROR_STOP on

-- 1. Create any role that does not exist yet. CREATE ROLE has no
--    IF NOT EXISTS, so we build the statements with a query and run each
--    result row with \gexec.
SELECT format('CREATE ROLE %I', r)
FROM unnest(ARRAY['bahi_owner', 'bahi_app', 'bahi_relay', 'bahi_maint', 'bahi_verify']) AS r
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = r)
\gexec

-- 2. Set every attribute explicitly, so a re-run repairs any drift.
--    All roles can log in; none is a superuser or may create roles or
--    databases. Only bahi_maint and bahi_verify bypass row-level security.
ALTER ROLE bahi_owner  WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD :'owner_password';
ALTER ROLE bahi_app    WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD :'app_password';
ALTER ROLE bahi_relay  WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD :'relay_password';
ALTER ROLE bahi_maint  WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION BYPASSRLS   PASSWORD :'maint_password';
ALTER ROLE bahi_verify WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION BYPASSRLS   PASSWORD :'verify_password';

-- 3. Let the roles connect to this database, and let bahi_owner create
--    objects in the public schema (PostgreSQL 15+ no longer grants CREATE on
--    public to everyone). GRANT is idempotent. :"DBNAME" is psql's built-in
--    variable for the current database, quoted as an identifier.
GRANT CONNECT ON DATABASE :"DBNAME" TO bahi_owner, bahi_app, bahi_relay, bahi_maint, bahi_verify;
GRANT USAGE, CREATE ON SCHEMA public TO bahi_owner;
GRANT USAGE ON SCHEMA public TO bahi_app, bahi_relay, bahi_maint, bahi_verify;
