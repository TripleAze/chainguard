package db

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// This test accepts only a loopback database with the exact name chainguard_test.
func TestPostgresIntegration(t *testing.T) {
	rawURL := os.Getenv("CHAINGUARD_TEST_DATABASE_URL")
	if rawURL == "" {
		t.Skip("set CHAINGUARD_TEST_DATABASE_URL to a disposable localhost chainguard_test database")
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Hostname() != "localhost" && parsed.Hostname() != "127.0.0.1") || strings.TrimPrefix(parsed.Path, "/") != "chainguard_test" {
		t.Fatal("integration test requires localhost database named chainguard_test; refusing other targets")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	admin, err := pgxpool.New(ctx, rawURL)
	if err != nil {
		t.Fatal("could not connect to disposable PostgreSQL test database")
	}
	defer admin.Close()
	if err := admin.Ping(ctx); err != nil {
		t.Fatalf("disposable PostgreSQL test database did not respond: %v", err)
	}

	randomID := make([]byte, 8)
	if _, err := rand.Read(randomID); err != nil {
		t.Fatal("could not create isolated test schema name")
	}
	schema := "cg_integration_" + hex.EncodeToString(randomID)
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal("could not create isolated PostgreSQL test schema")
	}
	defer func() { _, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE") }()

	newPool := func() *pgxpool.Pool {
		config, err := pgxpool.ParseConfig(rawURL)
		if err != nil {
			t.Fatal("could not parse test connection settings")
		}
		config.ConnConfig.RuntimeParams["search_path"] = schema + ",public"
		pool, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			t.Fatal("could not create isolated PostgreSQL pool")
		}
		return pool
	}
	first, second := newPool(), newPool()
	defer first.Close()
	defer second.Close()

	// Two independent backend pools simulate concurrent replica startup.
	var wg sync.WaitGroup
	errCh := make(chan error, 2)
	start := make(chan struct{})
	for _, pool := range []*pgxpool.Pool{first, second} {
		wg.Add(1)
		go func(pool *pgxpool.Pool) {
			defer wg.Done()
			<-start
			errCh <- Migrate(pool, "")
		}(pool)
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("concurrent PostgreSQL migration failed: %v", err)
		}
	}

	var migrationCount int
	if err := first.QueryRow(ctx, `SELECT COUNT(*) FROM dashboard_schema_migrations`).Scan(&migrationCount); err != nil || migrationCount != 2 {
		t.Fatalf("expected two applied migration records, got %d (err=%v)", migrationCount, err)
	}
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal("could not load embedded migration files")
	}
	migrations[0].sql += "\n-- altered applied migration"
	if err := runMigrations(ctx, &postgresMigrationRunner{pool: first}, migrations); err == nil || !strings.Contains(err.Error(), "has changed") {
		t.Fatalf("modified applied migration was not rejected: %v", err)
	}

	// A Store call removes expired rows before inserting a fresh transaction.
	if _, err := first.Exec(ctx, `INSERT INTO dashboard_oauth_transactions (state_hash, code_verifier, expires_at)
		VALUES ('expired-cleanup', 'unused', NOW() - INTERVAL '1 minute')`); err != nil {
		t.Fatal("could not insert expired OAuth transaction")
	}
	if err := StoreOAuthTransaction(ctx, first, "cleanup-new", "verifier-cleanup", time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("could not store OAuth transaction: %v", err)
	}
	var expiredCount int
	if err := first.QueryRow(ctx, `SELECT COUNT(*) FROM dashboard_oauth_transactions WHERE state_hash='expired-cleanup'`).Scan(&expiredCount); err != nil || expiredCount != 0 {
		t.Fatalf("expired OAuth transaction was not cleaned: count=%d err=%v", expiredCount, err)
	}

	if err := StoreOAuthTransaction(ctx, first, "already-expired", "verifier-old", time.Now().Add(-time.Second)); err != nil {
		t.Fatal("could not create expired OAuth transaction")
	}
	if _, err := ConsumeOAuthTransaction(ctx, first, "already-expired"); err == nil {
		t.Fatal("expired OAuth transaction was consumed")
	}

	if err := StoreOAuthTransaction(ctx, first, "consume-once", "verifier-once", time.Now().Add(time.Minute)); err != nil {
		t.Fatal("could not create one-time OAuth transaction")
	}
	verifier, err := ConsumeOAuthTransaction(ctx, first, "consume-once")
	if err != nil || verifier != "verifier-once" {
		t.Fatalf("first OAuth consume failed or returned wrong verifier: err=%v", err)
	}
	if _, err := ConsumeOAuthTransaction(ctx, first, "consume-once"); err == nil {
		t.Fatal("OAuth transaction was consumed twice")
	}

	if err := StoreOAuthTransaction(ctx, first, "race-once", "verifier-race", time.Now().Add(time.Minute)); err != nil {
		t.Fatal("could not create concurrent-consume transaction")
	}
	const attempts = 12
	var successes int
	var successMu sync.Mutex
	var consumeWG sync.WaitGroup
	consumeWG.Add(attempts)
	for range attempts {
		go func() {
			defer consumeWG.Done()
			if _, err := ConsumeOAuthTransaction(ctx, second, "race-once"); err == nil {
				successMu.Lock()
				successes++
				successMu.Unlock()
			} else if !strings.Contains(err.Error(), "missing, expired, or already consumed") {
				// Preserve a signal for unexpected database failures without printing DSNs.
				t.Errorf("unexpected consume error: %v", err)
			}
		}()
	}
	consumeWG.Wait()
	if successes != 1 {
		t.Fatalf("concurrent consume succeeded %d times, want exactly once", successes)
	}

	// Ensure the expected schema-qualified migration tables were created.
	var tableExists bool
	if err := first.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, fmt.Sprintf("%s.releases", schema)).Scan(&tableExists); err != nil || !tableExists {
		t.Fatalf("initial schema migration did not create releases table: exists=%v err=%v", tableExists, err)
	}
}
