// Package db opens PostgreSQL through sqlx (pgx driver) and runs goose migrations.
package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"

	"github.com/XSAM/otelsql"
	"github.com/jackc/pgx/v5/pgtype"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver
	"github.com/jmoiron/sqlx"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/migrations"
	"github.com/lukalopusina/webhook-platform/platform/logging"
)

var ErrNotFound = errors.New("not found")

// Connect opens a pool and retries until the database answers or ctx ends.
// Queries are traced as children of the caller's span (never as root spans),
// and pool statistics are exported as db.sql.* metrics.
func Connect(ctx context.Context, url string, maxConns int, log *zap.Logger) (*sqlx.DB, error) {
	attrs := otelsql.WithAttributes(semconv.DBSystemNamePostgreSQL)
	sqlDB, err := otelsql.Open("pgx", url, attrs, otelsql.WithSpanOptions(otelsql.SpanOptions{
		OmitConnResetSession: true,
		OmitRows:             true,
		OmitConnectorConnect: true,
		SpanFilter: func(ctx context.Context, _ otelsql.Method, _ string, _ []driver.NamedValue) bool {
			return trace.SpanContextFromContext(ctx).IsValid()
		},
	}))
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if _, err := otelsql.RegisterDBStatsMetrics(sqlDB, attrs); err != nil {
		return nil, fmt.Errorf("register pool metrics: %w", err)
	}
	db := sqlx.NewDb(sqlDB, "pgx")
	db.SetMaxOpenConns(maxConns)
	db.SetMaxIdleConns(maxConns)
	db.SetConnMaxIdleTime(5 * time.Minute)

	for attempt := 1; ; attempt++ {
		pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err = db.PingContext(pingCtx)
		cancel()
		if err == nil {
			return db, nil
		}
		if attempt == 30 {
			_ = db.Close()
			return nil, fmt.Errorf("database not reachable: %w", err)
		}
		log.Warn("waiting for database", zap.Int("attempt", attempt), zap.Error(err))
		select {
		case <-ctx.Done():
			_ = db.Close()
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// Migrator returns a goose provider for one migration set, tracked in its
// own version table public.goose_<set>. A Postgres advisory lock makes
// concurrent runs (e.g. several replicas) safe.
func Migrator(db *sql.DB, set migrations.Set, log *zap.Logger) (*goose.Provider, error) {
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return nil, err
	}
	return goose.NewProvider(goose.DialectPostgres, db, set.FS,
		// In public, not in the set's own schema: goose creates the table
		// before the first migration creates that schema. Schema-qualified,
		// because the default search_path "$user", public would otherwise
		// resolve to the webhooks schema (the database user is "webhooks").
		goose.WithTableName("public.goose_"+set.Name),
		goose.WithSessionLocker(locker),
		goose.WithSlog(logging.Slog(log)),
	)
}

// IsNoRows reports whether err means the query matched no row.
func IsNoRows(err error) bool { return errors.Is(err, sql.ErrNoRows) }

var typeMap = pgtype.NewMap()

// StringArray scans a PostgreSQL text[] column. database/sql cannot scan
// arrays into []string by itself before Go 1.27.
type StringArray []string

func (a *StringArray) Scan(src any) error {
	return typeMap.SQLScanner((*[]string)(a)).Scan(src)
}

// JSON scans a json/jsonb column and marshals back to the raw JSON.
type JSON []byte

func (j *JSON) Scan(src any) error {
	switch v := src.(type) {
	case []byte:
		*j = append((*j)[:0], v...)
	case string:
		*j = JSON(v)
	case nil:
		*j = nil
	default:
		return fmt.Errorf("db.JSON: cannot scan %T", src)
	}
	return nil
}

func (j JSON) MarshalJSON() ([]byte, error) {
	if len(j) == 0 {
		return []byte("null"), nil
	}
	return j, nil
}
