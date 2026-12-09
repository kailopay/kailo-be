package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/febry3/kailopay-be/internal/platform"
)

func main() {
	if err := run(context.Background()); err != nil {
		slog.Error("seed failed", slog.Any("error", err))
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	cfg, err := platform.Load()
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	logger, err := platform.NewLogger(cfg.Logging.Level, cfg.Logging.Format, os.Stdout)
	if err != nil {
		return fmt.Errorf("creating logger: %w", err)
	}
	db, closeDB, err := platform.Open(ctx, platform.DBConfig{
		DSN:             cfg.Database.DSN,
		MaxOpenConns:    cfg.Database.MaxOpenConns,
		MaxIdleConns:    cfg.Database.MaxIdleConns,
		ConnMaxLifetime: cfg.Database.ConnMaxLifetime,
		ConnMaxIdleTime: cfg.Database.ConnMaxIdleTime,
		PingTimeout:     cfg.Database.PingTimeout,
	}, logger)
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer func() { _ = closeDB() }()

	now := time.Now().UTC()
	// Demo reviewer user (idempotent).
	res := db.WithContext(ctx).Exec(`
		INSERT INTO users (id, status, display_name, created_at, updated_at)
		VALUES ('00000000-0000-4000-8000-00000000d001', 'active', 'Demo Reviewer', ?, ?)
		ON CONFLICT (id) DO NOTHING
	`, now, now)
	if res.Error != nil {
		return fmt.Errorf("seeding demo user: %w", res.Error)
	}
	logger.Info("seed completed", slog.String("demo_user_id", "00000000-0000-4000-8000-00000000d001"))
	return nil
}
