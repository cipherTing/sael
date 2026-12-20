package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cipherTing/sael/gateway/internal/gateway"
)

// AdminAuditLog records one operator mutation or security-sensitive admin action.
type AdminAuditLog = gateway.AdminAuditLog

// AdminAuditLogFilter filters paginated admin audit logs.
type AdminAuditLogFilter = gateway.AdminAuditLogFilter

// AdminAuditLogPage returns one page of admin audit logs and the matching total.
type AdminAuditLogPage = gateway.AdminAuditLogPage

// WriteAdminAuditLog persists one admin audit log entry.
func (s *PG) WriteAdminAuditLog(ctx context.Context, entry AdminAuditLog) error {
	if entry.Actor == "" {
		entry.Actor = "admin"
	}
	if entry.Status == "" {
		entry.Status = "ok"
	}
	var beforeArg, afterArg any
	if len(entry.BeforeJSON) > 0 {
		raw, err := sanitizeJSONBytes(entry.BeforeJSON)
		if err != nil {
			return err
		}
		beforeArg = raw
	}
	if len(entry.AfterJSON) > 0 {
		raw, err := sanitizeJSONBytes(entry.AfterJSON)
		if err != nil {
			return err
		}
		afterArg = raw
	}
	if entry.Time.IsZero() {
		_, err := s.pool.Exec(ctx, `INSERT INTO gateway_admin_audit_logs
			(actor, action, target_type, target_id, summary, before_json, after_json, client_ip, status)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
			postgresText(entry.Actor),
			postgresText(entry.Action),
			postgresText(entry.TargetType),
			postgresText(entry.TargetID),
			postgresText(entry.Summary),
			beforeArg,
			afterArg,
			postgresText(entry.ClientIP),
			postgresText(entry.Status),
		)
		return err
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_admin_audit_logs
		(time, actor, action, target_type, target_id, summary, before_json, after_json, client_ip, status)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		entry.Time.UTC(),
		postgresText(entry.Actor),
		postgresText(entry.Action),
		postgresText(entry.TargetType),
		postgresText(entry.TargetID),
		postgresText(entry.Summary),
		beforeArg,
		afterArg,
		postgresText(entry.ClientIP),
		postgresText(entry.Status),
	)
	return err
}

func sanitizeJSONBytes(raw json.RawMessage) ([]byte, error) {
	if !json.Valid(raw) {
		return nil, errors.New("invalid audit log json payload")
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return marshalPostgresJSON(v)
}

// ListAdminAuditLogs returns filtered, paginated admin audit log entries newest first.
func (s *PG) ListAdminAuditLogs(ctx context.Context, filter AdminAuditLogFilter) (AdminAuditLogPage, error) {
	out := AdminAuditLogPage{Items: []AdminAuditLog{}}
	if filter.Limit < 1 || filter.Limit > 200 {
		filter.Limit = 50
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}
	filter.Action = strings.TrimSpace(filter.Action)
	filter.Search = strings.TrimSpace(filter.Search)

	var conds []string
	var args []any
	addArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if filter.Action != "" {
		conds = append(conds, "action = "+addArg(filter.Action))
	}
	if filter.Search != "" {
		p := addArg("%" + filter.Search + "%")
		conds = append(conds, fmt.Sprintf("(actor ILIKE %s OR action ILIKE %s OR target_type ILIKE %s OR target_id ILIKE %s OR summary ILIKE %s OR client_ip ILIKE %s)", p, p, p, p, p, p))
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}

	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM gateway_admin_audit_logs"+where, args...).Scan(&out.Total); err != nil {
		return out, err
	}
	if out.Total == 0 || int64(filter.Offset) >= out.Total {
		return out, nil
	}

	limitParam := addArg(filter.Limit + 1)
	offsetParam := addArg(filter.Offset)
	query := "SELECT id, time, actor, action, target_type, target_id, summary, before_json, after_json, client_ip, status FROM gateway_admin_audit_logs" +
		where + " ORDER BY time DESC, id DESC LIMIT " + limitParam + " OFFSET " + offsetParam

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var item AdminAuditLog
		var beforeRaw, afterRaw []byte
		if err := rows.Scan(
			&item.ID,
			&item.Time,
			&item.Actor,
			&item.Action,
			&item.TargetType,
			&item.TargetID,
			&item.Summary,
			&beforeRaw,
			&afterRaw,
			&item.ClientIP,
			&item.Status,
		); err != nil {
			return out, err
		}
		if len(beforeRaw) > 0 {
			item.BeforeJSON = json.RawMessage(beforeRaw)
		}
		if len(afterRaw) > 0 {
			item.AfterJSON = json.RawMessage(afterRaw)
		}
		out.Items = append(out.Items, item)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if len(out.Items) > filter.Limit {
		out.HasMore = true
		out.Items = out.Items[:filter.Limit]
	}
	return out, nil
}

// AlertConfig stores webhook notification rules and delivery guardrails.
type AlertConfig = gateway.AlertConfig

// AlertEvent records one alert trigger and webhook delivery result.
type AlertEvent = gateway.AlertEvent

func defaultAlertConfig() AlertConfig {
	return AlertConfig{
		OnClassifierError:   true,
		OnSpoolFallback:     true,
		OnBlockSpike:        false,
		BlockSpikeThreshold: 20,
		CooldownSeconds:     300,
	}
}

// AlertConfig loads the saved webhook alert settings, returning defaults if unconfigured.
func (s *PG) AlertConfig(ctx context.Context) (AlertConfig, error) {
	var raw []byte
	var updatedAt time.Time
	err := s.pool.QueryRow(ctx, "SELECT body, updated_at FROM gateway_alert_config WHERE id=1").Scan(&raw, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return defaultAlertConfig(), nil
	}
	if err != nil {
		return AlertConfig{}, err
	}
	cfg := defaultAlertConfig()
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return AlertConfig{}, err
	}
	cfg.HasSecret = cfg.Secret != ""
	cfg.UpdatedAt = updatedAt
	return cfg, nil
}

// UpdateAlertConfig saves webhook alert settings, preserving the stored secret when
// HasSecret is true and Secret is omitted.
func (s *PG) UpdateAlertConfig(ctx context.Context, cfg AlertConfig) (AlertConfig, error) {
	cfg.WebhookURL = strings.TrimSpace(cfg.WebhookURL)
	if cfg.CooldownSeconds <= 0 {
		cfg.CooldownSeconds = 300
	}
	if cfg.BlockSpikeThreshold < 0 {
		cfg.BlockSpikeThreshold = 0
	}
	if cfg.Secret == "" && cfg.HasSecret {
		existing, err := s.AlertConfig(ctx)
		if err != nil {
			return AlertConfig{}, err
		}
		cfg.Secret = existing.Secret
	}
	cfg.HasSecret = cfg.Secret != ""
	toStore := cfg
	toStore.UpdatedAt = time.Time{}
	raw, err := marshalPostgresJSON(toStore)
	if err != nil {
		return AlertConfig{}, err
	}
	var updatedAt time.Time
	err = s.pool.QueryRow(ctx, `INSERT INTO gateway_alert_config(id, body, updated_at)
		VALUES (1, $1, now())
		ON CONFLICT (id) DO UPDATE SET body = EXCLUDED.body, updated_at = now()
		RETURNING updated_at`, raw).Scan(&updatedAt)
	if err != nil {
		return AlertConfig{}, err
	}
	cfg.UpdatedAt = updatedAt
	return cfg, nil
}

// WriteAlertEvent persists one alert delivery record.
func (s *PG) WriteAlertEvent(ctx context.Context, event AlertEvent) error {
	if event.Time.IsZero() {
		_, err := s.pool.Exec(ctx, `INSERT INTO gateway_alert_events
			(kind, severity, title, message, delivered, error)
			VALUES ($1,$2,$3,$4,$5,$6)`,
			postgresText(event.Kind),
			postgresText(event.Severity),
			postgresText(event.Title),
			postgresText(event.Message),
			event.Delivered,
			postgresText(event.Error),
		)
		return err
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_alert_events
		(time, kind, severity, title, message, delivered, error)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		event.Time.UTC(),
		postgresText(event.Kind),
		postgresText(event.Severity),
		postgresText(event.Title),
		postgresText(event.Message),
		event.Delivered,
		postgresText(event.Error),
	)
	return err
}

// ListAlertEvents returns recent alert events newest first.
func (s *PG) ListAlertEvents(ctx context.Context, limit int) ([]AlertEvent, error) {
	if limit < 1 || limit > 200 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `SELECT id, time, kind, severity, title, message, delivered, error
		FROM gateway_alert_events ORDER BY time DESC, id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AlertEvent{}
	for rows.Next() {
		var item AlertEvent
		if err := rows.Scan(&item.ID, &item.Time, &item.Kind, &item.Severity, &item.Title, &item.Message, &item.Delivered, &item.Error); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
