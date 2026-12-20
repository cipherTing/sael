-- 017_perf_ops_overhaul.sql: 30-day retention default, covering & composite indexes,
-- generated filter columns, admin audit logs, webhook alerting, and Review API key controls.

-- 1. Policy retention default (30 days) and updated_at invariant.
ALTER TABLE gateway_policy
    ADD COLUMN IF NOT EXISTS updated_at timestamptz NOT NULL DEFAULT now();
ALTER TABLE gateway_policy
    ALTER COLUMN updated_at SET DEFAULT now();
UPDATE gateway_policy
SET body = jsonb_set(body, '{retention_days}', '30'::jsonb, true),
    updated_at = now()
WHERE id = 1
  AND (body->'retention_days' IS NULL OR body->'retention_days' = 'null'::jsonb);

-- 2. Generated columns on audit_events so admin queries avoid JSONB extraction on filter paths.
ALTER TABLE audit_events
    ADD COLUMN IF NOT EXISTS risk_session_id text GENERATED ALWAYS AS (coalesce(body->>'session_id', '')) STORED,
    ADD COLUMN IF NOT EXISTS risk_scene_id text GENERATED ALWAYS AS (coalesce(body->'decision'->>'scene_id', '')) STORED,
    ADD COLUMN IF NOT EXISTS risk_scene_name text GENERATED ALWAYS AS (coalesce(body->'decision'->>'scene_name', '')) STORED,
    ADD COLUMN IF NOT EXISTS risk_error_kind text GENERATED ALWAYS AS (coalesce(body->>'error_kind', '')) STORED,
    ADD COLUMN IF NOT EXISTS risk_transport text GENERATED ALWAYS AS (coalesce(body->>'transport', '')) STORED,
    ADD COLUMN IF NOT EXISTS risk_text_folded boolean GENERATED ALWAYS AS (CASE WHEN body->>'text_folded' = 'true' THEN true ELSE false END) STORED;

-- 3. Covering index for risk sources and composite indexes for admin queries & pruning.
CREATE INDEX IF NOT EXISTS audit_events_risk_sources_v2_idx
    ON audit_events (kind, request_source, time DESC)
    INCLUDE (
        action,
        risk_client_ip,
        risk_session_id,
        risk_credential_id,
        risk_model,
        risk_protocol,
        risk_scene_id,
        risk_scene_name,
        risk_error_kind,
        risk_transport,
        risk_text_folded
    );

CREATE INDEX IF NOT EXISTS audit_events_kind_time_idx
    ON audit_events (kind, time DESC, id DESC);
CREATE INDEX IF NOT EXISTS audit_events_time_id_idx
    ON audit_events (time DESC, id DESC);
CREATE INDEX IF NOT EXISTS audit_events_request_source_idx
    ON audit_events (request_source, time DESC);
CREATE INDEX IF NOT EXISTS audit_events_risk_credential_idx
    ON audit_events (risk_credential_id)
    WHERE risk_credential_id <> '';

CREATE INDEX IF NOT EXISTS gateway_measurements_metric_bucket_idx
    ON gateway_measurements_minute (metric, bucket DESC);
CREATE INDEX IF NOT EXISTS gateway_scene_matches_bucket_idx
    ON gateway_scene_matches_minute (bucket DESC);
CREATE INDEX IF NOT EXISTS gateway_jev_errors_bucket_idx
    ON gateway_jev_errors_minute (bucket DESC);

CREATE INDEX IF NOT EXISTS review_api_counts_key_bucket_idx
    ON review_api_counts_minute (key_id, bucket DESC);
CREATE INDEX IF NOT EXISTS review_api_scene_counts_bucket_idx
    ON review_api_scene_counts_minute (bucket DESC);
CREATE INDEX IF NOT EXISTS review_api_latency_bucket_idx
    ON review_api_latency_minute (bucket DESC);

CREATE INDEX IF NOT EXISTS gateway_credentials_retained_at_idx
    ON gateway_credentials (retained_at);

-- Track replay timestamp so 30-day Prune can safely clean old replayed_counts rows.
ALTER TABLE replayed_counts
    ADD COLUMN IF NOT EXISTS created_at timestamptz NOT NULL DEFAULT now();
CREATE INDEX IF NOT EXISTS replayed_counts_created_at_idx
    ON replayed_counts (created_at);

-- 4. Admin audit logs table.
CREATE TABLE IF NOT EXISTS gateway_admin_audit_logs (
    id bigserial PRIMARY KEY,
    time timestamptz NOT NULL DEFAULT now(),
    actor text NOT NULL,
    action text NOT NULL,
    target_type text NOT NULL,
    target_id text NOT NULL DEFAULT '',
    summary text NOT NULL DEFAULT '',
    before_json jsonb,
    after_json jsonb,
    client_ip text NOT NULL DEFAULT '',
    status text NOT NULL DEFAULT 'ok'
);
CREATE INDEX IF NOT EXISTS gateway_admin_audit_logs_time_idx
    ON gateway_admin_audit_logs (time DESC, id DESC);
CREATE INDEX IF NOT EXISTS gateway_admin_audit_logs_action_time_idx
    ON gateway_admin_audit_logs (action, time DESC, id DESC);

-- 5. Alert configuration & delivery history tables.
CREATE TABLE IF NOT EXISTS gateway_alert_config (
    id integer PRIMARY KEY DEFAULT 1 CHECK (id = 1),
    body jsonb NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS gateway_alert_events (
    id bigserial PRIMARY KEY,
    time timestamptz NOT NULL DEFAULT now(),
    kind text NOT NULL,
    severity text NOT NULL,
    title text NOT NULL,
    message text NOT NULL,
    delivered boolean NOT NULL DEFAULT false,
    error text NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS gateway_alert_events_time_idx
    ON gateway_alert_events (time DESC, id DESC);

-- 6. Review API key enable/disable & note columns.
ALTER TABLE review_api_keys
    ADD COLUMN IF NOT EXISTS disabled boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS note text NOT NULL DEFAULT '';

-- 7. Ensure policy_changes carries an id column for rollback targeting.
ALTER TABLE policy_changes
    ADD COLUMN IF NOT EXISTS id bigserial;
