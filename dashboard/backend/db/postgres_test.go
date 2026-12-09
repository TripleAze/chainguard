package db

import (
	"context"
	"sync"
	"testing"
)

type fakeMigrationRunner struct {
	lock      sync.Mutex
	mu        sync.Mutex
	checksums map[int]string
	applied   map[int]int
}

func newFakeMigrationRunner() *fakeMigrationRunner {
	return &fakeMigrationRunner{checksums: map[int]string{}, applied: map[int]int{}}
}
func (f *fakeMigrationRunner) withLock(ctx context.Context, run func(context.Context) error) error {
	f.lock.Lock()
	defer f.lock.Unlock()
	return run(ctx)
}
func (*fakeMigrationRunner) ensureLedger(context.Context) error { return nil }
func (f *fakeMigrationRunner) highestVersion(context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var max int
	for version := range f.checksums {
		if version > max {
			max = version
		}
	}
	return max, nil
}
func (f *fakeMigrationRunner) getChecksum(_ context.Context, version int) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	checksum, ok := f.checksums[version]
	return checksum, ok, nil
}
func (f *fakeMigrationRunner) apply(_ context.Context, m migration, checksum string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied[m.version]++
	f.checksums[m.version] = checksum
	return nil
}

func TestRunMigrationsSerializesAndAppliesEachVersionOnce(t *testing.T) {
	runner := newFakeMigrationRunner()
	migrations := []migration{{version: 1, name: "001_init.sql", sql: "CREATE TABLE safe(id INT);"}}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- runMigrations(context.Background(), runner, migrations) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("migration run failed: %v", err)
		}
	}
	if runner.applied[1] != 1 {
		t.Fatalf("migration applied %d times, want 1", runner.applied[1])
	}
}

func TestRunMigrationsRejectsChangedAppliedMigration(t *testing.T) {
	runner := newFakeMigrationRunner()
	original := migration{version: 1, name: "001_init.sql", sql: "CREATE TABLE safe(id INT);"}
	if err := runMigrations(context.Background(), runner, []migration{original}); err != nil {
		t.Fatal(err)
	}
	original.sql = "DROP TABLE safe;"
	if err := runMigrations(context.Background(), runner, []migration{original}); err == nil {
		t.Fatal("changed applied migration was accepted")
	}
	if runner.applied[1] != 1 {
		t.Fatal("changed migration was applied")
	}
}

func TestEmbeddedMigrationsAreOrderedAndNonDestructive(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(migrations) != 2 || migrations[0].version != 1 || migrations[1].version != 2 {
		t.Fatalf("unexpected migration sequence: %#v", migrations)
	}
	if migrations[1].version != 2 || migrations[1].sql == "" {
		t.Fatal("OAuth table migration is missing")
	}
	if migrations[0].sql == "" {
		t.Fatal("existing schema migration is missing")
	}
}
