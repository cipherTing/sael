import type {
  Action,
  Event,
  EventCursor,
  EventKind,
  EventsFilterParams,
  RequestParameters,
} from "@/api/types";
import type { StatusTone } from "@/components/shared/StatusBadge";
import type { TimeRangeValue } from "@/components/shared/TimeRangePicker";
import { formatCount } from "@/lib/format";

export type RecordTabKind = "" | "hit" | "failure" | "warning";

export type RecordsFilterState = {
  kind: RecordTabKind;
  action: Action | "";
  transport: "http" | "ws" | "";
  folded: "" | "true" | "false";
  request_source: "gateway" | "review_api" | "";
  scene: string;
  endpoint: string;
  model: string;
  error_kind: string;
  client_ip: string;
  credential_id: string;
  review_api_key_id: string;
  session_id: string;
  search: string;
  include_unreviewed: boolean;
};

export const RECORD_TABS: { value: RecordTabKind; label: string }[] = [
  { value: "", label: "全部" },
  { value: "hit", label: "命中" },
  { value: "failure", label: "失败" },
  { value: "warning", label: "警告" },
];

export const FAILURE_ERROR_KINDS = [
  "classifier_timeout",
  "classifier_unavailable",
  "classifier_invalid_response",
] as const;

export const WARNING_ERROR_KINDS = [
  "session_blocked",
  "classifier_input_too_long",
] as const;

export function allowedErrorKindsForTab(kind: RecordTabKind): readonly string[] {
  if (kind === "failure") return FAILURE_ERROR_KINDS;
  if (kind === "warning") return WARNING_ERROR_KINDS;
  return [];
}

export function isErrorKindCompatibleWithTab(
  errorKind: string,
  kind: RecordTabKind,
): boolean {
  if (!errorKind) return true;
  if (kind === "") return true;
  if (kind === "hit") return false;
  return allowedErrorKindsForTab(kind).includes(errorKind);
}

export const MAX_EXPORT_DAYS = 31;

export function parseRecordsFilters(
  params: URLSearchParams,
): RecordsFilterState {
  const rawKind = params.get("kind") || "";
  const kind: RecordTabKind =
    rawKind === "hit" || rawKind === "failure" || rawKind === "warning"
      ? rawKind
      : "";
  const rawAction = params.get("action") || "";
  const action: Action | "" =
    rawAction === "allow" || rawAction === "block" ? rawAction : "";
  const rawTransport = params.get("transport") || "";
  const transport: "http" | "ws" | "" =
    rawTransport === "http" || rawTransport === "ws" ? rawTransport : "";
  const rawFolded = params.get("folded") || "";
  const folded: "" | "true" | "false" =
    rawFolded === "true" || rawFolded === "false" ? rawFolded : "";
  const rawSource = params.get("request_source") || "";
  const request_source: "gateway" | "review_api" | "" =
    rawSource === "gateway" || rawSource === "review_api" ? rawSource : "";

  return {
    kind,
    action,
    transport,
    folded,
    request_source,
    scene: params.get("scene") || "",
    endpoint: params.get("endpoint") || "",
    model: params.get("model") || "",
    error_kind: params.get("error_kind") || "",
    client_ip: params.get("client_ip") || "",
    credential_id: params.get("credential_id") || "",
    review_api_key_id: params.get("review_api_key_id") || "",
    session_id: params.get("session_id") || "",
    search: params.get("search") || "",
    include_unreviewed: params.get("include_unreviewed") === "true",
  };
}

export function supportsUnreviewedToggle(kind: RecordTabKind): boolean {
  return kind === "" || kind === "hit";
}

export function buildEventsApiParams(
  filters: RecordsFilterState,
  resolvedRangeParams: URLSearchParams,
  cursor?: EventCursor,
  limit = 50,
): URLSearchParams {
  const qs = new URLSearchParams();
  for (const key of ["start", "end", "minutes"]) {
    const v = resolvedRangeParams.get(key);
    if (v) qs.set(key, v);
  }
  const obj: EventsFilterParams = {
    kind: filters.kind || undefined,
    action: filters.action || undefined,
    transport: filters.transport || undefined,
    folded:
      filters.folded === "true"
        ? true
        : filters.folded === "false"
          ? false
          : undefined,
    request_source: filters.request_source || undefined,
    scene: filters.scene || undefined,
    endpoint: filters.endpoint || undefined,
    model: filters.model || undefined,
    error_kind: filters.error_kind || undefined,
    client_ip: filters.client_ip || undefined,
    credential_id: filters.credential_id || undefined,
    review_api_key_id: filters.review_api_key_id || undefined,
    session_id: filters.session_id || undefined,
    search: filters.search.trim() || undefined,
    include_unreviewed:
      supportsUnreviewedToggle(filters.kind) && filters.include_unreviewed
        ? true
        : undefined,
    before_time: cursor?.before_time,
    before_id: cursor?.before_id,
    limit,
  };
  for (const [k, v] of Object.entries(obj)) {
    if (v === undefined || v === null || v === "") continue;
    qs.set(k, String(v));
  }
  return qs;
}

export function countActiveFilters(filters: RecordsFilterState): number {
  let n = 0;
  if (filters.action) n++;
  if (filters.transport) n++;
  if (filters.folded) n++;
  if (filters.request_source) n++;
  if (filters.scene) n++;
  if (filters.endpoint) n++;
  if (filters.model) n++;
  if (filters.error_kind) n++;
  if (filters.client_ip) n++;
  if (filters.credential_id) n++;
  if (filters.review_api_key_id) n++;
  if (filters.session_id) n++;
  if (filters.search.trim()) n++;
  if (supportsUnreviewedToggle(filters.kind) && filters.include_unreviewed) n++;
  return n;
}

export function countMoreFilters(filters: RecordsFilterState): number {
  let n = 0;
  if (filters.transport) n++;
  if (filters.request_source) n++;
  if (filters.folded) n++;
  if (supportsUnreviewedToggle(filters.kind) && filters.include_unreviewed) n++;
  return n;
}

export function eventKindMeta(kind: EventKind | string): {
  label: string;
  tone: StatusTone;
} {
  switch (kind) {
    case "hit":
      return { label: "命中", tone: "danger" };
    case "failure":
      return { label: "失败", tone: "danger" };
    case "warning":
      return { label: "警告", tone: "warn" };
    case "exempt":
      return { label: "免审放行", tone: "teal" };
    case "sampled":
      return { label: "抽样跳过", tone: "blue" };
    default:
      return { label: kind || "未知", tone: "muted" };
  }
}

export function traceStatusMeta(status: string): {
  label: string;
  tone: StatusTone;
} {
  switch (status) {
    case "effective":
      return { label: "生效命中", tone: "danger" };
    case "priority_skipped":
      return { label: "高优场景已命中", tone: "warn" };
    case "endpoint_skipped":
      return { label: "端点不匹配", tone: "muted" };
    case "model_skipped":
      return { label: "模型不匹配", tone: "muted" };
    case "not_matched":
      return { label: "未命中", tone: "ok" };
    case "disabled":
      return { label: "已停用跳过", tone: "muted" };
    case "matched":
      return { label: "已命中", tone: "warn" };
    case "shadowed":
      return { label: "命中但被高优覆盖", tone: "warn" };
    case "unmatched":
      return { label: "未命中", tone: "muted" };
    case "skipped":
    case "skipped_scope":
    case "scope_mismatch":
      return { label: "范围不匹配跳过", tone: "info" };
    default:
      return { label: status || "已评估", tone: "muted" };
  }
}

export function computeRangeSpanDays(range: TimeRangeValue): number {
  if (range.start && range.end) {
    const startMs = Date.parse(range.start);
    const endMs = Date.parse(range.end);
    if (Number.isFinite(startMs) && Number.isFinite(endMs) && endMs > startMs) {
      return (endMs - startMs) / 86_400_000;
    }
  }
  return range.hours / 24;
}

export type NdjsonValidationResult = {
  complete: boolean;
  exported?: number;
  error?: string;
};

/**
 * Validates that an NDJSON export stream ended cleanly with
 * `{"__export_status__":"complete","exported":N}`.
 */
export function validateNdjsonCompletion(raw: string): NdjsonValidationResult {
  const lines = raw
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter(Boolean);
  if (lines.length === 0) {
    return {
      complete: false,
      error: "导出传输中断，文件不完整，请重试",
    };
  }
  const lastLine = lines[lines.length - 1];
  try {
    const parsed: unknown = JSON.parse(lastLine);
    if (
      parsed &&
      typeof parsed === "object" &&
      !Array.isArray(parsed) &&
      (parsed as { __export_status__?: unknown }).__export_status__ ===
        "complete"
    ) {
      const exportedRaw = (parsed as { exported?: unknown }).exported;
      return {
        complete: true,
        exported:
          typeof exportedRaw === "number" && Number.isFinite(exportedRaw)
            ? exportedRaw
            : undefined,
      };
    }
    return {
      complete: false,
      error: "导出传输中断，文件不完整，请重试",
    };
  } catch {
    return {
      complete: false,
      error: "导出传输中断，文件不完整，请重试",
    };
  }
}

export type ParameterRow = {
  key: string;
  label: string;
  value: string;
  copyable?: boolean;
};

const REASONING_EFFORT_LABELS: Record<string, string> = {
  low: "低",
  medium: "中",
  high: "高",
};

const PARAM_LABELS: {
  key: keyof RequestParameters;
  label: string;
  copyable?: boolean;
}[] = [
  { key: "conversation_id", label: "会话 ID", copyable: true },
  {
    key: "previous_response_id",
    label: "前置响应 ID",
    copyable: true,
  },
  { key: "reasoning_effort", label: "推理强度" },
  { key: "service_tier", label: "服务层级" },
  { key: "thinking_type", label: "思考模式" },
  { key: "thinking_budget", label: "思考预算" },
  { key: "max_tokens", label: "最大输出 Token" },
  { key: "max_output_tokens", label: "最大输出 Token" },
  { key: "max_completion_tokens", label: "最大输出 Token" },
  { key: "temperature", label: "采样温度" },
  { key: "top_p", label: "核采样" },
  { key: "seed", label: "随机种子" },
  { key: "tool_count", label: "工具数量" },
  { key: "tool_choice", label: "工具选择" },
  { key: "response_format", label: "输出格式" },
  { key: "image_size", label: "图像尺寸" },
  { key: "image_quality", label: "图像质量" },
  { key: "image_count", label: "图像数量" },
  { key: "image_output_format", label: "图像格式" },
];

export function extractParameterRows(
  params?: RequestParameters,
  options?: { sessionId?: string },
): ParameterRow[] {
  if (!params) return [];
  const rows: ParameterRow[] = [];
  for (const spec of PARAM_LABELS) {
    const val = params[spec.key];
    if (val === undefined || val === null || val === "") continue;
    if (
      spec.key === "conversation_id" &&
      options?.sessionId &&
      String(val) === options.sessionId
    ) {
      continue;
    }
    let display = typeof val === "number" ? formatCount(val) : String(val);
    if (spec.key === "reasoning_effort" && typeof val === "string") {
      display = REASONING_EFFORT_LABELS[val.toLowerCase()] ?? display;
    }
    rows.push({
      key: spec.key,
      label: spec.label,
      value: display,
      copyable: spec.copyable,
    });
  }
  return rows;
}

export function formatEndpointFallback(endpoint?: string): string {
  return endpoint && endpoint.trim() ? endpoint.trim() : "全部端点";
}

export function buildSimulatorLink(event: Event, returnPath: string): string {
  const qs = new URLSearchParams();
  qs.set("tab", "simulator");
  qs.set("sample", event.id);
  if (returnPath) {
    qs.set("return", returnPath);
  }
  return `/scenes?${qs.toString()}`;
}
