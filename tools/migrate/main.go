// Command migrate applies or inspects the goose schema migrations. There is
// one migration set per schema (see the migrations package).
//
//	migrate up           apply pending migrations of every set, in order (default)
//	migrate status       list migrations of every set and whether they are applied
//	migrate down <set>   roll back the most recent migration of one set
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"github.com/jmoiron/sqlx"
	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/migrations"
	"github.com/lukalopusina/webhook-platform/platform/db"
	"github.com/lukalopusina/webhook-platform/platform/env"
	"github.com/lukalopusina/webhook-platform/platform/logging"
)

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		args = []string{"up"}
	}
	if err := run(args[0], args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		os.Exit(1)
	}
}

func run(cmd string, args []string) error {
	var l env.Loader
	databaseURL := l.String("DATABASE_URL", "postgres://webhooks:webhooks@localhost:15432/webhooks?sslmode=disable")
	logLevel := l.String("LOG_LEVEL", "info")
	if err := l.Err(); err != nil {
		return err
	}
	log, err := logging.New("migrate", logLevel)
	if err != nil {
		return err
	}
	defer func() { _ = log.Sync() }()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	database, err := db.Connect(ctx, databaseURL, 2, log)
	if err != nil {
		return err
	}
	defer database.Close()

	switch cmd {
	case "up":
		for _, set := range migrations.Sets() {
			if err := up(ctx, database, set, log); err != nil {
				return fmt.Errorf("%s: %w", set.Name, err)
			}
		}
	case "status":
		for _, set := range migrations.Sets() {
			if err := status(ctx, database, set, log); err != nil {
				return fmt.Errorf("%s: %w", set.Name, err)
			}
		}
	case "down":
		names := setNames()
		if len(args) != 1 || !slices.Contains(names, args[0]) {
			return fmt.Errorf("usage: migrate down <set>, where set is one of %v", names)
		}
		for _, set := range migrations.Sets() {
			if set.Name == args[0] {
				return down(ctx, database, set, log)
			}
		}
	default:
		return fmt.Errorf("unknown command %q (use up, status, or down <set>)", cmd)
	}
	return nil
}

func up(ctx context.Context, database *sqlx.DB, set migrations.Set, log *zap.Logger) error {
	provider, err := db.Migrator(database.DB, set, log)
	if err != nil {
		return err
	}
	results, err := provider.Up(ctx)
	for _, r := range results {
		log.Info("applied migration", zap.String("set", set.Name), zap.String("source", r.Source.Path),
			zap.Duration("duration", r.Duration))
	}
	if err != nil {
		return err
	}
	version, err := provider.GetDBVersion(ctx)
	if err != nil {
		return err
	}
	log.Info("schema up to date", zap.String("set", set.Name), zap.Int64("version", version),
		zap.Int("applied", len(results)))
	return nil
}

func status(ctx context.Context, database *sqlx.DB, set migrations.Set, log *zap.Logger) error {
	provider, err := db.Migrator(database.DB, set, log)
	if err != nil {
		return err
	}
	statuses, err := provider.Status(ctx)
	if err != nil {
		return err
	}
	for _, s := range statuses {
		applied := "pending"
		if !s.AppliedAt.IsZero() {
			applied = s.AppliedAt.Format("2006-01-02 15:04:05")
		}
		fmt.Printf("%-10s %-30s %s\n", set.Name, s.Source.Path, applied)
	}
	return nil
}

func down(ctx context.Context, database *sqlx.DB, set migrations.Set, log *zap.Logger) error {
	provider, err := db.Migrator(database.DB, set, log)
	if err != nil {
		return err
	}
	r, err := provider.Down(ctx)
	if err != nil {
		return err
	}
	log.Info("rolled back migration", zap.String("set", set.Name), zap.String("source", r.Source.Path))
	return nil
}

func setNames() []string {
	var names []string
	for _, s := range migrations.Sets() {
		names = append(names, s.Name)
	}
	return names
}
