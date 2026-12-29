-- Creates the user Faultbox monitors PostgreSQL with. It can see statistics
-- and nothing else: it can't read, change or delete data.
--
-- To paste the SQL by hand instead, see site/content/postgres.md.
--
-- Run it as an admin, with your server's address and the password Faultbox
-- will use:
--
--   psql "postgres://postgres@192.168.1.10:5432/postgres" -v "password=..." -f scripts/postgres/monitor-user.sql
--
-- Running it again sets a new password.

\set ON_ERROR_STOP on
\if :{?password}
\else
  \warn 'Pass the password with -v "password=...". Nothing was changed.'
  \quit
\endif

BEGIN;

SELECT NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'faultbox') AS is_new \gset
\if :is_new
  -- A new role can't create databases or roles, and isn't a superuser.
  CREATE ROLE faultbox;
\endif

ALTER ROLE faultbox LOGIN PASSWORD :'password' CONNECTION LIMIT 3;
GRANT pg_read_all_stats TO faultbox;

COMMIT;

-- Every column from "superuser" to "bypass_rls" must be f, and pg_read_all_stats
-- the only role.
SELECT r.rolname AS name, r.rolsuper AS superuser, r.rolcreaterole AS create_role, r.rolcreatedb AS create_db,
       r.rolreplication AS replication, r.rolbypassrls AS bypass_rls, r.rolconnlimit AS connections,
       ARRAY(SELECT g.rolname FROM pg_auth_members m JOIN pg_roles g ON g.oid = m.roleid WHERE m.member = r.oid) AS roles
  FROM pg_roles r
 WHERE r.rolname = 'faultbox';

-- Optional, recommended in production: keep the user out of the app's database
-- altogether. This affects EVERY user, so first give the app's own user the
-- same rights if it doesn't own the database. Replace the names, then run:
--
--   GRANT CONNECT, TEMPORARY ON DATABASE your_app TO your_app_user;
--   REVOKE CONNECT, TEMPORARY ON DATABASE your_app FROM PUBLIC;
