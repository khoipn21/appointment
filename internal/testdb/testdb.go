//go:build integration

// Package testdb provisions independent PostgreSQL diaries for integration tests.
package testdb

import (
	"context"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Open loads the application's schema and demo data. Only the schema created
// here is removed, even when tests in different Go packages share a database.
func Open(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("TEST_DATABASE_URL is required; run make integration")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid TEST_DATABASE_URL")
	}
	conn := cfg.ConnConfig
	if conn.Database != "scheduler_test" || !net.ParseIP(conn.Host).IsLoopback() || len(conn.Fallbacks) != 0 {
		t.Fatal("TEST_DATABASE_URL must target scheduler_test on a single loopback IP with sslmode=disable")
	}

	schema := "diary_" + strings.ToLower(rand.Text())
	quoted := pgx.Identifier{schema}.Sanitize()
	// Set every connection's path, not just the one running the migrations.
	// Omit public so a missing table cannot fall through to a shared diary.
	conn.RuntimeParams = map[string]string{
		"search_path": schema, "application_name": schema, "statement_timeout": "5s",
	}
	cfg.MaxConns = 5 // A lock holder, up to three contenders, and an observer.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	admin, err := pgx.ConnectConfig(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := admin.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	var database string
	if err := admin.QueryRow(ctx, `SELECT current_database()`).Scan(&database); err != nil || database != "scheduler_test" {
		t.Fatalf("cannot verify scheduler_test database: %v", err)
	}
	if _, err := admin.Exec(ctx, `CREATE SCHEMA `+quoted); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, `DROP SCHEMA `+quoted+` CASCADE`); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
	})

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var current string
	if err := pool.QueryRow(ctx, `SELECT current_schema()`).Scan(&current); err != nil || current != schema {
		t.Fatalf("unexpected test schema %q: %v", current, err)
	}

	// CREATE EXTENSION IF NOT EXISTS in the migration is database-wide and
	// can race on first installation. Closing admin also unlocks on failure.
	if _, err := admin.Exec(ctx, `SELECT pg_advisory_lock(hashtext('scheduler_test.migrations'))`); err != nil {
		t.Fatal(err)
	}
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate database fixtures")
	}
	for _, name := range []string{"001_schema.sql", "002_demo.sql"} {
		sql, err := os.ReadFile(filepath.Join(filepath.Dir(source), "..", "..", "db", name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	if _, err := admin.Exec(ctx, `SELECT pg_advisory_unlock(hashtext('scheduler_test.migrations'))`); err != nil {
		t.Fatal(err)
	}
	return pool
}
