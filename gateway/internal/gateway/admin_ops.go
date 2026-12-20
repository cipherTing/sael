package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cipherTing/sael/gateway/internal/policy"
	"github.com/cipherTing/sael/gateway/internal/privacy"
)

// ErrConflict indicates an optimistic locking conflict when saving configuration.
var ErrConflict = errors.New("conflict")

// SessionBlockRecord describes one active frozen session.
type SessionBlockRecord struct {
	ID                  string    `json:"id"`
	Scope               string    `json:"scope"`
	KeyPreview          string    `json:"key_preview"`
	SessionID           string    `json:"session_id,omitempty"`
	CredentialID        string    `json:"credential_id,omitempty"`
	SceneID             string    `json:"scene_id"`
	SceneName           string    `json:"scene_name"`
	Reason              string    `json:"reason"`
	BlockedAt           time.Time `json:"blocked_at"`
	ExpiresAt           time.Time `json:"expires_at"`
	TTLRemainingSeconds int64     `json:"ttl_remaining_seconds"`
	KeyCount            int       `json:"key_count"`
}

// SessionBlockMeta persists one frozen session entry together with its backing keys.
type SessionBlockMeta struct {
	ID                  string    `json:"id"`
	Scope               string    `json:"scope"`
	KeyPreview          string    `json:"key_preview"`
	SessionID           string    `json:"session_id,omitempty"`
	CredentialID        string    `json:"credential_id,omitempty"`
	SceneID             string    `json:"scene_id"`
	SceneName           string    `json:"scene_name"`
	Reason              string    `json:"reason"`
	BlockedAt           time.Time `json:"blocked_at"`
	ExpiresAt           time.Time `json:"expires_at"`
	TTLRemainingSeconds int64     `json:"ttl_remaining_seconds"`
	KeyCount            int       `json:"key_count"`
	Keys                []string  `json:"keys,omitempty"`
}

// SessionBlockMetaStore records rich metadata when the data plane freezes a session.
type SessionBlockMetaStore interface {
	PutSessionBlockMeta(ctx context.Context, meta SessionBlockMeta) error
}

// SessionBlockBatchUnfreezer removes multiple frozen sessions in one batch call.
type SessionBlockBatchUnfreezer interface {
	UnfreezeSessionBlocksBatch(ctx context.Context, ids []string) (int, []string, error)
}

// SessionBlockAdminStore inspects and unfreezes active session blocks.
type SessionBlockAdminStore interface {
	ListSessionBlocks(ctx context.Context) ([]SessionBlockRecord, error)
	UnfreezeSessionBlock(ctx context.Context, id string) ([]string, error)
	CountSessionBlocks(ctx context.Context) (int, error)
}

// SessionBlockCounter reports the count of currently active frozen sessions.
type SessionBlockCounter interface {
	CountSessionBlocks(ctx context.Context) (int, error)
}

// AdminAuditLog records one operator mutation or sensitive admin action.
type AdminAuditLog struct {
	ID         int64           `json:"id"`
	Time       time.Time       `json:"time"`
	Actor      string          `json:"actor"`
	Action     string          `json:"action"`
	TargetType string          `json:"target_type"`
	TargetID   string          `json:"target_id"`
	Summary    string          `json:"summary"`
	BeforeJSON json.RawMessage `json:"before_json,omitempty"`
	AfterJSON  json.RawMessage `json:"after_json,omitempty"`
	ClientIP   string          `json:"client_ip"`
	Status     string          `json:"status"`
}

// AdminAuditLogFilter selects a page of operator audit logs.
type AdminAuditLogFilter struct {
	Action string
	Search string
	Limit  int
	Offset int
}

// AdminAuditLogPage is the paginated response for GET /admin/audit-logs.
type AdminAuditLogPage struct {
	Items   []AdminAuditLog `json:"items"`
	HasMore bool            `json:"has_more"`
	Total   int64           `json:"total"`
}

// AuditLogStore persists and queries operator audit logs.
type AuditLogStore interface {
	WriteAdminAuditLog(ctx context.Context, entry AdminAuditLog) error
	ListAdminAuditLogs(ctx context.Context, filter AdminAuditLogFilter) (AdminAuditLogPage, error)
}

// AlertConfig controls webhook alerting rules and cooldown deduplication.
type AlertConfig struct {
	Enabled             bool      `json:"enabled"`
	WebhookURL          string    `json:"webhook_url"`
	Secret              string    `json:"secret,omitempty"`
	HasSecret           bool      `json:"has_secret"`
	OnClassifierError   bool      `json:"on_classifier_error"`
	OnSpoolFallback     bool      `json:"on_spool_fallback"`
	OnBlockSpike        bool      `json:"on_block_spike"`
	BlockSpikeThreshold int       `json:"block_spike_threshold"`
	CooldownSeconds     int       `json:"cooldown_seconds"`
	UpdatedAt           time.Time `json:"updated_at,omitzero"`
}

// AlertEvent records one fired alert notification and its delivery status.
type AlertEvent struct {
	ID        int64     `json:"id"`
	Time      time.Time `json:"time"`
	Kind      string    `json:"kind"`
	Severity  string    `json:"severity"`
	Title     string    `json:"title"`
	Message   string    `json:"message"`
	Delivered bool      `json:"delivered"`
	Error     string    `json:"error"`
}

// AlertStore persists webhook alert configuration and delivery history.
type AlertStore interface {
	AlertConfig(ctx context.Context) (AlertConfig, error)
	UpdateAlertConfig(ctx context.Context, cfg AlertConfig) (AlertConfig, error)
	WriteAlertEvent(ctx context.Context, event AlertEvent) error
	ListAlertEvents(ctx context.Context, limit int) ([]AlertEvent, error)
}

// ReviewCachePurger flushes cached review verdicts.
type ReviewCachePurger interface {
	PurgeReviewCache(ctx context.Context) (int64, error)
}

// PGHealthStore checks PostgreSQL connectivity and latency.
type PGHealthStore interface {
	PingPG(ctx context.Context) (time.Duration, error)
}

// SpoolStatusProvider reports local disk outage-spool state.
type SpoolStatusProvider interface {
	SpoolStatus() (spooling bool, pendingBytes int64, pendingLines int64)
}

// RedisHealthStore checks primary Redis connectivity, latency, and memory usage.
type RedisHealthStore interface {
	RedisHealth(ctx context.Context) (latency time.Duration, usedBytes int64, maxBytes int64, err error)
}

// RuntimeHealthStore combines PG, spool, and Redis health capabilities.
type RuntimeHealthStore interface {
	PGHealthStore
	SpoolStatusProvider
	RedisHealthStore
}

// EventQuery extends EventFilter with transport, folding, and keyset pagination.
type EventQuery struct {
	EventFilter
	Transport  string
	Folded     *bool
	BeforeTime time.Time
	BeforeID   string
}

// EventCursor identifies the keyset pagination boundary for /admin/events?paged=1.
type EventCursor struct {
	BeforeTime string `json:"before_time"`
	BeforeID   string `json:"before_id"`
}

// EventPage is the paged response envelope for GET /admin/events?paged=1.
type EventPage struct {
	Items      []Event      `json:"items"`
	HasMore    bool         `json:"has_more"`
	NextCursor *EventCursor `json:"next_cursor,omitempty"`
}

// EventQueryStore queries events using extended filter and keyset pagination options.
type EventQueryStore interface {
	QueryEvents(ctx context.Context, query EventQuery) ([]Event, error)
}

// EventStreamer streams events matching an EventFilter for bounded-memory export.
type EventStreamer interface {
	StreamEvents(ctx context.Context, filter EventFilter, fn func(Event) error) error
}

// EventQueryStreamer streams events matching a full EventQuery for export.
type EventQueryStreamer interface {
	StreamEventQuery(ctx context.Context, query EventQuery, fn func(Event) error) error
}

// ObservedModelsStore returns distinct model names observed in recent traffic.
type ObservedModelsStore interface {
	ObservedModels(ctx context.Context) ([]string, error)
}

// RealtimeRPMStore provides rolling 1m/5m/15m and peak RPM figures.
type RealtimeRPMStore interface {
	RealtimeRPM(ctx context.Context, endpoint, model string) (RealtimeRPM, error)
}

// PolicyMetaStore reads the saved policy's last update timestamp.
type PolicyMetaStore interface {
	PolicyUpdatedAt(ctx context.Context) (time.Time, error)
}

// PolicyOptimisticStore updates policy while enforcing an optional expected_updated_at check.
type PolicyOptimisticStore interface {
	UpdatePolicyWithLock(ctx context.Context, update PolicyUpdate, actor string, expectedUpdatedAt *time.Time) (policy.Policy, time.Time, error)
}

// PolicyChangeRecord represents a saved policy change with a persistent ID for rollback.
type PolicyChangeRecord struct {
	ID     int64         `json:"id"`
	Time   time.Time     `json:"time"`
	Actor  string        `json:"actor"`
	Before policy.Policy `json:"before"`
	After  policy.Policy `json:"after"`
}

// PolicyRollbackStore lists policy changes with IDs and restores a historical snapshot.
type PolicyRollbackStore interface {
	ListPolicyChanges(ctx context.Context) ([]PolicyChangeRecord, error)
	RollbackPolicyChange(ctx context.Context, id int64, actor string) (policy.Policy, error)
}

// TrustedCredentialQuery extends TrustedCredentialFilter with sampling filter and sort mode.
type TrustedCredentialQuery struct {
	TrustedCredentialFilter
	SampleFilter string
	Sort         string
}

// TrustedKeyQueryStore lists trusted credentials with sample_filter and sort support.
type TrustedKeyQueryStore interface {
	TrustedCredentialsQuery(ctx context.Context, idle time.Duration, query TrustedCredentialQuery) (TrustedCredentials, error)
}

// TrustedKeyBatchStore updates sample rates for multiple credentials atomically.
type TrustedKeyBatchStore interface {
	SetKeySampleRateBatch(ctx context.Context, ids []string, rate int) (int, error)
}

// KeySampleRateDeleter removes a per-credential sampling rate override.
type KeySampleRateDeleter interface {
	DeleteKeySampleRate(ctx context.Context, fingerprint string) error
}

// ReviewAPIKeyUpdater updates mutable fields on a Review API key.
type ReviewAPIKeyUpdater interface {
	UpdateReviewAPIKey(ctx context.Context, id string, name, note *string, disabled *bool) (ReviewAPIKey, error)
}

type reviewAPIKeyValueUpdater interface {
	UpdateReviewAPIKey(ctx context.Context, id, name, note string, disabled bool) (ReviewAPIKey, error)
}

// AdminSessionMeta describes an active administrator session without exposing raw cookies.
type AdminSessionMeta struct {
	ID        string    `json:"id"`
	ClientIP  string    `json:"client_ip"`
	UserAgent string    `json:"user_agent"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Current   bool      `json:"current"`
}

// AdminSessionMetaStore persists and lists active administrator session metadata.
type AdminSessionMetaStore interface {
	PutAdminSessionMeta(ctx context.Context, meta AdminSessionMeta, ttl time.Duration) error
	ListAdminSessions(ctx context.Context) ([]AdminSessionMeta, error)
}

// wsSessionInvalidator matches Server.InvalidateFrozenSessions added by be-core-guard.
type wsSessionInvalidator interface {
	InvalidateFrozenSessions(keys ...string)
}

// classifierModeProvider matches Server.ClassifierModeName added by be-core-guard.
type classifierModeProvider interface {
	ClassifierModeName() string
}

// RuntimeDiagnosis is an actionable health diagnostic item surfaced on GET /admin/runtime.
type RuntimeDiagnosis struct {
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Impact   string `json:"impact"`
	Action   string `json:"action"`
	Route    string `json:"route"`
}

// PostgresDependencyStatus summarizes PostgreSQL and local outage-spool status.
type PostgresDependencyStatus struct {
	Status     string `json:"status"`
	LatencyMS  int64  `json:"latency_ms"`
	Spooling   bool   `json:"spooling"`
	SpoolBytes int64  `json:"spool_bytes"`
	SpoolLines int64  `json:"spool_lines"`
}

// RedisDependencyStatus summarizes primary Redis status and memory consumption.
type RedisDependencyStatus struct {
	Status          string `json:"status"`
	LatencyMS       int64  `json:"latency_ms"`
	UsedMemoryBytes int64  `json:"used_memory_bytes"`
	MaxMemoryBytes  int64  `json:"maxmemory_bytes"`
}

// ReviewCacheDependencyStatus summarizes disposable review cache status.
type ReviewCacheDependencyStatus struct {
	Status    string  `json:"status"`
	LatencyMS int64   `json:"latency_ms"`
	Keys      int64   `json:"keys"`
	HitRate   float64 `json:"hit_rate"`
}

// ClassifierDependencyStatus summarizes classifier connectivity and latest errors.
type ClassifierDependencyStatus struct {
	Status        string    `json:"status"`
	LatencyMS     int64     `json:"latency_ms,omitempty"`
	LastCheckedAt time.Time `json:"last_checked_at,omitzero"`
	LastErrorKind string    `json:"last_error_kind,omitempty"`
	LastErrorAt   time.Time `json:"last_error_at,omitzero"`
}

// UpstreamDependencyStatus summarizes the configured upstream and last probe result.
type UpstreamDependencyStatus struct {
	URL          string     `json:"url"`
	Status       string     `json:"status"`
	LatencyMS    int64      `json:"latency_ms,omitempty"`
	LastProbedAt *time.Time `json:"last_probed_at,omitempty"`
	Error        string     `json:"error,omitempty"`
}

// RuntimeDependencies groups all dependency health views for GET /admin/runtime.
type RuntimeDependencies struct {
	Postgres    PostgresDependencyStatus    `json:"postgres"`
	Redis       RedisDependencyStatus       `json:"redis"`
	ReviewCache ReviewCacheDependencyStatus `json:"review_cache"`
	Classifier  ClassifierDependencyStatus  `json:"classifier"`
	Upstream    UpstreamDependencyStatus    `json:"upstream"`
}

// RuntimeGuardrails reports runtime memory, concurrency, and body admission guardrails.
type RuntimeGuardrails struct {
	MaxBodyBytes           int64  `json:"max_body_bytes"`
	MaxInFlightBodyBytes   int64  `json:"max_in_flight_body_bytes"`
	InFlightBodyBytes      int64  `json:"in_flight_body_bytes"`
	BodyReadTimeoutMS      int64  `json:"body_read_timeout_ms"`
	WSReadLimit            int64  `json:"ws_read_limit"`
	AsyncReviewConcurrency int    `json:"async_review_concurrency"`
	ReviewActive           int    `json:"review_active"`
	ReviewAPIMaxConcurrent int    `json:"review_api_max_concurrent"`
	ReviewAPIActive        int64  `json:"review_api_active"`
	WSActiveConns          int64  `json:"ws_active_conns"`
	GoMemLimitBytes        int64  `json:"go_mem_limit_bytes"`
	HeapAllocBytes         uint64 `json:"heap_alloc_bytes"`
}

// RuntimeResponse is the unified GET /admin/runtime payload preserving all legacy top-level fields.
type RuntimeResponse struct {
	Classifier          string              `json:"classifier"`
	LastCheckedAt       time.Time           `json:"last_checked_at,omitzero"`
	LastErrorKind       string              `json:"last_error_kind,omitempty"`
	LastErrorAt         time.Time           `json:"last_error_at,omitzero"`
	ClassifierMode      string              `json:"classifier_mode"`
	HealthScore         int                 `json:"health_score"`
	Diagnosis           []RuntimeDiagnosis  `json:"diagnosis"`
	Dependencies        RuntimeDependencies `json:"dependencies"`
	Guardrails          RuntimeGuardrails   `json:"guardrails"`
	ActiveSessionBlocks int                 `json:"active_session_blocks"`
	PolicyUpdatedAt     string              `json:"policy_updated_at,omitempty"`
}

// UpstreamProbeResult is returned by POST /admin/upstream/probe and cached for GET /admin/runtime.
type UpstreamProbeResult struct {
	OK         bool      `json:"ok"`
	URL        string    `json:"url"`
	StatusCode int       `json:"status_code"`
	LatencyMS  int64     `json:"latency_ms"`
	ProbedAt   time.Time `json:"probed_at"`
	Error      string    `json:"error"`
}

const (
	maxFallbackAuditLogs   = 200
	maxFallbackAlertEvents = 200
	maxProbeDrainBytes     = 4 << 10
)

type blockSpikeSlot struct {
	sec   int64
	count int64
}

type opsState struct {
	probeMu         sync.RWMutex
	lastProbe       *UpstreamProbeResult
	probeHTTPClient *http.Client

	policyMu        sync.RWMutex
	policyUpdatedAt time.Time

	sessionsMu sync.RWMutex
	sessions   map[string]AdminSessionMeta

	auditMu     sync.RWMutex
	auditLogs   []AdminAuditLog
	auditNextID int64

	alertMu             sync.RWMutex
	alertConfig         AlertConfig
	hasAlertConfig      bool
	alertConfigLoadedAt time.Time
	alertEvents         []AlertEvent
	alertCooldowns      map[string]time.Time
	alertNextID         int64
	alertHTTPClient     *http.Client
	alertSem            chan struct{}
	alertWG             sync.WaitGroup

	blockSpikeMu    sync.Mutex
	blockSpikeSlots [60]blockSpikeSlot

	lastSpoolAlertCheckNS atomic.Int64
}

var serverOpsStates sync.Map // map[*Server]*opsState

func (s *Server) ops() *opsState {
	if v, ok := serverOpsStates.Load(s); ok {
		return v.(*opsState)
	}
	st := &opsState{
		sessions:       make(map[string]AdminSessionMeta),
		alertCooldowns: make(map[string]time.Time),
		alertSem:       make(chan struct{}, 4),
		probeHTTPClient: &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		alertHTTPClient: &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	actual, _ := serverOpsStates.LoadOrStore(s, st)
	return actual.(*opsState)
}

func (o *opsState) setLastProbe(res UpstreamProbeResult) {
	o.probeMu.Lock()
	cp := res
	o.lastProbe = &cp
	o.probeMu.Unlock()
}

func (o *opsState) getLastProbe() *UpstreamProbeResult {
	o.probeMu.RLock()
	defer o.probeMu.RUnlock()
	if o.lastProbe == nil {
		return nil
	}
	cp := *o.lastProbe
	return &cp
}

func (o *opsState) setPolicyUpdatedAt(t time.Time) {
	o.policyMu.Lock()
	o.policyUpdatedAt = t.UTC()
	o.policyMu.Unlock()
}

func (o *opsState) getPolicyUpdatedAt() time.Time {
	o.policyMu.RLock()
	defer o.policyMu.RUnlock()
	return o.policyUpdatedAt
}

func (o *opsState) putSession(meta AdminSessionMeta) {
	o.sessionsMu.Lock()
	o.sessions[meta.ID] = meta
	o.sessionsMu.Unlock()
}

func (o *opsState) deleteSession(id string) {
	o.sessionsMu.Lock()
	delete(o.sessions, id)
	o.sessionsMu.Unlock()
}

func (o *opsState) getSession(id string) (AdminSessionMeta, bool) {
	o.sessionsMu.RLock()
	defer o.sessionsMu.RUnlock()
	meta, ok := o.sessions[id]
	return meta, ok
}

func (o *opsState) listSessions() []AdminSessionMeta {
	o.sessionsMu.RLock()
	defer o.sessionsMu.RUnlock()
	out := make([]AdminSessionMeta, 0, len(o.sessions))
	for _, meta := range o.sessions {
		out = append(out, meta)
	}
	return out
}

func (o *opsState) appendFallbackAudit(entry AdminAuditLog) {
	o.auditMu.Lock()
	defer o.auditMu.Unlock()
	o.auditNextID++
	if entry.ID == 0 {
		entry.ID = o.auditNextID
	}
	o.auditLogs = append(o.auditLogs, entry)
	if len(o.auditLogs) > maxFallbackAuditLogs {
		o.auditLogs = o.auditLogs[len(o.auditLogs)-maxFallbackAuditLogs:]
	}
}

func (o *opsState) listFallbackAudits(filter AdminAuditLogFilter) AdminAuditLogPage {
	o.auditMu.RLock()
	snapshot := append([]AdminAuditLog(nil), o.auditLogs...)
	o.auditMu.RUnlock()
	search := strings.ToLower(strings.TrimSpace(filter.Search))
	action := strings.TrimSpace(filter.Action)
	matched := make([]AdminAuditLog, 0, len(snapshot))
	for i := len(snapshot) - 1; i >= 0; i-- {
		item := snapshot[i]
		if action != "" && item.Action != action {
			continue
		}
		if search != "" {
			haystack := strings.ToLower(item.Action + " " + item.TargetType + " " + item.TargetID + " " + item.Summary + " " + item.Actor + " " + item.ClientIP)
			if !strings.Contains(haystack, search) {
				continue
			}
		}
		matched = append(matched, item)
	}
	total := int64(len(matched))
	offset := max(0, filter.Offset)
	limit := filter.Limit
	if limit < 1 || limit > 100 {
		limit = 50
	}
	if offset >= len(matched) {
		return AdminAuditLogPage{Items: []AdminAuditLog{}, HasMore: false, Total: total}
	}
	end := min(len(matched), offset+limit)
	return AdminAuditLogPage{
		Items:   matched[offset:end],
		HasMore: end < len(matched),
		Total:   total,
	}
}

func eventExtraFields(e Event) (transport string, folded bool, omitted int) {
	return e.Transport, e.TextFolded, e.OmittedChars
}

func policyStructUpdatedAt(p policy.Policy) time.Time {
	return p.UpdatedAt
}

func policyChangeStructID(c PolicyChange) int64 {
	return c.ID
}

func (s *Server) currentPolicyUpdatedAt(ctx context.Context, p policy.Policy) time.Time {
	if ts := policyStructUpdatedAt(p); !ts.IsZero() {
		return ts.UTC()
	}
	if ms, ok := s.Store.(PolicyMetaStore); ok {
		if ts, err := ms.PolicyUpdatedAt(ctx); err == nil && !ts.IsZero() {
			return ts.UTC()
		}
	}
	return s.ops().getPolicyUpdatedAt()
}

func timestampsMatch(a, b time.Time) bool {
	if a.IsZero() || b.IsZero() {
		return a.IsZero() && b.IsZero()
	}
	diff := a.UTC().Sub(b.UTC())
	if diff < 0 {
		diff = -diff
	}
	// Accept sub-millisecond rounding differences between PostgreSQL TIMESTAMPTZ and JS ISO strings.
	if b.Nanosecond() == 0 && diff < time.Second {
		return a.UTC().Truncate(time.Second).Equal(b.UTC())
	}
	return diff < time.Millisecond
}

func policyPayloadWithMeta(p policy.Policy, updatedAt time.Time, questions []policy.Question) (map[string]any, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	out := make(map[string]any)
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if !updatedAt.IsZero() {
		out["updated_at"] = updatedAt.UTC().Format(time.RFC3339Nano)
	} else {
		delete(out, "updated_at")
	}
	if questions != nil {
		out["questions"] = questions
	}
	return out, nil
}

func (s *Server) recordAdminAudit(r *http.Request, action, targetType, targetID, summary string, before, after any) {
	entry := AdminAuditLog{
		Time:       time.Now().UTC(),
		Actor:      "admin",
		Action:     action,
		TargetType: targetType,
		TargetID:   targetID,
		Summary:    summary,
		ClientIP:   s.clientIP(r),
		Status:     "ok",
	}
	if before != nil {
		if raw, err := json.Marshal(before); err == nil {
			entry.BeforeJSON = raw
		}
	}
	if after != nil {
		if raw, err := json.Marshal(after); err == nil {
			entry.AfterJSON = raw
		}
	}
	if as, ok := s.Store.(AuditLogStore); ok {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
		defer cancel()
		if err := as.WriteAdminAuditLog(ctx, entry); err != nil {
			slog.Warn("admin audit log write failed", "action", action, "error", err)
		}
		return
	}
	s.ops().appendFallbackAudit(entry)
}

func (s *Server) adminOps(w http.ResponseWriter, r *http.Request) bool {
	switch {
	case r.URL.Path == "/admin/runtime" && r.Method == http.MethodGet:
		s.handleRuntime(w, r)
		return true
	case r.URL.Path == "/admin/upstream/probe" && r.Method == http.MethodPost:
		s.handleUpstreamProbe(w, r)
		return true
	case r.URL.Path == "/admin/session-blocks" && r.Method == http.MethodGet:
		s.handleListSessionBlocks(w, r)
		return true
	case r.URL.Path == "/admin/session-blocks/unfreeze-batch" && r.Method == http.MethodPost:
		s.handleUnfreezeSessionBlocksBatch(w, r)
		return true
	case strings.HasPrefix(r.URL.Path, "/admin/session-blocks/") && r.Method == http.MethodDelete:
		s.handleUnfreezeSessionBlock(w, r)
		return true
	case r.URL.Path == "/admin/policy-changes" && r.Method == http.MethodGet:
		s.handlePolicyChanges(w, r)
		return true
	case strings.HasPrefix(r.URL.Path, "/admin/policy-changes/") && strings.HasSuffix(r.URL.Path, "/rollback") && r.Method == http.MethodPost:
		s.handlePolicyRollback(w, r)
		return true
	case r.URL.Path == "/admin/models" && r.Method == http.MethodGet:
		s.handleObservedModels(w, r)
		return true
	case r.URL.Path == "/admin/audit-logs" && r.Method == http.MethodGet:
		s.handleAuditLogs(w, r)
		return true
	case r.URL.Path == "/admin/sessions" && r.Method == http.MethodGet:
		s.handleListAdminSessions(w, r)
		return true
	case strings.HasPrefix(r.URL.Path, "/admin/sessions/") && r.Method == http.MethodDelete:
		s.handleDeleteAdminSession(w, r)
		return true
	case r.URL.Path == "/admin/events/export" && r.Method == http.MethodGet:
		s.handleExportEvents(w, r)
		return true
	case r.URL.Path == "/admin/metrics" && r.Method == http.MethodGet:
		s.serveMetrics(w, r)
		return true
	case strings.HasPrefix(r.URL.Path, "/admin/alerts/"):
		return s.handleAlerts(w, r)
	}
	return false
}

func (s *Server) detectClassifierMode() string {
	if provider, ok := any(s).(classifierModeProvider); ok {
		if mode := strings.TrimSpace(provider.ClassifierModeName()); mode != "" {
			return mode
		}
	}
	if s.Classifier != nil {
		typeName := strings.ToLower(fmt.Sprintf("%T", s.Classifier))
		if strings.Contains(typeName, "cli") {
			return "cli"
		}
		if strings.Contains(typeName, "inprocess") || strings.Contains(typeName, "sdk") {
			return "in_process"
		}
	}
	if mode := strings.ToLower(strings.TrimSpace(os.Getenv("SAEL_CLASSIFIER_MODE"))); mode == "cli" || mode == "in_process" {
		return mode
	}
	return "in_process"
}

func (s *Server) collectGuardrails() RuntimeGuardrails {
	snap := s.GuardrailsSnapshot()
	var heap uint64
	if snap.HeapAllocBytes > 0 {
		heap = uint64(snap.HeapAllocBytes)
	}
	return RuntimeGuardrails{
		MaxBodyBytes:           snap.MaxBodyBytes,
		MaxInFlightBodyBytes:   snap.MaxInFlightBodyBytes,
		InFlightBodyBytes:      snap.InFlightBodyBytes,
		BodyReadTimeoutMS:      snap.BodyReadTimeoutMS,
		WSReadLimit:            snap.WSReadLimit,
		AsyncReviewConcurrency: snap.AsyncReviewConcurrency,
		ReviewActive:           snap.ReviewActive,
		ReviewAPIMaxConcurrent: snap.ReviewAPIMaxConcurrent,
		ReviewAPIActive:        snap.ReviewAPIActive,
		WSActiveConns:          snap.WSActiveConns,
		GoMemLimitBytes:        snap.GoMemLimitBytes,
		HeapAllocBytes:         heap,
	}
}

func (s *Server) handleRuntime(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	s.statusMu.Lock()
	classifierState := s.classifierState
	if classifierState == "" {
		classifierState = "not_checked"
	}
	lastCheckedAt := s.lastCheckedAt
	lastErrorKind := s.lastErrorKind
	lastErrorAt := s.lastErrorAt
	s.statusMu.Unlock()

	resp := RuntimeResponse{
		Classifier:     classifierState,
		LastCheckedAt:  lastCheckedAt,
		LastErrorKind:  lastErrorKind,
		LastErrorAt:    lastErrorAt,
		ClassifierMode: s.detectClassifierMode(),
		Diagnosis:      []RuntimeDiagnosis{},
		Guardrails:     s.collectGuardrails(),
	}

	// 1. Policy + PostgreSQL dependency health
	var currentPolicy policy.Policy
	var policyErr error
	if pgHealth, ok := s.Store.(PGHealthStore); ok {
		lat, err := pgHealth.PingPG(ctx)
		if err != nil {
			resp.Dependencies.Postgres.Status = "error"
		} else {
			resp.Dependencies.Postgres.Status = "ok"
			resp.Dependencies.Postgres.LatencyMS = lat.Milliseconds()
		}
		currentPolicy, policyErr = s.Store.Policy(ctx)
	} else {
		started := time.Now()
		currentPolicy, policyErr = s.Store.Policy(ctx)
		resp.Dependencies.Postgres.LatencyMS = time.Since(started).Milliseconds()
		if policyErr != nil {
			resp.Dependencies.Postgres.Status = "error"
		} else {
			resp.Dependencies.Postgres.Status = "ok"
		}
	}
	if spoolProvider, ok := s.Store.(SpoolStatusProvider); ok {
		spooling, pendingBytes, pendingLines := spoolProvider.SpoolStatus()
		resp.Dependencies.Postgres.Spooling = spooling
		resp.Dependencies.Postgres.SpoolBytes = pendingBytes
		resp.Dependencies.Postgres.SpoolLines = pendingLines
		if spooling && resp.Dependencies.Postgres.Status == "ok" {
			resp.Dependencies.Postgres.Status = "degraded"
		}
	}
	if policyErr == nil {
		if updatedAt := s.currentPolicyUpdatedAt(ctx, currentPolicy); !updatedAt.IsZero() {
			resp.PolicyUpdatedAt = updatedAt.UTC().Format(time.RFC3339Nano)
		}
	}

	// 2. Primary Redis dependency health
	if redisHealth, ok := s.Store.(RedisHealthStore); ok {
		lat, used, maxMem, err := redisHealth.RedisHealth(ctx)
		if err != nil {
			resp.Dependencies.Redis.Status = "error"
		} else {
			resp.Dependencies.Redis.Status = "ok"
			resp.Dependencies.Redis.LatencyMS = lat.Milliseconds()
			resp.Dependencies.Redis.UsedMemoryBytes = used
			resp.Dependencies.Redis.MaxMemoryBytes = maxMem
		}
	} else {
		resp.Dependencies.Redis.Status = "disabled"
	}

	// 3. Review Cache dependency health
	if s.ReviewCache == nil {
		resp.Dependencies.ReviewCache.Status = "disabled"
	} else if admin, ok := s.ReviewCache.(ReviewCacheAdmin); ok {
		started := time.Now()
		status, err := admin.Status(ctx)
		resp.Dependencies.ReviewCache.LatencyMS = time.Since(started).Milliseconds()
		if err != nil || !status.Available {
			resp.Dependencies.ReviewCache.Status = "error"
		} else {
			resp.Dependencies.ReviewCache.Status = "ok"
			resp.Dependencies.ReviewCache.Keys = status.Entries
			if status.Lookups > 0 {
				resp.Dependencies.ReviewCache.HitRate = math.Round(float64(status.Hits)/float64(status.Lookups)*10000) / 10000
			}
		}
	} else {
		resp.Dependencies.ReviewCache.Status = "ok"
	}

	// 4. Classifier dependency health
	resp.Dependencies.Classifier = ClassifierDependencyStatus{
		LatencyMS:     s.lastClassifierMS.Load(),
		LastCheckedAt: lastCheckedAt,
		LastErrorKind: lastErrorKind,
		LastErrorAt:   lastErrorAt,
	}
	jevCfg, jevErr := s.Store.Jev(ctx)
	switch {
	case jevErr != nil:
		resp.Dependencies.Classifier.Status = "error"
	case jevCfg.validate() != nil:
		resp.Dependencies.Classifier.Status = "unconfigured"
	case classifierState == "error":
		resp.Dependencies.Classifier.Status = "error"
	case !lastErrorAt.IsZero() && time.Since(lastErrorAt) < 5*time.Minute && classifierState != "ok":
		resp.Dependencies.Classifier.Status = "degraded"
	case classifierState == "not_checked":
		resp.Dependencies.Classifier.Status = "unknown"
	default:
		resp.Dependencies.Classifier.Status = "ok"
	}

	// 5. Upstream dependency health (uses cached probe result for current configured URL)
	upstreamCfg, upErr := s.Store.Upstream(ctx)
	if upErr == nil {
		resp.Dependencies.Upstream.URL = upstreamCfg.BaseURL
	}
	if probe := s.ops().getLastProbe(); probe != nil && probe.URL != "" && probe.URL == resp.Dependencies.Upstream.URL {
		probedAt := probe.ProbedAt
		resp.Dependencies.Upstream.LatencyMS = probe.LatencyMS
		resp.Dependencies.Upstream.LastProbedAt = &probedAt
		resp.Dependencies.Upstream.Error = probe.Error
		if probe.OK {
			resp.Dependencies.Upstream.Status = "ok"
		} else {
			resp.Dependencies.Upstream.Status = "error"
		}
	} else {
		resp.Dependencies.Upstream.Status = "unknown"
	}

	// 6. Active session blocks count
	if counter, ok := s.Store.(SessionBlockCounter); ok {
		if n, err := counter.CountSessionBlocks(ctx); err == nil {
			resp.ActiveSessionBlocks = n
		}
	} else if sb, ok := s.Store.(SessionBlockAdminStore); ok {
		if items, err := sb.ListSessionBlocks(ctx); err == nil {
			resp.ActiveSessionBlocks = len(items)
		}
	}

	// 7. Deterministic health score & actionable diagnosis
	score, diagnosis := evaluateRuntimeHealth(resp, currentPolicy, policyErr == nil)
	resp.HealthScore = score
	resp.Diagnosis = diagnosis

	// Trigger optional async alerts when critical degradation is active (cooldown-protected).
	if resp.Dependencies.Classifier.Status == "error" {
		s.NotifyAlert("classifier_error", "critical", "分类器调用异常", fmt.Sprintf("最近错误类型：%s", classifierErrorKindLabel(resp.LastErrorKind)))
	}
	if resp.Dependencies.Postgres.Spooling {
		s.NotifyAlert("spool_fallback", "warning", "本地故障队列正在积压", fmt.Sprintf("待重放 %d 行（%d 字节）", resp.Dependencies.Postgres.SpoolLines, resp.Dependencies.Postgres.SpoolBytes))
	}

	writeJSON(w, resp)
}

func classifierErrorKindLabel(kind string) string {
	switch kind {
	case "classifier_timeout":
		return "分类器响应超时"
	case "classifier_unreachable":
		return "无法连接分类器"
	case "classifier_http_error":
		return "分类器返回异常状态"
	default:
		return "分类服务异常"
	}
}

func evaluateRuntimeHealth(resp RuntimeResponse, p policy.Policy, hasPolicy bool) (int, []RuntimeDiagnosis) {
	score := 100
	diagnosis := []RuntimeDiagnosis{}

	switch resp.Dependencies.Postgres.Status {
	case "error":
		score -= 40
		diagnosis = append(diagnosis, RuntimeDiagnosis{
			Severity: "critical",
			Title:    "PostgreSQL 连接异常",
			Impact:   "策略保存、审计记录查询和历史统计将不可用，新事件将降级写入本地队列",
			Action:   "检查数据库连接与网络状态",
			Route:    "/settings?section=storage",
		})
	case "degraded":
		score -= 20
		diagnosis = append(diagnosis, RuntimeDiagnosis{
			Severity: "warning",
			Title:    "本地故障队列存在积压",
			Impact:   fmt.Sprintf("当前有 %d 条待重放记录（%d 字节），数据尚未完全落库", resp.Dependencies.Postgres.SpoolLines, resp.Dependencies.Postgres.SpoolBytes),
			Action:   "确认数据库写入恢复正常并等待后台自动重放完成",
			Route:    "/settings?section=storage",
		})
	}

	if resp.Dependencies.Redis.Status == "error" {
		score -= 25
		diagnosis = append(diagnosis, RuntimeDiagnosis{
			Severity: "critical",
			Title:    "主 Redis 连接异常",
			Impact:   "可信凭证缓存、会话冻结与实时 RPM 统计可能退化",
			Action:   "检查主 Redis 实例状态与内存上限",
			Route:    "/",
		})
	} else if resp.Dependencies.Redis.Status == "ok" && resp.Dependencies.Redis.MaxMemoryBytes > 0 &&
		float64(resp.Dependencies.Redis.UsedMemoryBytes)/float64(resp.Dependencies.Redis.MaxMemoryBytes) >= 0.85 {
		score -= 10
		diagnosis = append(diagnosis, RuntimeDiagnosis{
			Severity: "warning",
			Title:    "主 Redis 内存使用率偏高",
			Impact:   "内存接近上限，可能触发缓存淘汰或写入抖动",
			Action:   "适当调高 Redis 内存配额或检查异常会话增长",
			Route:    "/",
		})
	}

	switch resp.Dependencies.Classifier.Status {
	case "error":
		score -= 35
		impact := "待审请求无法获得分类评分，可能出现未审核放行"
		if resp.LastErrorKind != "" {
			impact = fmt.Sprintf("最近分类错误：%s，待审请求可能出现未审核放行", classifierErrorKindLabel(resp.LastErrorKind))
		}
		diagnosis = append(diagnosis, RuntimeDiagnosis{
			Severity: "critical",
			Title:    "分类器服务异常",
			Impact:   impact,
			Action:   "检查 Jev 接口地址、API Key、模型名称与超时配置",
			Route:    "/settings?section=classifier",
		})
	case "unconfigured":
		if hasPolicy && (p.Enabled || p.ReviewAPIEnabled) {
			score -= 20
			diagnosis = append(diagnosis, RuntimeDiagnosis{
				Severity: "warning",
				Title:    "分类器尚未完成配置",
				Impact:   "审核开关已开启但分类器缺少必要连接参数",
				Action:   "前往系统管理填写并测试 Jev 分类器连接",
				Route:    "/settings?section=classifier",
			})
		} else {
			score -= 5
			diagnosis = append(diagnosis, RuntimeDiagnosis{
				Severity: "info",
				Title:    "尚未配置 Jev 分类器",
				Impact:   "完成连接配置后即可启用内容安全审核",
				Action:   "前往系统管理配置 Jev 接口并执行连接测试",
				Route:    "/settings?section=classifier",
			})
		}
	case "degraded":
		score -= 15
		diagnosis = append(diagnosis, RuntimeDiagnosis{
			Severity: "warning",
			Title:    "分类器近期存在错误抖动",
			Impact:   "部分请求可能经历了超时或重试失败",
			Action:   "检查分类器负载与延迟分布",
			Route:    "/settings?section=classifier",
		})
	}

	if resp.Dependencies.ReviewCache.Status == "error" {
		score -= 10
		diagnosis = append(diagnosis, RuntimeDiagnosis{
			Severity: "warning",
			Title:    "审核缓存不可用",
			Impact:   "所有请求将回退至实时分类器调用，增加延迟与外部调用量",
			Action:   "检查独立审核缓存 Redis 连接与配置",
			Route:    "/settings?section=cache",
		})
	}

	if strings.TrimSpace(resp.Dependencies.Upstream.URL) == "" {
		score -= 15
		diagnosis = append(diagnosis, RuntimeDiagnosis{
			Severity: "warning",
			Title:    "尚未配置上游 AI 接口地址",
			Impact:   "代理流量无法转发至上游模型服务",
			Action:   "前往系统管理配置上游服务地址并探测连通性",
			Route:    "/settings?section=upstream",
		})
	} else if resp.Dependencies.Upstream.Status == "error" {
		score -= 20
		diagnosis = append(diagnosis, RuntimeDiagnosis{
			Severity: "critical",
			Title:    "上游探测失败",
			Impact:   fmt.Sprintf("上游 %s 最近一次探测失败：%s", resp.Dependencies.Upstream.URL, resp.Dependencies.Upstream.Error),
			Action:   "检查上游服务健康状态与防火墙连通性",
			Route:    "/settings?section=upstream",
		})
	}

	if resp.Guardrails.MaxInFlightBodyBytes > 0 &&
		float64(resp.Guardrails.InFlightBodyBytes)/float64(resp.Guardrails.MaxInFlightBodyBytes) >= 0.85 {
		score -= 10
		diagnosis = append(diagnosis, RuntimeDiagnosis{
			Severity: "warning",
			Title:    "在途请求体内存预算紧张",
			Impact:   "高并发大请求可能触发 503 过载保护",
			Action:   "检查大体积请求来源或调整内存护栏配额",
			Route:    "/",
		})
	}
	if resp.Guardrails.AsyncReviewConcurrency > 0 &&
		float64(resp.Guardrails.ReviewActive)/float64(resp.Guardrails.AsyncReviewConcurrency) >= 0.90 {
		score -= 10
		diagnosis = append(diagnosis, RuntimeDiagnosis{
			Severity: "warning",
			Title:    "异步审核并发接近上限",
			Impact:   "非阻塞场景可能因并发已满跳过审核",
			Action:   "检查分类器响应延迟或适当提升异步审核并发数",
			Route:    "/settings?section=classifier",
		})
	}

	if resp.ActiveSessionBlocks > 0 {
		diagnosis = append(diagnosis, RuntimeDiagnosis{
			Severity: "info",
			Title:    fmt.Sprintf("当前有 %d 个会话处于冻结状态", resp.ActiveSessionBlocks),
			Impact:   "命中会话冻结策略的调用方在冻结到期前将被拦截",
			Action:   "前往实时风控页查看明细或按需解冻",
			Route:    "/controls",
		})
	}
	if hasPolicy && !p.Enabled && len(p.Scenes) > 0 {
		diagnosis = append(diagnosis, RuntimeDiagnosis{
			Severity: "info",
			Title:    "网关审核总开关处于关闭状态",
			Impact:   "已配置策略场景暂不会对代理流量生效",
			Action:   "在系统管理「数据与开关」开启全局审核",
			Route:    "/settings?section=storage",
		})
	}

	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}
	severityRank := func(sev string) int {
		switch sev {
		case "critical":
			return 0
		case "warning":
			return 1
		default:
			return 2
		}
	}
	slices.SortStableFunc(diagnosis, func(a, b RuntimeDiagnosis) int {
		return severityRank(a.Severity) - severityRank(b.Severity)
	})
	return score, diagnosis
}

func (s *Server) handleUpstreamProbe(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.Store.Upstream(r.Context())
	if err != nil {
		http.Error(w, "上游配置暂不可用", http.StatusServiceUnavailable)
		return
	}
	target, err := cfg.target()
	if err != nil {
		http.Error(w, "请先配置有效的上游地址", http.StatusBadRequest)
		return
	}
	probeCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	// Send an unauthenticated HEAD probe — never transmit credentials or secrets.
	req, err := http.NewRequestWithContext(probeCtx, http.MethodHead, target.String(), http.NoBody)
	if err != nil {
		http.Error(w, "上游探测请求构造失败", http.StatusBadRequest)
		return
	}
	req.Header.Set("User-Agent", "sael-gateway-probe/1.0")

	started := time.Now()
	resp, probeErr := s.ops().probeHTTPClient.Do(req)
	latencyMS := time.Since(started).Milliseconds()
	probedAt := time.Now().UTC()

	result := UpstreamProbeResult{
		URL:       cfg.BaseURL,
		LatencyMS: latencyMS,
		ProbedAt:  probedAt,
	}
	if probeErr != nil {
		result.OK = false
		result.Error = probeErr.Error()
	} else {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxProbeDrainBytes))
		_ = resp.Body.Close()
		result.StatusCode = resp.StatusCode
		if resp.StatusCode >= 500 {
			result.OK = false
			result.Error = fmt.Sprintf("上游返回 HTTP %d", resp.StatusCode)
		} else {
			result.OK = true
		}
	}
	s.ops().setLastProbe(result)
	writeJSON(w, result)
}

func (s *Server) handleListSessionBlocks(w http.ResponseWriter, r *http.Request) {
	sb, ok := s.Store.(SessionBlockAdminStore)
	if !ok {
		writeJSON(w, map[string]any{"items": []SessionBlockRecord{}, "total": 0})
		return
	}
	items, err := sb.ListSessionBlocks(r.Context())
	if err != nil {
		http.Error(w, "会话冻结列表读取失败", http.StatusServiceUnavailable)
		return
	}
	now := time.Now().UTC()
	active := make([]SessionBlockRecord, 0, len(items))
	for _, item := range items {
		if !item.ExpiresAt.IsZero() && !item.ExpiresAt.After(now) {
			continue
		}
		if !item.ExpiresAt.IsZero() {
			rem := int64(math.Ceil(item.ExpiresAt.Sub(now).Seconds()))
			if rem < 0 {
				rem = 0
			}
			item.TTLRemainingSeconds = rem
		}
		active = append(active, item)
	}
	writeJSON(w, map[string]any{"items": active, "total": len(active)})
}

func (s *Server) handleUnfreezeSessionBlock(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/admin/session-blocks/"))
	if id == "" || strings.Contains(id, "/") {
		http.NotFound(w, r)
		return
	}
	sb, ok := s.Store.(SessionBlockAdminStore)
	if !ok {
		http.Error(w, "会话冻结管理暂不可用", http.StatusServiceUnavailable)
		return
	}
	deletedKeys, err := sb.UnfreezeSessionBlock(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "解冻会话失败", http.StatusServiceUnavailable)
		return
	}
	if deletedKeys == nil {
		deletedKeys = []string{}
	}
	if inv, ok := any(s).(wsSessionInvalidator); ok && len(deletedKeys) > 0 {
		inv.InvalidateFrozenSessions(deletedKeys...)
	}
	s.recordAdminAudit(r, "session_block.unfreeze", "session_block", id, fmt.Sprintf("解冻会话 %s", id), nil, map[string]any{"id": id, "deleted_keys": len(deletedKeys)})
	writeJSON(w, map[string]any{"unfrozen": true, "id": id, "deleted_keys": deletedKeys})
}

func (s *Server) handleUnfreezeSessionBlocksBatch(w http.ResponseWriter, r *http.Request) {
	sb, ok := s.Store.(SessionBlockAdminStore)
	if !ok {
		http.Error(w, "会话冻结管理暂不可用", http.StatusServiceUnavailable)
		return
	}
	var input struct {
		IDs []string `json:"ids"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&input); err != nil {
		writeDecodeError(w, r, err, "批量解冻参数格式错误")
		return
	}
	ids := dedupeNonEmptyStrings(input.IDs)
	if len(ids) == 0 || len(ids) > 500 {
		http.Error(w, "请提供 1–500 个会话 ID", http.StatusBadRequest)
		return
	}
	var unfrozen int
	var allDeleted []string
	if batch, ok := s.Store.(SessionBlockBatchUnfreezer); ok {
		var err error
		unfrozen, allDeleted, err = batch.UnfreezeSessionBlocksBatch(r.Context(), ids)
		if err != nil {
			http.Error(w, "批量解冻会话失败", http.StatusServiceUnavailable)
			return
		}
	} else {
		for _, id := range ids {
			keys, err := sb.UnfreezeSessionBlock(r.Context(), id)
			if errors.Is(err, ErrNotFound) {
				continue
			}
			if err != nil {
				http.Error(w, "批量解冻会话失败", http.StatusServiceUnavailable)
				return
			}
			unfrozen++
			allDeleted = append(allDeleted, keys...)
		}
	}
	if inv, ok := any(s).(wsSessionInvalidator); ok && len(allDeleted) > 0 {
		inv.InvalidateFrozenSessions(allDeleted...)
	}
	s.recordAdminAudit(r, "session_block.unfreeze_batch", "session_block", "", fmt.Sprintf("批量解冻 %d 个会话", unfrozen), nil, map[string]any{"requested": len(ids), "unfrozen": unfrozen})
	writeJSON(w, map[string]int{"unfrozen": unfrozen})
}

func (s *Server) handlePolicyChanges(w http.ResponseWriter, r *http.Request) {
	if rb, ok := s.Store.(PolicyRollbackStore); ok {
		items, err := rb.ListPolicyChanges(r.Context())
		if err != nil {
			http.Error(w, "changes unavailable", http.StatusServiceUnavailable)
			return
		}
		if items == nil {
			items = []PolicyChangeRecord{}
		}
		writeJSON(w, items)
		return
	}
	items, err := s.Store.Changes(r.Context())
	if err != nil {
		http.Error(w, "changes unavailable", http.StatusServiceUnavailable)
		return
	}
	records := make([]PolicyChangeRecord, len(items))
	for i, item := range items {
		id := policyChangeStructID(item)
		if id == 0 {
			id = int64(len(items) - i)
		}
		records[i] = PolicyChangeRecord{
			ID:     id,
			Time:   item.Time,
			Actor:  item.Actor,
			Before: item.Before,
			After:  item.After,
		}
	}
	writeJSON(w, records)
}

func (s *Server) handlePolicyRollback(w http.ResponseWriter, r *http.Request) {
	rawID := strings.TrimPrefix(r.URL.Path, "/admin/policy-changes/")
	rawID = strings.TrimSuffix(rawID, "/rollback")
	if rawID == "" || strings.Contains(rawID, "/") {
		http.NotFound(w, r)
		return
	}
	changeID, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || changeID <= 0 {
		http.Error(w, "变更记录 ID 无效", http.StatusBadRequest)
		return
	}
	beforePolicy, _ := s.Store.Policy(r.Context())

	var restored policy.Policy
	if rb, ok := s.Store.(PolicyRollbackStore); ok {
		restored, err = rb.RollbackPolicyChange(r.Context(), changeID, "admin")
		if errors.Is(err, ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		if errors.Is(err, ErrInvalidPolicy) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err != nil {
			http.Error(w, "策略回滚失败", http.StatusServiceUnavailable)
			return
		}
	} else {
		changes, listErr := s.Store.Changes(r.Context())
		if listErr != nil {
			http.Error(w, "策略历史记录暂不可用", http.StatusServiceUnavailable)
			return
		}
		var target *policy.Policy
		for i, ch := range changes {
			id := policyChangeStructID(ch)
			if id == 0 {
				id = int64(len(changes) - i)
			}
			if id == changeID {
				snap := ch.Before
				target = &snap
				break
			}
		}
		if target == nil {
			http.NotFound(w, r)
			return
		}
		if target.Enabled || target.ReviewAPIEnabled {
			settings, jevErr := s.Store.Jev(r.Context())
			if jevErr != nil {
				http.Error(w, "Jev 配置暂不可用", http.StatusServiceUnavailable)
				return
			}
			if valErr := settings.validate(); valErr != nil {
				http.Error(w, "请先在设置中保存完整的 Jev 连接", http.StatusBadRequest)
				return
			}
		}
		restored, err = s.Store.UpdatePolicy(r.Context(), PolicyUpdate{Replace: target}, "admin:rollback")
		if errors.Is(err, ErrInvalidPolicy) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err != nil {
			http.Error(w, "策略回滚失败", http.StatusServiceUnavailable)
			return
		}
	}

	updatedAt := s.currentPolicyUpdatedAt(r.Context(), restored)
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	s.ops().setPolicyUpdatedAt(updatedAt)
	s.recordAdminAudit(r, "policy.rollback", "policy_change", rawID, fmt.Sprintf("回滚策略至变更 #%d 之前快照", changeID), beforePolicy, restored)

	payload, err := policyPayloadWithMeta(restored, updatedAt, nil)
	if err != nil {
		writeJSON(w, restored)
		return
	}
	writeJSON(w, payload)
}

func (s *Server) handleObservedModels(w http.ResponseWriter, r *http.Request) {
	seen := make(map[string]struct{})
	addModel := func(m string) {
		m = strings.TrimSpace(m)
		if m != "" {
			seen[m] = struct{}{}
		}
	}
	if obs, ok := s.Store.(ObservedModelsStore); ok {
		models, err := obs.ObservedModels(r.Context())
		if err != nil {
			http.Error(w, "模型列表暂不可用", http.StatusServiceUnavailable)
			return
		}
		for _, m := range models {
			addModel(m)
		}
	} else {
		now := time.Now().UTC()
		if result, err := s.Store.Analytics(r.Context(), AnalyticsFilter{
			Since:       now.Add(-30 * 24 * time.Hour),
			Until:       now,
			Granularity: "1d",
			Timezone:    "UTC",
		}); err == nil {
			for _, m := range result.Models {
				addModel(m)
			}
		}
	}
	if p, err := s.Store.Policy(r.Context()); err == nil {
		for _, scene := range p.Scenes {
			for _, m := range scene.Models {
				addModel(m)
			}
		}
	}
	models := make([]string, 0, len(seen))
	for m := range seen {
		models = append(models, m)
	}
	slices.Sort(models)
	writeJSON(w, map[string][]string{"models": models})
}

func (s *Server) handleAuditLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	offset, _ := strconv.Atoi(q.Get("offset"))
	if offset < 0 {
		offset = 0
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit < 1 || limit > 100 {
		limit = 50
	}
	filter := AdminAuditLogFilter{
		Action: strings.TrimSpace(q.Get("action")),
		Search: strings.TrimSpace(q.Get("search")),
		Limit:  limit,
		Offset: offset,
	}
	if as, ok := s.Store.(AuditLogStore); ok {
		page, err := as.ListAdminAuditLogs(r.Context(), filter)
		if err != nil {
			http.Error(w, "操作审计日志读取失败", http.StatusServiceUnavailable)
			return
		}
		if page.Items == nil {
			page.Items = []AdminAuditLog{}
		}
		writeJSON(w, page)
		return
	}
	writeJSON(w, s.ops().listFallbackAudits(filter))
}

func (s *Server) currentAdminSessionID(r *http.Request) string {
	cookie, err := r.Cookie("sael_session")
	if err != nil || cookie == nil || cookie.Value == "" {
		return ""
	}
	return s.adminSessionID(cookie.Value)
}

func (s *Server) handleListAdminSessions(w http.ResponseWriter, r *http.Request) {
	currentID := s.currentAdminSessionID(r)
	now := time.Now().UTC()

	var items []AdminSessionMeta
	if ms, ok := s.Security.(AdminSessionMetaStore); ok {
		loaded, err := ms.ListAdminSessions(r.Context())
		if err != nil {
			http.Error(w, "会话列表读取失败", http.StatusServiceUnavailable)
			return
		}
		items = loaded
	} else {
		tracked := s.ops().listSessions()
		items = make([]AdminSessionMeta, 0, len(tracked))
		for _, meta := range tracked {
			if !meta.ExpiresAt.IsZero() && !meta.ExpiresAt.After(now) {
				s.ops().deleteSession(meta.ID)
				continue
			}
			if s.Security != nil {
				active, err := s.Security.AdminSessionActive(r.Context(), meta.ID)
				if err == nil && !active {
					s.ops().deleteSession(meta.ID)
					continue
				}
			}
			items = append(items, meta)
		}
	}

	foundCurrent := false
	for i := range items {
		items[i].Current = currentID != "" && items[i].ID == currentID
		if items[i].Current {
			foundCurrent = true
		}
	}
	if currentID != "" && !foundCurrent {
		items = append(items, AdminSessionMeta{
			ID:        currentID,
			ClientIP:  s.clientIP(r),
			UserAgent: privacy.RedactText(r.UserAgent()),
			CreatedAt: now,
			ExpiresAt: now.Add(adminSessionTTL),
			Current:   true,
		})
	}
	slices.SortFunc(items, func(a, b AdminSessionMeta) int {
		if b.CreatedAt.After(a.CreatedAt) {
			return 1
		}
		if a.CreatedAt.After(b.CreatedAt) {
			return -1
		}
		return strings.Compare(a.ID, b.ID)
	})
	writeJSON(w, map[string]any{"items": items})
}

func (s *Server) handleDeleteAdminSession(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/admin/sessions/"))
	if id == "" || strings.Contains(id, "/") {
		http.NotFound(w, r)
		return
	}
	if s.Security == nil {
		http.Error(w, "登录状态暂不可用", http.StatusServiceUnavailable)
		return
	}
	active, err := s.Security.AdminSessionActive(r.Context(), id)
	if err != nil {
		http.Error(w, "会话状态查询失败", http.StatusServiceUnavailable)
		return
	}
	_, tracked := s.ops().getSession(id)
	if !active && !tracked {
		http.NotFound(w, r)
		return
	}
	if err := s.Security.DeleteAdminSession(r.Context(), id); err != nil {
		http.Error(w, "吊销会话失败", http.StatusServiceUnavailable)
		return
	}
	s.ops().deleteSession(id)
	s.recordAdminAudit(r, "admin_session.revoke", "admin_session", shortSessionRef(id), "吊销管理员会话", nil, map[string]any{"session": shortSessionRef(id)})
	writeJSON(w, map[string]bool{"revoked": true})
}

func dedupeNonEmptyStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, raw := range values {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if _, exists := seen[v]; exists {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}
