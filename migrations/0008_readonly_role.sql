-- Роль только для чтения — для веб-клиента (pgweb) и прочих просмотрщиков.
-- Роль общая на весь кластер, поэтому создаётся, только если её нет. Пароль и LOGIN выставляет бот
-- при старте из READONLY_PASSWORD (db.EnsureReadOnlyRole) — в миграциях секретов нет.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'vortex_ro') THEN
        CREATE ROLE vortex_ro NOLOGIN;
    END IF;
END
$$;

-- Чтение всего, что есть, и всего, что создадут следующие миграции (их выполняет владелец схемы).
GRANT USAGE ON SCHEMA public TO vortex_ro;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO vortex_ro;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO vortex_ro;

-- Даже если клиент снимет read-only с сессии, писать роли нечем; тяжёлый запрос не съест 2 ядра надолго.
ALTER ROLE vortex_ro SET default_transaction_read_only = on;
ALTER ROLE vortex_ro SET statement_timeout = '30s';
ALTER ROLE vortex_ro CONNECTION LIMIT 3;
