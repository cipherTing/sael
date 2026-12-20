import type {
  Action,
  Condition,
  Match,
  Policy,
  PolicyPatch,
  PolicyResponse,
  Question,
  ReviewMode,
  Scene,
} from "@/lib/policy";

export type {
  Action,
  Condition,
  Match,
  Policy,
  PolicyPatch,
  PolicyResponse,
  Question,
  ReviewMode,
  Scene,
};

/* ── Auth & Access ──────────────────────────────────────────────────────── */

export type SessionState = {
  authenticated: boolean;
};

export type ProtocolEndpointInfo = {
  id: string;
  name: string;
  path: string;
};

export type AccessInfo = {
  ingress_listen?: string;
  ingress_url: string;
  endpoints: ProtocolEndpointInfo[];
};

export type UpstreamConfig = {
  base_url: string;
  updated_at?: string;
};

export type UpstreamProbeResult = {
  ok: boolean;
  url: string;
  status_code?: number;
  latency_ms: number;
  probed_at: string;
  error?: string;
};

export type GatewayVersionInfo = {
  current_version: string;
  revision?: string;
  latest_version?: string;
  release_url?: string;
  update_available?: boolean;
  check_error?: string;
};

/* ── Runtime & Health Cockpit (GET /admin/runtime) ──────────────────────── */

export type DiagnosisSeverity = "critical" | "warning" | "info";

export type RuntimeDiagnosis = {
  severity: DiagnosisSeverity;
  title: string;
  impact: string;
  action: string;
  route?: string;
};

export type PostgresDependency = {
  status: "ok" | "degraded" | "error";
  latency_ms?: number;
  spooling?: boolean;
  spool_bytes?: number;
  spool_lines?: number;
  error?: string;
};

export type RedisDependency = {
  status: "ok" | "disabled" | "error";
  latency_ms?: number;
  used_memory_bytes?: number;
  maxmemory_bytes?: number;
  error?: string;
};

export type ReviewCacheDependency = {
  status: "ok" | "disabled" | "error";
  latency_ms?: number;
  keys?: number;
  hit_rate?: number;
  error?: string;
};

export type ClassifierDependency = {
  status: "ok" | "degraded" | "error" | "unconfigured" | "unknown";
  latency_ms?: number;
  last_checked_at?: string;
  last_error_kind?: string;
  last_error_at?: string;
};

export type UpstreamDependency = {
  url?: string;
  status: "ok" | "error" | "unknown";
  latency_ms?: number;
  last_probed_at?: string;
  error?: string;
};

export type RuntimeDependencies = {
  postgres: PostgresDependency;
  redis: RedisDependency;
  review_cache: ReviewCacheDependency;
  classifier: ClassifierDependency;
  upstream: UpstreamDependency;
};

export type RuntimeGuardrails = {
  max_body_bytes: number;
  max_in_flight_body_bytes: number;
  in_flight_body_bytes: number;
  body_read_timeout_ms: number;
  ws_read_limit: number;
  async_review_concurrency: number;
  review_active: number;
  review_api_max_concurrent: number;
  review_api_active: number;
  ws_active_conns: number;
  go_mem_limit_bytes: number;
  heap_alloc_bytes: number;
};

export type RuntimeStatus = {
  classifier: string;
  last_checked_at?: string;
  last_error_kind?: string;
  last_error_at?: string;
  classifier_mode?: "in_process" | "cli";
  health_score?: number;
  diagnosis?: RuntimeDiagnosis[];
  dependencies?: RuntimeDependencies;
  guardrails?: RuntimeGuardrails;
  active_session_blocks?: number;
  policy_updated_at?: string;
};

/* ── Jev Classifier & Simulation ────────────────────────────────────────── */

export type JevConfig = {
  base_url: string;
  model: string;
  api_key_set: boolean;
  timeout_ms?: number;
  max_input_chars?: number;
  updated_at: string;
};

export type JevInput = {
  base_url: string;
  model: string;
  api_key: string;
  timeout_ms: number;
  max_input_chars: number;
};

export type Hit = {
  question: string;
  value?: number;
  threshold: number;
  record_only?: boolean;
};

export type Answer = {
  question: string;
  type: string;
  value: number;
};

export type PolicyTraceCondition = {
  question: string;
  value?: number;
  threshold: number;
  matched: boolean;
  record_only?: boolean;
};

export type PolicyTraceItem = {
  id: string;
  name: string;
  status: string;
  conditions: PolicyTraceCondition[];
};

export type PolicyTestInput = {
  text?: string;
  raw_json?: string;
  endpoint?: string;
  model?: string;
  mode?: "gateway" | "review_api";
  session_turns?: string[];
  scores?: Answer[];
  policy?: Policy;
  connection?: JevInput;
};

export type TurnResultItem = {
  turn?: number;
  index?: number;
  text?: string;
  folded?: boolean;
  original_chars?: number;
  omitted_chars?: number;
  action?: Action;
  scene_name?: string;
  scene_id?: string;
  blocked?: boolean;
  frozen?: boolean;
  session_blocked?: boolean;
  session_would_block?: boolean;
  decision?: {
    action: Action;
    hits?: Hit[];
    scene_id?: string;
    scene_name?: string;
    scene_priority?: number;
  } | null;
  trace?: PolicyTraceItem[];
  scores?: Answer[];
  classifier_ms?: number;
};

export type PolicyTestResult = {
  scores: Answer[];
  decision: {
    action: Action;
    hits?: Hit[];
    scene_id?: string;
    scene_name?: string;
    scene_priority?: number;
  } | null;
  policy_ready: boolean;
  classifier_ms: number;
  skipped?: boolean;
  input_chars?: number;
  input_limit_chars?: number;
  extracted_text?: string;
  has_non_text_input?: boolean;
  folded?: boolean;
  original_chars?: number;
  omitted_chars?: number;
  session_would_block?: boolean;
  trace?: PolicyTraceItem[];
  turn_results?: TurnResultItem[];
};

export type PolicyChange = {
  id?: number | string;
  time: string;
  actor: string;
  before: Policy | unknown;
  after: Policy | unknown;
};

/* ── Audit Events & Export ──────────────────────────────────────────────── */

export type RequestParameters = {
  reasoning_effort?: string;
  service_tier?: string;
  max_tokens?: number;
  max_output_tokens?: number;
  max_completion_tokens?: number;
  temperature?: number;
  top_p?: number;
  seed?: number;
  tool_count?: number;
  tool_choice?: string;
  response_format?: string;
  thinking_type?: string;
  thinking_budget?: number;
  previous_response_id?: string;
  conversation_id?: string;
  image_size?: string;
  image_quality?: string;
  image_count?: number;
  image_output_format?: string;
};

export type EventKind = "hit" | "failure" | "warning" | "exempt" | "sampled";

export type Event = {
  id: string;
  time: string;
  kind: EventKind;
  request_id: string;
  protocol: string;
  endpoint: string;
  model: string;
  stream: boolean;
  has_non_text_input: boolean;
  text_preview: string;
  text_available?: boolean;
  text_chars?: number;
  text_folded?: boolean;
  omitted_chars?: number;
  transport?: "http" | "ws";
  content_type?: string;
  request_bytes?: number;
  credential_id?: string;
  masked_key?: string;
  execution_mode?: ReviewMode;
  review_source?: "jev" | "cache";
  request_source?: "gateway" | "review_api";
  review_api_key_id?: string;
  endpoint_group?: string;
  image_operation?: "generation" | "edit";
  client_ip?: string;
  session_id?: string;
  session_source?: "explicit" | "history";
  session_ref?: string;
  client_request_id?: string;
  user_agent?: string;
  parameters?: RequestParameters;
  text?: string;
  trace?: PolicyTraceItem[];
  scores?: Answer[];
  classifier_ms?: number;
  error_kind?: string;
  input_chars?: number;
  jev_input_limit?: number;
  decision: {
    action: Action;
    review_mode?: ReviewMode;
    reason?: string;
    hits: Hit[];
    scene_id?: string;
    scene_name?: string;
    scene_priority?: number;
    also_matched?: string[];
  };
};

export type EventCursor = {
  before_time: string;
  before_id: string;
};

export type EventsPagedResponse = {
  items: Event[];
  has_more: boolean;
  next_cursor?: EventCursor;
};

export type EventsFilterParams = {
  start?: string;
  end?: string;
  minutes?: number;
  range?: string;
  kind?: EventKind | "";
  action?: Action | "";
  endpoint?: string;
  model?: string;
  scene?: string;
  error_kind?: string;
  search?: string;
  credential_id?: string;
  review_api_key_id?: string;
  client_ip?: string;
  session_id?: string;
  request_source?: "gateway" | "review_api" | "";
  include_unreviewed?: boolean;
  transport?: "http" | "ws" | "";
  folded?: boolean | "";
  before_time?: string;
  before_id?: string;
  offset?: number;
  limit?: number;
};

/* ── Analytics & Risk Sources ───────────────────────────────────────────── */

export type TrafficPoint = {
  classifier_calls?: number;
  classifier_sum_ms?: number;
  time: string;
  endpoint: string;
  model: string;
  outcome: string;
  count: number;
};

export type DistributionPoint = {
  time: string;
  endpoint: string;
  model?: string;
  metric: string;
  upper: number;
  count: number;
};

export type ScenePoint = {
  time: string;
  endpoint: string;
  scene_id: string;
  name: string;
  action: string;
  winner_id: string;
  winner_name: string;
  count: number;
};

export type ErrorPoint = {
  time: string;
  endpoint: string;
  kind: string;
  count: number;
};

export type LatencyPercentiles = {
  p50: number | null;
  p95: number | null;
  p99: number | null;
  avg: number | null;
  max: number | null;
};

export type LatencyHistogramBucket = {
  bucket: string;
  count: number;
};

export type RealtimeRPM = {
  rpm_1m: number;
  rpm_5m: number;
  rpm_15m: number;
  peak_rpm: number;
};

export type Analytics = {
  current_rpm?: number;
  since: string;
  until: string;
  step_seconds: number;
  traffic: TrafficPoint[];
  previous: TrafficPoint[];
  distributions: DistributionPoint[];
  scenes: ScenePoint[];
  errors: ErrorPoint[];
  models: string[];
  folded_total?: number;
  previous_total?: number;
  latency_percentiles?: LatencyPercentiles;
  latency_histogram?: LatencyHistogramBucket[];
  realtime?: RealtimeRPM;
};

export type RiskSources = {
  keys: { credential_id: string; masked_key: string; count: number }[];
  ips: { client_ip: string; count: number }[];
};

export type ObservedModelsResponse = {
  models: string[];
};

/* ── Controls: Session Blocks, Trusted Keys & Review Cache ──────────────── */

export type SessionBlock = {
  id: string;
  scope: string;
  key_preview: string;
  session_id?: string;
  credential_id?: string;
  scene_id?: string;
  scene_name?: string;
  reason?: string;
  blocked_at: string;
  expires_at: string;
  ttl_remaining_seconds: number;
  key_count?: number;
};

export type SessionBlocksResponse = {
  items: SessionBlock[];
  total: number;
};

export type UnfreezeSessionResult = {
  unfrozen: boolean;
  id: string;
  deleted_keys?: string[];
};

export type UnfreezeBatchResult = {
  unfrozen: number;
};

export type TrustedKey = {
  id: string;
  masked_key: string;
  upstream: string;
  first_seen_at: string;
  last_seen_at: string;
  sample_rate: number;
  note: string;
};

export type TrustedKeysPage = {
  items: TrustedKey[];
  total: number;
};

export type TrustedKeysQuery = {
  credential_id?: string;
  key_prefix?: string;
  note?: string;
  sample_filter?: "all" | "exempt" | "partial" | "full";
  sort?: "last_seen" | "sample_rate";
  offset?: number;
  limit?: number;
};

export type ReviewCacheStatus = {
  ttl_days: number;
  max_bytes: number;
  available: boolean;
  used_bytes: number;
  effective_max_bytes: number;
  entries: number;
  lookups: number;
  hits: number;
};

export type ReviewCacheInput = {
  ttl_days: number;
  max_bytes: number;
};

export type ReviewCachePurgeResult = {
  purged: number;
};

/* ── Review API (/v1/moderations) ───────────────────────────────────────── */

export type ReviewAPIKey = {
  id: string;
  name: string;
  note?: string;
  masked: string;
  created_at: string;
  last_used_at?: string;
  revoked_at?: string;
  disabled?: boolean;
  request_count?: number;
  secret?: string;
};

export type ReviewAPIKeyUpdateInput = {
  name?: string;
  note?: string;
  disabled?: boolean;
};

export type ReviewAPINamedCount = {
  id?: string;
  key_id?: string;
  name: string;
  masked?: string;
  count: number;
};

export type ReviewAPITrendPoint = {
  time: string;
  requests: number;
  hits: number;
  blocked: number;
  errors: number;
  duration_ms: number;
  p50_ms: number;
  p95_ms: number;
};

export type ReviewAPIOverview = {
  enabled?: boolean;
  since: string;
  until: string;
  requests: number;
  rpm: number;
  allowed: number;
  hits: number;
  blocked: number;
  errors: number;
  cache_hits: number;
  p50_ms: number;
  p95_ms: number;
  outcomes: ReviewAPINamedCount[];
  scenes: ReviewAPINamedCount[];
  keys: ReviewAPINamedCount[];
  trend: ReviewAPITrendPoint[];
};

/* ── Governance: Admin Audit Logs, Admin Sessions & Webhook Alerts ──────── */

export type AdminAuditLog = {
  id: number | string;
  time: string;
  actor: string;
  action: string;
  target_type: string;
  target_id: string;
  summary: string;
  client_ip: string;
  status: string;
  before_json?: unknown;
  after_json?: unknown;
};

export type AdminAuditLogsResponse = {
  items: AdminAuditLog[];
  has_more: boolean;
  total: number;
};

export type AdminAuditLogsQuery = {
  action?: string;
  search?: string;
  limit?: number;
  offset?: number;
};

export type AdminSession = {
  id: string;
  client_ip: string;
  user_agent: string;
  created_at: string;
  expires_at: string;
  current: boolean;
};

export type AdminSessionsResponse = {
  items: AdminSession[];
};

export type AlertConfig = {
  enabled: boolean;
  webhook_url: string;
  secret?: string;
  has_secret?: boolean;
  on_classifier_error: boolean;
  on_spool_fallback: boolean;
  on_block_spike: boolean;
  block_spike_threshold: number;
  cooldown_seconds: number;
};

export type AlertTestResult = {
  ok: boolean;
  status_code?: number;
  latency_ms: number;
  error?: string;
};

export type AlertEvent = {
  id: number | string;
  time: string;
  kind: string;
  severity: "critical" | "warning" | "info" | string;
  title: string;
  message: string;
  delivered: boolean;
  error?: string;
};

export type AlertEventsResponse = {
  items: AlertEvent[];
};
