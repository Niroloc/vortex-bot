package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/Niroloc/vortex-bot/internal/config"
	"github.com/Niroloc/vortex-bot/internal/db"
	"github.com/Niroloc/vortex-bot/internal/store"
	"github.com/Niroloc/vortex-bot/internal/tg"
	"github.com/Niroloc/vortex-bot/migrations"
)

func main() {
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	pool, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		return err
	}
	if err := db.EnsureReadOnlyRole(ctx, pool, cfg.ReadOnlyPassword); err != nil {
		return err
	}

	app, err := tg.New(cfg.BotToken, store.New(pool), cfg.AdminIDs, cfg.Location)
	if err != nil {
		return err
	}
	if len(cfg.AdminIDs) == 0 {
		slog.Warn("ADMIN_IDS is empty: bot will only reply with the sender's id")
	}
	slog.Info("started", "admins", len(cfg.AdminIDs))
	app.Start(ctx)
	return nil
}
