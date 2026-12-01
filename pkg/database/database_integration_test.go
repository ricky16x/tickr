package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"tickr/pkg/testutil"
)

func TestPostgresConnectivityAndTransactions(t *testing.T) {
	testutil.RequireIntegration(t)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	dsn := testutil.EnvOrDefault("POSTGRES_DSN", "postgres://tickr:tickr_dev_password@localhost:5432/tickr_market_sim?sslmode=disable")
	pool, err := NewPostgresPool(ctx, PostgresConfig{DSN: dsn, MaxConns: 4, MinConns: 1})
	if err != nil {
		t.Fatalf("failed to connect postgres: %v", err)
	}
	defer pool.Close()

	if err := PingPostgres(ctx, pool); err != nil {
		t.Fatalf("ping failed: %v", err)
	}

	_, err = pool.Exec(ctx, `CREATE TEMP TABLE IF NOT EXISTS tx_probe (id INT PRIMARY KEY)`)
	if err != nil {
		t.Fatalf("create temp table: %v", err)
	}

	// Verify rollback on error using a real table created inside a single connection or scoped table.
	_, err = pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS _phase1b_tx_test (id TEXT PRIMARY KEY)`)
	if err != nil {
		t.Fatalf("create test table: %v", err)
	}
	defer func() {
		_, _ = pool.Exec(context.Background(), `DROP TABLE IF EXISTS _phase1b_tx_test`)
	}()

	sentinel := errors.New("force rollback")
	err = WithTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO _phase1b_tx_test (id) VALUES ('rolled-back')`); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel error, got %v", err)
	}

	var count int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM _phase1b_tx_test WHERE id = 'rolled-back'`).Scan(&count); err != nil {
		t.Fatalf("count query: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected rolled-back row count 0, got %d", count)
	}

	if err := WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO _phase1b_tx_test (id) VALUES ('committed')`)
		return err
	}); err != nil {
		t.Fatalf("commit tx failed: %v", err)
	}

	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM _phase1b_tx_test WHERE id = 'committed'`).Scan(&count); err != nil {
		t.Fatalf("count committed query: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected committed row count 1, got %d", count)
	}
}

func TestMongoConnectivity(t *testing.T) {
	testutil.RequireIntegration(t)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	uri := testutil.EnvOrDefault("MONGO_URI", "mongodb://tickr:tickr_dev_password@localhost:27017/?authSource=admin")
	dbName := testutil.EnvOrDefault("MONGO_DATABASE", "tickr_analytics")
	client, err := NewMongoClient(ctx, MongoConfig{URI: uri, Database: dbName})
	if err != nil {
		t.Fatalf("failed to connect mongodb: %v", err)
	}
	defer func() {
		_ = client.Close(context.Background())
	}()

	if err := client.Ping(ctx); err != nil {
		t.Fatalf("mongodb ping failed: %v", err)
	}

	names, err := client.Database.ListCollectionNames(ctx, map[string]any{})
	if err != nil {
		t.Fatalf("list collections failed: %v", err)
	}
	if len(names) < 5 {
		t.Fatalf("expected initialized collections, got %v", names)
	}
}
