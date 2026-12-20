import { fetchStream, request } from "./client";
import type {
  AccessInfo,
  AdminAuditLogsQuery,
  AdminAuditLogsResponse,
  AdminSessionsResponse,
  AlertConfig,
  AlertEventsResponse,
  AlertTestResult,
  Analytics,
  Event,
  EventsFilterParams,
  EventsPagedResponse,
  GatewayVersionInfo,
  JevConfig,
  JevInput,
  ObservedModelsResponse,
  Policy,
  PolicyChange,
  PolicyPatch,
  PolicyResponse,
  PolicyTestInput,
  PolicyTestResult,
  ReviewAPIKey,
  ReviewAPIKeyUpdateInput,
  ReviewAPIOverview,
  ReviewCacheInput,
  ReviewCachePurgeResult,
  ReviewCacheStatus,
  RiskSources,
  RuntimeStatus,
  SessionBlocksResponse,
  SessionState,
  TrustedKeysPage,
  TrustedKeysQuery,
  UnfreezeBatchResult,
  UnfreezeSessionResult,
  UpstreamConfig,
  UpstreamProbeResult,
} from "./types";

type Opts = { signal?: AbortSignal };

function toQueryString(
  params: Record<string, string | number | boolean | undefined | null>,
): string {
  const qs = new URLSearchParams();
  for (const [key, value] of Object.entries(params)) {
    if (value === undefined || value === null || value === "") continue;
    qs.set(key, String(value));
  }
  const str = qs.toString();
  return str ? `?${str}` : "";
}

/** Shared TanStack Query key factory for consistent cache invalidation across pages. */
export const queryKeys = {
  session: ["session"] as const,
  policy: ["policy"] as const,
  policyChanges: ["policy-changes"] as const,
  runtime: ["runtime"] as const,
  access: ["access"] as const,
  upstream: ["upstream"] as const,
  jev: ["jev"] as const,
  version: ["gateway-version"] as const,
  models: ["observed-models"] as const,
  analytics: (qs: string) => ["analytics", qs] as const,
  riskSources: (qs: string) => ["risk-sources", qs] as const,
  events: (qs: string) => ["events", qs] as const,
  event: (id: string) => ["event", id] as const,
  eventText: (id: string) => ["event-text", id] as const,
  sessionBlocks: ["session-blocks"] as const,
  trustedKeys: (filter: TrustedKeysQuery) => ["trusted-keys", filter] as const,
  reviewCache: ["review-cache"] as const,
  reviewAPIKeys: ["review-api-keys"] as const,
  reviewAPIOverview: (qs: string) => ["review-api-overview", qs] as const,
  auditLogs: (filter: AdminAuditLogsQuery) => ["audit-logs", filter] as const,
  adminSessions: ["admin-sessions"] as const,
  alertConfig: ["alert-config"] as const,
  alertEvents: ["alert-events"] as const,
};

/* ── Auth ───────────────────────────────────────────────────────────────── */

export function getSession(opts?: Opts) {
  return request<SessionState>("/admin/session", { signal: opts?.signal });
}

export function login(password: string, opts?: Opts) {
  return request<{ authenticated?: boolean }>("/admin/login", {
    method: "POST",
    body: JSON.stringify({ password }),
    signal: opts?.signal,
  });
}

export function logout(opts?: Opts) {
  return request<void>("/admin/logout", {
    method: "POST",
    signal: opts?.signal,
  });
}

/* ── Runtime & Upstream Probe (#1, #2) ─────────────────────────────────── */

export function getRuntime(opts?: Opts) {
  return request<RuntimeStatus>("/admin/runtime", { signal: opts?.signal });
}

export function probeUpstream(opts?: Opts) {
  return request<UpstreamProbeResult>("/admin/upstream/probe", {
    method: "POST",
    signal: opts?.signal,
  });
}

export function getAccess(opts?: Opts) {
  return request<AccessInfo>("/admin/access", { signal: opts?.signal });
}

export function getUpstream(opts?: Opts) {
  return request<UpstreamConfig>("/admin/upstream", { signal: opts?.signal });
}

export function updateUpstream(base_url: string, opts?: Opts) {
  return request<UpstreamConfig>("/admin/upstream", {
    method: "PUT",
    body: JSON.stringify({ base_url }),
    signal: opts?.signal,
  });
}

export function getGatewayVersion(opts?: Opts) {
  return request<GatewayVersionInfo>("/admin/version", {
    signal: opts?.signal,
  });
}

export function checkGatewayVersion(opts?: Opts) {
  return request<GatewayVersionInfo>("/admin/version", {
    method: "POST",
    signal: opts?.signal,
  });
}

/* ── Session Blocks (#3) ───────────────────────────────────────────────── */

export function listSessionBlocks(opts?: Opts) {
  return request<SessionBlocksResponse>("/admin/session-blocks", {
    signal: opts?.signal,
  });
}

export function unfreezeSessionBlock(id: string, opts?: Opts) {
  return request<UnfreezeSessionResult>(
    `/admin/session-blocks/${encodeURIComponent(id)}`,
    { method: "DELETE", signal: opts?.signal },
  );
}

export function unfreezeSessionBlocksBatch(ids: string[], opts?: Opts) {
  return request<UnfreezeBatchResult>("/admin/session-blocks/unfreeze-batch", {
    method: "POST",
    body: JSON.stringify({ ids }),
    signal: opts?.signal,
  });
}

/* ── Policy, Policy Changes & Simulation (#4, #15) ─────────────────────── */

export function getPolicy(opts?: Opts) {
  return request<PolicyResponse>("/admin/policy", { signal: opts?.signal });
}

export function patchPolicy(patch: PolicyPatch, opts?: Opts) {
  return request<Policy>("/admin/policy", {
    method: "PATCH",
    body: JSON.stringify(patch),
    signal: opts?.signal,
  });
}

export function listPolicyChanges(opts?: Opts) {
  return request<PolicyChange[]>("/admin/policy-changes", {
    signal: opts?.signal,
  });
}

export function rollbackPolicyChange(id: number | string, opts?: Opts) {
  return request<Policy>(
    `/admin/policy-changes/${encodeURIComponent(String(id))}/rollback`,
    { method: "POST", signal: opts?.signal },
  );
}

export function testPolicy(input: PolicyTestInput, opts?: Opts) {
  return request<PolicyTestResult>("/admin/policy/test", {
    method: "POST",
    body: JSON.stringify(input),
    signal: opts?.signal,
  });
}

/* ── Jev Classifier ─────────────────────────────────────────────────────── */

export function getJevConfig(opts?: Opts) {
  return request<JevConfig>("/admin/jev", { signal: opts?.signal });
}

export function updateJevConfig(input: JevInput, opts?: Opts) {
  return request<JevConfig>("/admin/jev", {
    method: "PUT",
    body: JSON.stringify(input),
    signal: opts?.signal,
  });
}

export function testJevConnection(
  text: string,
  connection?: JevInput,
  opts?: Opts,
) {
  return request<PolicyTestResult>("/admin/jev/test", {
    method: "POST",
    body: JSON.stringify({
      text,
      connection,
      policy: {
        enabled: false,
        scenes: [],
        preview_chars: null,
        retention_days: null,
      } satisfies Policy,
    }),
    signal: opts?.signal,
  });
}

/* ── Trusted Keys & Sampling (#5) ──────────────────────────────────────── */

export function listTrustedKeys(query: TrustedKeysQuery = {}, opts?: Opts) {
  const qs = toQueryString({
    credential_id: query.credential_id,
    key_prefix: query.key_prefix,
    note: query.note,
    sample_filter: query.sample_filter,
    sort: query.sort,
    offset: query.offset ?? 0,
    limit: query.limit ?? 50,
  });
  return request<TrustedKeysPage>(`/admin/trusted-keys${qs}`, {
    signal: opts?.signal,
  });
}

export function updateTrustedKeyNote(id: string, note: string, opts?: Opts) {
  return request<{ note: string }>(
    `/admin/trusted-keys/${encodeURIComponent(id)}`,
    {
      method: "PATCH",
      body: JSON.stringify({ note }),
      signal: opts?.signal,
    },
  );
}

export function deleteTrustedKey(id: string, opts?: Opts) {
  return request<{ deleted: boolean; id: string }>(
    `/admin/trusted-keys/${encodeURIComponent(id)}`,
    { method: "DELETE", signal: opts?.signal },
  );
}

export function updateKeySampleRate(
  id: string,
  sample_rate: number,
  opts?: Opts,
) {
  return request<{ sample_rate: number }>(
    `/admin/key-sampling/${encodeURIComponent(id)}`,
    {
      method: "PATCH",
      body: JSON.stringify({ sample_rate }),
      signal: opts?.signal,
    },
  );
}

export function updateTrustedKeysSamplingBatch(
  ids: string[],
  sample_rate: number,
  opts?: Opts,
) {
  return request<{ updated: number }>("/admin/trusted-keys/sampling-batch", {
    method: "POST",
    body: JSON.stringify({ ids, sample_rate }),
    signal: opts?.signal,
  });
}

/* ── Review Cache (#6) ─────────────────────────────────────────────────── */

export function getReviewCacheStatus(opts?: Opts) {
  return request<ReviewCacheStatus>("/admin/review-cache", {
    signal: opts?.signal,
  });
}

export function updateReviewCacheConfig(input: ReviewCacheInput, opts?: Opts) {
  return request<ReviewCacheStatus>("/admin/review-cache", {
    method: "PUT",
    body: JSON.stringify(input),
    signal: opts?.signal,
  });
}

export function purgeReviewCache(opts?: Opts) {
  return request<ReviewCachePurgeResult>("/admin/review-cache/purge", {
    method: "POST",
    signal: opts?.signal,
  });
}

/* ── Review API (#7) ───────────────────────────────────────────────────── */

export function listReviewAPIKeys(opts?: Opts) {
  return request<ReviewAPIKey[]>("/admin/review-api/keys", {
    signal: opts?.signal,
  });
}

export function createReviewAPIKey(
  input: { name: string; note?: string },
  opts?: Opts,
) {
  return request<ReviewAPIKey>("/admin/review-api/keys", {
    method: "POST",
    body: JSON.stringify(input),
    signal: opts?.signal,
  });
}

export function updateReviewAPIKey(
  id: string,
  input: ReviewAPIKeyUpdateInput,
  opts?: Opts,
) {
  return request<ReviewAPIKey>(
    `/admin/review-api/keys/${encodeURIComponent(id)}`,
    {
      method: "PATCH",
      body: JSON.stringify(input),
      signal: opts?.signal,
    },
  );
}

export function revokeReviewAPIKey(id: string, opts?: Opts) {
  return request<{ revoked: boolean }>(
    `/admin/review-api/keys/${encodeURIComponent(id)}`,
    { method: "DELETE", signal: opts?.signal },
  );
}

export function getReviewAPIOverview(params: URLSearchParams, opts?: Opts) {
  return request<ReviewAPIOverview>(
    `/admin/review-api/overview?${params.toString()}`,
    { signal: opts?.signal },
  );
}

/* ── Audit Events, Export & Models (#8, #9) ────────────────────────────── */

function buildEventsQuery(
  params: EventsFilterParams | URLSearchParams,
  extra?: Record<string, string>,
): URLSearchParams {
  const qs =
    params instanceof URLSearchParams
      ? new URLSearchParams(params)
      : new URLSearchParams();
  if (!(params instanceof URLSearchParams)) {
    for (const [k, v] of Object.entries(params)) {
      if (v === undefined || v === null || v === "") continue;
      qs.set(k, String(v));
    }
  }
  if (extra) {
    for (const [k, v] of Object.entries(extra)) {
      qs.set(k, v);
    }
  }
  return qs;
}

export function listEvents(
  params: EventsFilterParams | URLSearchParams,
  opts?: Opts,
) {
  const qs = buildEventsQuery(params);
  return request<Event[]>(`/admin/events?${qs.toString()}`, {
    signal: opts?.signal,
  });
}

export function listEventsPaged(
  params: EventsFilterParams | URLSearchParams,
  opts?: Opts,
) {
  const qs = buildEventsQuery(params, { paged: "1" });
  return request<EventsPagedResponse>(`/admin/events?${qs.toString()}`, {
    signal: opts?.signal,
  });
}

export function getEvent(id: string, opts?: Opts) {
  return request<Event>(`/admin/events/${encodeURIComponent(id)}`, {
    signal: opts?.signal,
  });
}

export function getEventFullText(id: string, opts?: Opts) {
  return request<{ text: string }>(
    `/admin/events/${encodeURIComponent(id)}/text`,
    { signal: opts?.signal },
  );
}

export function exportEventsStream(
  params: EventsFilterParams | URLSearchParams,
  format: "csv" | "ndjson",
  opts?: Opts,
) {
  const qs = buildEventsQuery(params, { format });
  return fetchStream(`/admin/events/export?${qs.toString()}`, {
    signal: opts?.signal,
  });
}

export function getObservedModels(opts?: Opts) {
  return request<ObservedModelsResponse>("/admin/models", {
    signal: opts?.signal,
  });
}

/* ── Analytics & Risk Sources (#10) ────────────────────────────────────── */

export function getAnalytics(params: URLSearchParams, opts?: Opts) {
  return request<Analytics>(`/admin/analytics?${params.toString()}`, {
    signal: opts?.signal,
  });
}

export function getRiskSources(params: URLSearchParams, opts?: Opts) {
  return request<RiskSources>(`/admin/risk-sources?${params.toString()}`, {
    signal: opts?.signal,
  });
}

/* ── Admin Audit Logs & Sessions (#11, #12) ────────────────────────────── */

export function listAdminAuditLogs(
  query: AdminAuditLogsQuery = {},
  opts?: Opts,
) {
  const qs = toQueryString({
    action: query.action,
    search: query.search,
    limit: query.limit ?? 50,
    offset: query.offset ?? 0,
  });
  return request<AdminAuditLogsResponse>(`/admin/audit-logs${qs}`, {
    signal: opts?.signal,
  });
}

export function listAdminSessions(opts?: Opts) {
  return request<AdminSessionsResponse>("/admin/sessions", {
    signal: opts?.signal,
  });
}

export function revokeAdminSession(id: string, opts?: Opts) {
  return request<{ revoked: boolean }>(
    `/admin/sessions/${encodeURIComponent(id)}`,
    { method: "DELETE", signal: opts?.signal },
  );
}

/* ── Alerts & Prometheus Metrics (#13, #14) ────────────────────────────── */

export function getAlertConfig(opts?: Opts) {
  return request<AlertConfig>("/admin/alerts/config", { signal: opts?.signal });
}

export function updateAlertConfig(config: AlertConfig, opts?: Opts) {
  return request<AlertConfig>("/admin/alerts/config", {
    method: "PUT",
    body: JSON.stringify(config),
    signal: opts?.signal,
  });
}

export type AlertTestDraft = {
  webhook_url?: string;
  secret?: string;
};

export function testAlertWebhook(draft?: AlertTestDraft, opts?: Opts) {
  const payload: AlertTestDraft = {};
  if (draft?.webhook_url?.trim()) {
    payload.webhook_url = draft.webhook_url.trim();
  }
  if (draft?.secret?.trim()) {
    payload.secret = draft.secret.trim();
  }
  const hasPayload = Object.keys(payload).length > 0;
  return request<AlertTestResult>("/admin/alerts/test", {
    method: "POST",
    ...(hasPayload ? { body: JSON.stringify(payload) } : {}),
    signal: opts?.signal,
  });
}

export function listAlertEvents(opts?: Opts) {
  return request<AlertEventsResponse>("/admin/alerts/events", {
    signal: opts?.signal,
  });
}

export async function getPrometheusMetrics(opts?: Opts): Promise<string> {
  const response = await fetchStream("/metrics", { signal: opts?.signal });
  return response.text();
}
