package db

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Migrate применяет по порядку ещё не применённые *.sql из fsys, каждый в своей транзакции.
func Migrate(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS) error {
	if _, err := pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    text PRIMARY KEY,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		return err
	}
	names, err := fs.Glob(fsys, "*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, name := range names {
		var applied bool
		if err := pool.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)`, name,
		).Scan(&applied); err != nil {
			return err
		}
		if applied {
			continue
		}
		body, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, string(body)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, name)
			return err
		})
		if err != nil {
			return fmt.Errorf("migration %s: %w", name, err)
		}
		slog.Info("migration applied", "version", name)
	}
	return nil
}

// EnsureReadOnlyRole выставляет пароль роли vortex_ro (создана миграцией 0008) и разрешает вход;
// пустой пароль запрещает вход. Пароль подставляется через format(%L), а не склейкой строк.
func EnsureReadOnlyRole(ctx context.Context, pool *pgxpool.Pool, password string) error {
	var stmt string
	if err := pool.QueryRow(ctx, `SELECT CASE WHEN $1 = '' THEN 'ALTER ROLE vortex_ro NOLOGIN PASSWORD NULL'
		ELSE format('ALTER ROLE vortex_ro LOGIN PASSWORD %L', $1::text) END`, password).Scan(&stmt); err != nil {
		return err
	}
	if _, err := pool.Exec(ctx, stmt); err != nil {
		return fmt.Errorf("read-only role: %w", err)
	}
	if password == "" {
		slog.Info("READONLY_PASSWORD is empty: role vortex_ro cannot log in (pgweb disabled)")
	}
	return nil
}
