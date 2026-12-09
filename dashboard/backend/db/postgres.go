package db

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/TripleAze/chainguard/dashboard/backend/models"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

const migrationLockID int64 = 0x434841494E475541

type migration struct {
	version int
	name    string
	sql     string
}

// Connect creates a PostgreSQL connection pool
func Connect(databaseURL string) (*pgxpool.Pool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("pgxpool.New: %w", err)
	}

	if err := pool.Ping(ctx); err != nil {
		return nil, fmt.Errorf("ping: %w", err)
	}

	return pool, nil
}

// Migrate serializes all migration work on a dedicated PostgreSQL connection.
// Each migration and its version record commit atomically. Existing databases
// safely replay migration 001 because its DDL is idempotent.
func Migrate(pool *pgxpool.Pool, _ string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	migrations, err := loadMigrations()
	if err != nil {
		return err
	}
	return runMigrations(ctx, &postgresMigrationRunner{pool: pool}, migrations)
}

type migrationRunner interface {
	withLock(context.Context, func(context.Context) error) error
	ensureLedger(context.Context) error
	highestVersion(context.Context) (int, error)
	getChecksum(context.Context, int) (string, bool, error)
	apply(context.Context, migration, string) error
}

type postgresMigrationRunner struct {
	pool *pgxpool.Pool
	conn *pgxpool.Conn
}

func (r *postgresMigrationRunner) withLock(ctx context.Context, run func(context.Context) error) error {
	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration connection: %w", err)
	}
	r.conn = conn
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrationLockID); err != nil {
		return fmt.Errorf("acquire migration advisory lock: %w", err)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.Exec(unlockCtx, `SELECT pg_advisory_unlock($1)`, migrationLockID)
	}()
	return run(ctx)
}

func (r postgresMigrationRunner) ensureLedger(ctx context.Context) error {
	_, err := r.conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS dashboard_schema_migrations (
		version INTEGER PRIMARY KEY,
		checksum TEXT NOT NULL,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	)`)
	if err != nil {
		return fmt.Errorf("create migration ledger: %w", err)
	}
	return nil
}

func (r postgresMigrationRunner) highestVersion(ctx context.Context) (int, error) {
	var version int
	err := r.conn.QueryRow(ctx, `SELECT COALESCE(MAX(version), 0) FROM dashboard_schema_migrations`).Scan(&version)
	return version, err
}

func (r postgresMigrationRunner) getChecksum(ctx context.Context, version int) (string, bool, error) {
	var checksum string
	err := r.conn.QueryRow(ctx, `SELECT checksum FROM dashboard_schema_migrations WHERE version = $1`, version).Scan(&checksum)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return checksum, err == nil, err
}

func (r postgresMigrationRunner) apply(ctx context.Context, m migration, checksum string) error {
	tx, err := r.conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin migration %s: %w", m.name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
		return fmt.Errorf("run migration %s: %w", m.name, err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO dashboard_schema_migrations (version, checksum) VALUES ($1, $2)`, m.version, checksum); err != nil {
		return fmt.Errorf("record migration %s: %w", m.name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit migration %s: %w", m.name, err)
	}
	return nil
}

func runMigrations(ctx context.Context, runner migrationRunner, migrations []migration) error {
	return runner.withLock(ctx, func(ctx context.Context) error {
		if err := runner.ensureLedger(ctx); err != nil {
			return err
		}
		highest, err := runner.highestVersion(ctx)
		if err != nil {
			return fmt.Errorf("read migration version: %w", err)
		}
		if len(migrations) > 0 && highest > migrations[len(migrations)-1].version {
			return fmt.Errorf("database schema version %d is newer than this application", highest)
		}
		for _, m := range migrations {
			digest := sha256.Sum256([]byte(m.sql))
			checksum := hex.EncodeToString(digest[:])
			storedChecksum, applied, err := runner.getChecksum(ctx, m.version)
			if err != nil {
				return fmt.Errorf("check migration %s: %w", m.name, err)
			}
			if applied {
				if storedChecksum != checksum {
					return fmt.Errorf("applied migration %s has changed; refusing to continue", m.name)
				}
				continue
			}
			if err := runner.apply(ctx, m, checksum); err != nil {
				return err
			}
		}
		return nil
	})
}

func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read embedded migrations: %w", err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	migrations := make([]migration, 0, len(entries))
	lastVersion := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		parts := strings.SplitN(entry.Name(), "_", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("invalid migration filename %q: expected NNN_name.sql", entry.Name())
		}
		version, err := strconv.Atoi(parts[0])
		if err != nil || version <= lastVersion {
			return nil, fmt.Errorf("invalid or non-increasing migration version in %q", entry.Name())
		}
		body, err := migrationFiles.ReadFile("migrations/" + entry.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", entry.Name(), err)
		}
		migrations = append(migrations, migration{version: version, name: entry.Name(), sql: string(body)})
		lastVersion = version
	}
	return migrations, nil
}

// StoreOAuthTransaction stores only a hash of the OAuth state; the verifier is
// returned only by ConsumeOAuthTransaction, which deletes the row atomically.
func StoreOAuthTransaction(ctx context.Context, pool *pgxpool.Pool, stateHash, verifier string, expiresAt time.Time) error {
	if _, err := pool.Exec(ctx, `DELETE FROM dashboard_oauth_transactions WHERE expires_at <= NOW()`); err != nil {
		return fmt.Errorf("remove expired OAuth transactions: %w", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO dashboard_oauth_transactions (state_hash, code_verifier, expires_at)
		VALUES ($1, $2, $3)`, stateHash, verifier, expiresAt); err != nil {
		return fmt.Errorf("store OAuth transaction: %w", err)
	}
	return nil
}

func ConsumeOAuthTransaction(ctx context.Context, pool *pgxpool.Pool, stateHash string) (string, error) {
	var verifier string
	err := pool.QueryRow(ctx, `DELETE FROM dashboard_oauth_transactions
		WHERE state_hash = $1 AND expires_at > NOW()
		RETURNING code_verifier`, stateHash).Scan(&verifier)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("OAuth transaction is missing, expired, or already consumed")
		}
		return "", fmt.Errorf("consume OAuth transaction: %w", err)
	}
	return verifier, nil
}

// InsertRelease inserts a new release record
func InsertRelease(ctx context.Context, pool *pgxpool.Pool, r *models.Release) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO releases (
			image_ref, digest, git_commit, git_ref, workflow_run, built_at,
			passed, overall,
			sig_passed, sig_detail,
			sbom_passed, sbom_packages, sbom_format, sbom_version,
			vuln_passed, vuln_critical, vuln_high, vuln_medium, vuln_low,
			vuln_scanner, vuln_db_date,
			prov_passed, prov_commit, prov_ref, prov_builder, slsa_level,
			raw_report
		) VALUES (
			$1,$2,$3,$4,$5,$6,
			$7,$8,
			$9,$10,
			$11,$12,$13,$14,
			$15,$16,$17,$18,$19,
			$20,$21,
			$22,$23,$24,$25,$26,
			$27
		)
		ON CONFLICT (digest) DO NOTHING`,
		r.ImageRef, r.Digest, r.GitCommit, r.GitRef, r.WorkflowRun, r.BuiltAt,
		r.Passed, r.Overall,
		r.SigPassed, r.SigDetail,
		r.SBOMPassed, r.SBOMPackages, r.SBOMFormat, r.SBOMVersion,
		r.VulnPassed, r.VulnCritical, r.VulnHigh, r.VulnMedium, r.VulnLow,
		r.VulnScanner, r.VulnDBDate,
		r.ProvPassed, r.ProvCommit, r.ProvRef, r.ProvBuilder, r.SLSALevel,
		r.RawReport,
	)
	return err
}

// ListReleases returns paginated releases ordered by built_at DESC
func ListReleases(ctx context.Context, pool *pgxpool.Pool, limit, offset int) ([]models.Release, int, error) {
	var total int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM releases`).Scan(&total); err != nil {
		return nil, 0, err
	}

	rows, err := pool.Query(ctx, `
		SELECT id, image_ref, digest, git_commit, git_ref, workflow_run,
		       built_at, ingested_at, passed, overall,
		       sig_passed, sig_detail,
		       sbom_passed, sbom_packages, sbom_format, sbom_version,
		       vuln_passed, vuln_critical, vuln_high, vuln_medium, vuln_low,
		       vuln_scanner, vuln_db_date,
		       prov_passed, prov_commit, prov_ref, prov_builder, slsa_level,
		       raw_report
		FROM releases
		ORDER BY built_at DESC
		LIMIT $1 OFFSET $2`,
		limit, offset,
	)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var releases []models.Release
	for rows.Next() {
		var r models.Release
		if err := rows.Scan(
			&r.ID, &r.ImageRef, &r.Digest, &r.GitCommit, &r.GitRef, &r.WorkflowRun,
			&r.BuiltAt, &r.IngestedAt, &r.Passed, &r.Overall,
			&r.SigPassed, &r.SigDetail,
			&r.SBOMPassed, &r.SBOMPackages, &r.SBOMFormat, &r.SBOMVersion,
			&r.VulnPassed, &r.VulnCritical, &r.VulnHigh, &r.VulnMedium, &r.VulnLow,
			&r.VulnScanner, &r.VulnDBDate,
			&r.ProvPassed, &r.ProvCommit, &r.ProvRef, &r.ProvBuilder, &r.SLSALevel,
			&r.RawReport,
		); err != nil {
			return nil, 0, err
		}
		releases = append(releases, r)
	}
	return releases, total, rows.Err()
}

// GetReleaseByDigest returns a single release by image digest
func GetReleaseByDigest(ctx context.Context, pool *pgxpool.Pool, digest string) (*models.Release, error) {
	var r models.Release
	err := pool.QueryRow(ctx, `
		SELECT id, image_ref, digest, git_commit, git_ref, workflow_run,
		       built_at, ingested_at, passed, overall,
		       sig_passed, sig_detail,
		       sbom_passed, sbom_packages, sbom_format, sbom_version,
		       vuln_passed, vuln_critical, vuln_high, vuln_medium, vuln_low,
		       vuln_scanner, vuln_db_date,
		       prov_passed, prov_commit, prov_ref, prov_builder, slsa_level,
		       raw_report
		FROM releases WHERE digest = $1`, digest,
	).Scan(
		&r.ID, &r.ImageRef, &r.Digest, &r.GitCommit, &r.GitRef, &r.WorkflowRun,
		&r.BuiltAt, &r.IngestedAt, &r.Passed, &r.Overall,
		&r.SigPassed, &r.SigDetail,
		&r.SBOMPassed, &r.SBOMPackages, &r.SBOMFormat, &r.SBOMVersion,
		&r.VulnPassed, &r.VulnCritical, &r.VulnHigh, &r.VulnMedium, &r.VulnLow,
		&r.VulnScanner, &r.VulnDBDate,
		&r.ProvPassed, &r.ProvCommit, &r.ProvRef, &r.ProvBuilder, &r.SLSALevel,
		&r.RawReport,
	)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// GetSummary returns aggregate stats for the summary cards
func GetSummary(ctx context.Context, pool *pgxpool.Pool) (*models.Summary, error) {
	var s models.Summary
	err := pool.QueryRow(ctx, `
		SELECT total_releases, passed_releases, failed_releases,
		       COALESCE(pass_rate, 0), last_deploy_at, COALESCE(total_critical, 0), COALESCE(total_high, 0)
		FROM release_summary`,
	).Scan(
		&s.TotalReleases, &s.PassedReleases, &s.FailedReleases,
		&s.PassRate, &s.LastDeployAt, &s.TotalCritical, &s.TotalHigh,
	)
	return &s, err
}

// GetCVETrend returns daily CVE counts for the last N days
func GetCVETrend(ctx context.Context, pool *pgxpool.Pool, days int) ([]models.CVETrendPoint, error) {
	rows, err := pool.Query(ctx, `
		SELECT day, total_releases, critical, high, medium, low
		FROM cve_trend
		WHERE day >= NOW() - make_interval(days => $1)
		ORDER BY day ASC`, days,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var points []models.CVETrendPoint
	for rows.Next() {
		var p models.CVETrendPoint
		if err := rows.Scan(&p.Day, &p.Releases, &p.Critical, &p.High, &p.Medium, &p.Low); err != nil {
			return nil, err
		}
		points = append(points, p)
	}
	return points, rows.Err()
}
