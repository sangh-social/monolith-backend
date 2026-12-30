-- Creates the two database users and their limits. Run with psql as an
-- administrator, connected to the application's database. Safe to run again.
-- The passwords come from the environment: MIGRATOR_PASSWORD and APP_PASSWORD.
\set ON_ERROR_STOP on
\getenv migrator_password MIGRATOR_PASSWORD
\getenv app_password APP_PASSWORD

SELECT 'CREATE ROLE sangh_migrator' WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'sangh_migrator') \gexec
SELECT 'CREATE ROLE sangh_app'      WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'sangh_app') \gexec

-- Owns the schemas; used only by `sangh migrate`.
ALTER ROLE sangh_migrator LOGIN PASSWORD :'migrator_password';
-- A migration that cannot get its lock fails, instead of queueing every request
-- behind it. No statement limit: building a large index is slow.
ALTER ROLE sangh_migrator SET lock_timeout = '3s';
GRANT CREATE ON DATABASE :"DBNAME" TO sangh_migrator;
GRANT USAGE, CREATE ON SCHEMA public TO sangh_migrator; -- for goose's version table

-- Used by the API and the worker. Each migration grants what it may do. The
-- limits sit on the user because Neon's pooler does not support SET.
ALTER ROLE sangh_app LOGIN PASSWORD :'app_password';
ALTER ROLE sangh_app SET statement_timeout = '5s';
ALTER ROLE sangh_app SET lock_timeout = '3s';
ALTER ROLE sangh_app SET idle_in_transaction_session_timeout = '10s';
