package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

type schemaMigration struct {
	name string
	path string
}

var orderedMigrations = []schemaMigration{
	{name: "001_init.sql", path: "migrations/001_init.sql"},
	{name: "002_jev.sql", path: "migrations/002_jev.sql"},
	{name: "003_metrics.sql", path: "migrations/003_metrics.sql"},
	{name: "004_connections.sql", path: "migrations/004_connections.sql"},
	{name: "005_remove_upstream_errors.sql", path: "migrations/005_remove_upstream_errors.sql"},
	{name: "006_analytics.sql", path: "migrations/006_analytics.sql"},
	{name: "007_session_blocks.sql", path: "migrations/007_session_blocks.sql"},
	{name: "008_jev_input_limits.sql", path: "migrations/008_jev_input_limits.sql"},
	{name: "009_ingest_cursor.sql", path: "migrations/009_ingest_cursor.sql"},
	{name: "010_review_cache_credentials.sql", path: "migrations/010_review_cache_credentials.sql"},
	{name: "011_remove_policy_version.sql", path: "migrations/011_remove_policy_version.sql"},
	{name: "012_risk_source_fields.sql", path: "migrations/012_risk_source_fields.sql"},
	{name: "013_review_api.sql", path: "migrations/013_review_api.sql"},
	{name: "014_jev_input_chars.sql", path: "migrations/014_jev_input_chars.sql"},
	{name: "015_key_sampling.sql", path: "migrations/015_key_sampling.sql"},
	{name: "016_credential_notes.sql", path: "migrations/016_credential_notes.sql"},
	{name: "017_perf_ops_overhaul.sql", path: "migrations/017_perf_ops_overhaul.sql"},
}

// applyMigrations tracks applied SQL files in gateway_schema_migrations so restarts
// never re-run full-table scans such as 001_init.sql + 011_remove_policy_version.sql.
func applyMigrations(ctx context.Context, pool *pgxpool.Pool) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock(hashtext('sael:schema-migrations'))"); err != nil {
		return fmt.Errorf("acquire schema migration lock: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(context.Background(), "SELECT pg_advisory_unlock(hashtext('sael:schema-migrations'))")
	}()

	var trackingExisted bool
	if err := conn.QueryRow(ctx, "SELECT to_regclass('gateway_schema_migrations') IS NOT NULL").Scan(&trackingExisted); err != nil {
		return fmt.Errorf("check schema migrations table: %w", err)
	}
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS gateway_schema_migrations (
		name text PRIMARY KEY,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		return fmt.Errorf("create gateway_schema_migrations: %w", err)
	}

	if !trackingExisted {
		if err := seedLegacySchemaMigrations(ctx, conn); err != nil {
			return err
		}
	}

	applied := make(map[string]bool, len(orderedMigrations))
	rows, err := conn.Query(ctx, "SELECT name FROM gateway_schema_migrations")
	if err != nil {
		return fmt.Errorf("read applied migrations: %w", err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		applied[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	for _, m := range orderedMigrations {
		if applied[m.name] {
			continue
		}
		raw, err := migrations.ReadFile(m.path)
		if err != nil {
			return err
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin migration %s: %w", m.name, err)
		}
		if _, err := tx.Exec(ctx, string(raw)); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("database migration %s: %w", m.path, err)
		}
		if _, err := tx.Exec(ctx, "INSERT INTO gateway_schema_migrations(name) VALUES ($1) ON CONFLICT (name) DO NOTHING", m.name); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("record migration %s: %w", m.name, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit migration %s: %w", m.name, err)
		}
	}
	return nil
}

// seedLegacySchemaMigrations detects tables and columns that already exist on a
// pre-tracking database so upgrades apply only missing migrations without re-running
// 001_init.sql or 011_remove_policy_version.sql against populated tables.
func seedLegacySchemaMigrations(ctx context.Context, conn *pgxpool.Conn) error {
	var hasAuditEvents bool
	if err := conn.QueryRow(ctx, "SELECT to_regclass('audit_events') IS NOT NULL").Scan(&hasAuditEvents); err != nil {
		return err
	}
	if !hasAuditEvents {
		return nil
	}

	checks := []struct {
		name  string
		query string
	}{
		{
			name:  "001_init.sql",
			query: `SELECT to_regclass('audit_events') IS NOT NULL AND to_regclass('gateway_policy') IS NOT NULL AND to_regclass('gateway_counts_minute') IS NOT NULL AND to_regclass('replayed_counts') IS NOT NULL AND to_regclass('policy_changes') IS NOT NULL`,
		},
		{
			name:  "002_jev.sql",
			query: `SELECT to_regclass('gateway_jev') IS NOT NULL`,
		},
		{
			name:  "003_metrics.sql",
			query: `SELECT EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('gateway_counts_minute') AND attname = 'classifier_sum_ms' AND NOT attisdropped)`,
		},
		{
			name:  "004_connections.sql",
			query: `SELECT to_regclass('gateway_upstream') IS NOT NULL AND EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('gateway_jev') AND attname = 'timeout_ms' AND NOT attisdropped)`,
		},
		{
			name:  "005_remove_upstream_errors.sql",
			query: `SELECT to_regclass('gateway_counts_minute') IS NOT NULL AND NOT EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('gateway_counts_minute') AND attname = 'upstream_errors' AND NOT attisdropped)`,
		},
		{
			name:  "006_analytics.sql",
			query: `SELECT to_regclass('gateway_measurements_minute') IS NOT NULL AND to_regclass('gateway_scene_matches_minute') IS NOT NULL AND to_regclass('gateway_jev_errors_minute') IS NOT NULL`,
		},
		{
			name:  "007_session_blocks.sql",
			query: `SELECT to_regclass('gateway_session_blocks') IS NOT NULL`,
		},
		{
			name:  "008_jev_input_limits.sql",
			query: `SELECT to_regclass('gateway_jev') IS NOT NULL AND EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('gateway_jev') AND attname IN ('max_input_tokens','max_input_chars') AND NOT attisdropped)`,
		},
		{
			name:  "009_ingest_cursor.sql",
			query: `SELECT to_regclass('gateway_ingest_cursor') IS NOT NULL`,
		},
		{
			name:  "010_review_cache_credentials.sql",
			query: `SELECT to_regclass('gateway_review_cache') IS NOT NULL AND to_regclass('gateway_credentials') IS NOT NULL AND to_regclass('gateway_credential_key') IS NOT NULL AND EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('gateway_credentials') AND attname = 'retained_at' AND NOT attisdropped)`,
		},
		{
			name:  "011_remove_policy_version.sql",
			query: `SELECT to_regclass('gateway_policy') IS NOT NULL AND NOT EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('gateway_policy') AND attname = 'version' AND NOT attisdropped) AND NOT EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('policy_changes') AND attname = 'version' AND NOT attisdropped)`,
		},
		{
			name:  "012_risk_source_fields.sql",
			query: `SELECT EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('audit_events') AND attname = 'risk_protocol' AND NOT attisdropped) AND EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('audit_events') AND attname = 'risk_client_ip' AND NOT attisdropped)`,
		},
		{
			name:  "013_review_api.sql",
			query: `SELECT to_regclass('review_api_keys') IS NOT NULL AND to_regclass('review_api_counts_minute') IS NOT NULL AND EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('audit_events') AND attname = 'request_source' AND NOT attisdropped)`,
		},
		{
			name:  "014_jev_input_chars.sql",
			query: `SELECT EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('gateway_jev') AND attname = 'max_input_chars' AND NOT attisdropped) AND NOT EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('gateway_jev') AND attname = 'max_input_tokens' AND NOT attisdropped)`,
		},
		{
			name:  "015_key_sampling.sql",
			query: `SELECT to_regclass('gateway_key_sampling') IS NOT NULL`,
		},
		{
			name:  "016_credential_notes.sql",
			query: `SELECT EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('gateway_credentials') AND attname = 'note' AND NOT attisdropped)`,
		},
	}

	for _, c := range checks {
		var present bool
		if err := conn.QueryRow(ctx, c.query).Scan(&present); err != nil {
			return fmt.Errorf("inspect legacy migration %s: %w", c.name, err)
		}
		if present {
			if _, err := conn.Exec(ctx, "INSERT INTO gateway_schema_migrations(name) VALUES ($1) ON CONFLICT (name) DO NOTHING", c.name); err != nil {
				return fmt.Errorf("seed legacy migration %s: %w", c.name, err)
			}
		}
	}
	return nil
}
