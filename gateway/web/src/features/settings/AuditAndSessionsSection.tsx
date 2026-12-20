import { Fragment, useState } from "react";
import {
  keepPreviousData,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  ArrowRight,
  ChevronDown,
  History,
  LogOut,
  Monitor,
  RefreshCw,
  RotateCcw,
  Search,
  ShieldCheck,
  X,
} from "lucide-react";
import {
  listAdminAuditLogs,
  listAdminSessions,
  queryKeys,
  revokeAdminSession,
} from "@/api/endpoints";
import type { AdminAuditLog, AdminSession } from "@/api/types";
import {
  ConfirmDialog,
  CopyButton,
  DataTableShell,
  StatusBadge,
  type StatusTone,
} from "@/components/shared";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import {
  formatBytes,
  formatCount,
  formatDuration,
  formatRelative,
  formatTime,
} from "@/lib/format";
import { notifyError, notifySuccess } from "@/lib/notifications";
import { cn } from "@/lib/utils";
import { diffPolicySnapshots } from "@/features/scenes/sceneHelpers";

const ALL_ACTIONS = "__all__";
const AUDIT_PAGE_SIZE = 20;

const AUDIT_ACTION_META: Record<string, { label: string; tone: StatusTone }> = {
  "policy.update": { label: "更新策略", tone: "teal" },
  "policy.rollback": { label: "回滚策略", tone: "warn" },
  "upstream.update": { label: "更新上游地址", tone: "blue" },
  "jev.update": { label: "更新分类器", tone: "blue" },
  "review_cache.config": { label: "修改缓存配置", tone: "teal" },
  "review_cache.purge": { label: "清空审核缓存", tone: "danger" },
  "alert_config.update": { label: "更新告警配置", tone: "teal" },
  "admin_session.revoke": { label: "吊销管理员会话", tone: "warn" },
  "session_block.unfreeze": { label: "解冻会话", tone: "warn" },
  "session_block.unfreeze_batch": { label: "批量解冻会话", tone: "warn" },
  "trusted_key.sampling": { label: "修改凭证抽样率", tone: "info" },
  "trusted_key.sampling_batch": { label: "批量修改抽样率", tone: "info" },
  "trusted_key.note": { label: "修改凭证备注", tone: "muted" },
  "trusted_key.revoke": { label: "移除可信凭证", tone: "danger" },
  "review_api_key.create": { label: "创建审核 API 密钥", tone: "teal" },
  "review_api_key.update": { label: "更新审核 API 密钥", tone: "info" },
  "review_api_key.revoke": { label: "撤销审核 API 密钥", tone: "danger" },
  "events.export": { label: "导出审核记录", tone: "muted" },
};

const AUDIT_TARGET_LABELS: Record<string, string> = {
  policy: "全局策略",
  policy_change: "策略变更",
  upstream: "上游服务",
  jev: "分类器",
  review_cache: "审核缓存",
  alert_config: "告警配置",
  trusted_key: "可信凭证",
  review_api_key: "审核 API 密钥",
  session_block: "会话冻结",
  admin_session: "管理员会话",
  events: "审核记录",
};

const AUDIT_ACTION_OPTIONS = Object.entries(AUDIT_ACTION_META).map(
  ([value, meta]) => ({
    value,
    label: meta.label,
  }),
);

function actionBadgeMeta(action: string): { label: string; tone: StatusTone } {
  return AUDIT_ACTION_META[action] ?? { label: action, tone: "muted" };
}

function formatAuditTarget(
  targetType: string,
  targetId?: string,
): { full: string; display: string } {
  const type = targetType?.trim() || "";
  const id = targetId?.trim() || "";
  const full = id ? `${type}:${id}` : type;
  if (!full) return { full: "", display: "—" };
  const label = AUDIT_TARGET_LABELS[type] ?? type;
  if (!id || id === "default" || id === "global") {
    return { full, display: label };
  }
  const shortId = id.length > 10 ? `${id.slice(0, 6)}…` : id;
  return {
    full,
    display: label ? `${label} · ${shortId}` : shortId,
  };
}

function summarizeUserAgent(ua: string): string {
  if (!ua.trim()) return "未知客户端";
  let browser = "浏览器";
  if (/Edg\//i.test(ua)) browser = "Edge";
  else if (/Chrome\//i.test(ua) && !/Chromium/i.test(ua)) browser = "Chrome";
  else if (/Firefox\//i.test(ua)) browser = "Firefox";
  else if (/Safari\//i.test(ua) && !/Chrome\//i.test(ua)) browser = "Safari";
  else if (/curl\//i.test(ua)) browser = "curl";

  let os = "";
  if (/Macintosh|Mac OS X/i.test(ua)) os = "macOS";
  else if (/Windows/i.test(ua)) os = "Windows";
  else if (/Linux/i.test(ua)) os = "Linux";
  else if (/iPhone|iPad/i.test(ua)) os = "iOS";
  else if (/Android/i.test(ua)) os = "Android";

  return os ? `${browser} · ${os}` : browser;
}

type AuditDiffChangeKind = "added" | "removed" | "modified";

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return Boolean(value) && typeof value === "object" && !Array.isArray(value);
}

function canonicalSerialize(value: unknown): string {
  if (value === null || typeof value !== "object") {
    return JSON.stringify(value);
  }
  if (Array.isArray(value)) {
    return `[${value
      .map((item) => (item === undefined ? "null" : canonicalSerialize(item)))
      .join(",")}]`;
  }
  const obj = value as Record<string, unknown>;
  const keys = Object.keys(obj)
    .filter((k) => obj[k] !== undefined)
    .sort();
  return `{${keys
    .map((k) => `${JSON.stringify(k)}:${canonicalSerialize(obj[k])}`)
    .join(",")}}`;
}

type AuditFieldChange = {
  key: string;
  label: string;
  kind: AuditDiffChangeKind;
  beforeDisplay?: string;
  afterDisplay?: string;
};

type AuditDetailFact = {
  key: string;
  label: string;
  value: string;
};

const AUDIT_FIELD_LABELS: Record<string, string> = {
  enabled: "功能总开关",
  disabled: "启用状态",
  webhook_url: "Webhook 地址",
  has_secret: "HMAC 签名密钥",
  has_api_key: "分类器密钥",
  on_classifier_error: "分类器故障告警",
  on_spool_fallback: "数据库异常暂存告警",
  on_block_spike: "拦截飙升告警",
  block_spike_threshold: "拦截飙升阈值",
  cooldown_seconds: "告警冷却时间",
  base_url: "接口地址",
  model: "分类器模型",
  timeout_ms: "请求超时",
  max_input_chars: "单次送审上限",
  ttl_days: "缓存有效期",
  max_bytes: "缓存容量上限",
  sample_rate: "抽样率",
  mode: "审核模式",
  note: "备注",
  name: "名称",
  masked: "脱敏密钥",
  masked_key: "脱敏密钥",
  purged: "清理缓存条数",
  deleted_keys: "清理冻结记录",
  requested: "请求处理数量",
  unfrozen: "成功解冻数量",
  updated: "成功更新数量",
  exported: "导出记录数",
  format: "导出格式",
  reason: "变更说明",
  session: "管理员会话",
  revoked: "撤销状态",
  deleted: "移除状态",
  id: "对象标识",
  credential_id: "凭证指纹",
  updated_at: "更新时间",
};

const AUDIT_SKIP_NOISE_KEYS = new Set(["updated_at"]);

function auditFieldLabel(key: string): string {
  return AUDIT_FIELD_LABELS[key] ?? key;
}

function formatAuditFieldValue(key: string, value: unknown): string {
  if (value === null || value === undefined) return "未设置";
  if (typeof value === "boolean") {
    if (key === "disabled") return value ? "已停用" : "已启用";
    if (key === "has_secret" || key === "has_api_key")
      return value ? "已配置" : "未配置";
    if (key === "revoked") return value ? "已撤销" : "正常";
    if (key === "deleted") return value ? "已移除" : "保留";
    return value ? "已开启" : "已关闭";
  }
  if (typeof value === "number") {
    if (key === "sample_rate") {
      if (value === 0) return "免审 (0%)";
      if (value === 100) return "全审 (100%)";
      return `抽样 (${value}%)`;
    }
    if (key === "max_bytes") return formatBytes(value);
    if (key === "timeout_ms") return formatDuration(value);
    if (key === "cooldown_seconds") return `${formatCount(value)} 秒`;
    if (key === "ttl_days") return `${formatCount(value)} 天`;
    if (key === "max_input_chars") return `${formatCount(value)} 字`;
    if (key === "block_spike_threshold") return `${formatCount(value)} 次/分钟`;
    if (key === "purged" || key === "exported") return `${formatCount(value)} 条`;
    if (
      key === "deleted_keys" ||
      key === "requested" ||
      key === "unfrozen" ||
      key === "updated"
    ) {
      return `${formatCount(value)} 个`;
    }
    return formatCount(value);
  }
  if (typeof value === "string") {
    const trimmed = value.trim();
    if (!trimmed) return "空";
    if (key === "mode") {
      if (trimmed === "full_review") return "全审";
      if (trimmed === "partial") return "抽样";
      if (trimmed === "exempt") return "免审";
    }
    if (key === "format") return trimmed.toUpperCase();
    if (key === "updated_at") return formatTime(trimmed);
    if (key === "credential_id" && trimmed.length > 20) {
      return `${trimmed.slice(0, 10)}…${trimmed.slice(-8)}`;
    }
    return trimmed;
  }
  if (Array.isArray(value)) {
    return `${value.length} 项`;
  }
  return JSON.stringify(value);
}

function isPolicyAuditAction(
  action: string,
  before: unknown,
  after: unknown,
): boolean {
  if (action !== "policy.update" && action !== "policy.rollback") return false;
  const b = isPlainObject(before) ? before : null;
  const a = isPlainObject(after) ? after : null;
  return Boolean(
    (b && Array.isArray(b.scenes)) || (a && Array.isArray(a.scenes)),
  );
}

function buildHumanAuditChanges(
  before: unknown,
  after: unknown,
): {
  mode: "diff" | "snapshot";
  changes: AuditFieldChange[];
  facts: AuditDetailFact[];
} {
  const beforeObj = isPlainObject(before) ? before : null;
  const afterObj = isPlainObject(after) ? after : null;

  if (!beforeObj && afterObj) {
    const keys = Object.keys(afterObj);
    const facts: AuditDetailFact[] = Object.entries(afterObj)
      .filter(
        ([key, val]) =>
          val !== undefined &&
          !AUDIT_SKIP_NOISE_KEYS.has(key) &&
          !(key === "id" && keys.length > 2),
      )
      .map(([key, val]) => ({
        key,
        label: auditFieldLabel(key),
        value: formatAuditFieldValue(key, val),
      }));
    return { mode: "snapshot", changes: [], facts };
  }

  if (beforeObj && !afterObj) {
    const facts: AuditDetailFact[] = Object.entries(beforeObj)
      .filter(
        ([key, val]) => val !== undefined && !AUDIT_SKIP_NOISE_KEYS.has(key),
      )
      .map(([key, val]) => ({
        key,
        label: auditFieldLabel(key),
        value: formatAuditFieldValue(key, val),
      }));
    return { mode: "snapshot", changes: [], facts };
  }

  const orderedKeys: string[] = [];
  const seen = new Set<string>();
  for (const key of [
    ...Object.keys(beforeObj ?? {}),
    ...Object.keys(afterObj ?? {}),
  ]) {
    if (!seen.has(key) && !AUDIT_SKIP_NOISE_KEYS.has(key)) {
      seen.add(key);
      orderedKeys.push(key);
    }
  }

  const changes: AuditFieldChange[] = [];
  for (const key of orderedKeys) {
    const inBefore = Boolean(
      beforeObj &&
        Object.prototype.hasOwnProperty.call(beforeObj, key) &&
        beforeObj[key] !== undefined,
    );
    const inAfter = Boolean(
      afterObj &&
        Object.prototype.hasOwnProperty.call(afterObj, key) &&
        afterObj[key] !== undefined,
    );
    if (inBefore && !inAfter) {
      changes.push({
        key,
        label: auditFieldLabel(key),
        kind: "removed",
        beforeDisplay: formatAuditFieldValue(key, beforeObj![key]),
      });
    } else if (!inBefore && inAfter) {
      changes.push({
        key,
        label: auditFieldLabel(key),
        kind: "added",
        afterDisplay: formatAuditFieldValue(key, afterObj![key]),
      });
    } else if (
      beforeObj &&
      afterObj &&
      canonicalSerialize(beforeObj[key]) !== canonicalSerialize(afterObj[key])
    ) {
      changes.push({
        key,
        label: auditFieldLabel(key),
        kind: "modified",
        beforeDisplay: formatAuditFieldValue(key, beforeObj[key]),
        afterDisplay: formatAuditFieldValue(key, afterObj[key]),
      });
    }
  }

  return { mode: "diff", changes, facts: [] };
}

function isRedundantSingleFactSnapshot(
  summary: string | undefined,
  facts: AuditDetailFact[],
  rawObj: Record<string, unknown> | null,
): boolean {
  if (facts.length === 0) return true;
  if (facts.length > 1) return false;
  const normSummary = (summary ?? "").trim().toLowerCase();
  if (!normSummary) return false;
  const fact = facts[0];
  const valText = fact.value.trim().toLowerCase();
  if (valText && normSummary.includes(valText)) return true;
  const rawVal = rawObj?.[fact.key];
  if (typeof rawVal === "number" || typeof rawVal === "string") {
    const token = String(rawVal).trim().toLowerCase();
    if (token && normSummary.includes(token)) return true;
  }
  if (fact.key === "revoked" && rawVal === true && normSummary.includes("撤销")) {
    return true;
  }
  if (fact.key === "deleted" && rawVal === true && normSummary.includes("移除")) {
    return true;
  }
  return false;
}

export function hasAuditChangePayload(log: AdminAuditLog): boolean {
  if (log.before_json == null && log.after_json == null) return false;
  if (isPolicyAuditAction(log.action, log.before_json, log.after_json)) {
    return true;
  }
  const human = buildHumanAuditChanges(log.before_json, log.after_json);
  if (human.mode === "snapshot") {
    const rawObj = isPlainObject(log.after_json)
      ? log.after_json
      : isPlainObject(log.before_json)
        ? log.before_json
        : null;
    return !isRedundantSingleFactSnapshot(log.summary, human.facts, rawObj);
  }
  return true;
}

function AuditDiffInspectorPanel({ log }: { log: AdminAuditLog }) {
  const isPolicyDiff = isPolicyAuditAction(
    log.action,
    log.before_json,
    log.after_json,
  );
  const policyDiff = isPolicyDiff
    ? diffPolicySnapshots(log.before_json, log.after_json)
    : null;
  const human = !isPolicyDiff
    ? buildHumanAuditChanges(log.before_json, log.after_json)
    : null;

  const changeCount = isPolicyDiff
    ? (policyDiff?.topLevel.length ?? 0) + (policyDiff?.scenes.length ?? 0)
    : human?.mode === "diff"
      ? human.changes.length
      : (human?.facts.length ?? 0);

  return (
    <div
      data-testid={`audit-diff-panel-${log.id}`}
      className="space-y-3 border-t border-border/60 bg-well/40 px-4 py-3.5 whitespace-normal"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2 text-xs">
          <span className="font-semibold text-foreground">
            {human?.mode === "snapshot" ? "操作明细" : "变更对比"}
          </span>
          {changeCount > 0 ? (
            <span className="rounded-full border border-border bg-card px-2 py-0.5 text-[11px] tabular-nums text-muted-foreground">
              {human?.mode === "snapshot"
                ? `${changeCount} 项记录`
                : `共 ${changeCount} 处变动`}
            </span>
          ) : (
            <span className="text-[11px] text-muted-foreground">
              本次操作未改变核心配置项
            </span>
          )}
        </div>
      </div>

      {isPolicyDiff && policyDiff ? (
        <div className="space-y-2.5">
          {policyDiff.topLevel.length > 0 && (
            <div className="grid grid-cols-1 gap-2 md:grid-cols-2">
              {policyDiff.topLevel.map((g) => (
                <div
                  key={g.field}
                  data-testid={`audit-policy-top-${g.field}`}
                  className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-border bg-card px-3 py-2 text-xs"
                >
                  <span className="font-medium text-muted-foreground">
                    {g.label}
                  </span>
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span className="rounded bg-rose-500/10 px-1.5 py-0.5 text-rose-700 line-through dark:text-rose-300">
                      {g.before}
                    </span>
                    <ArrowRight className="size-3 shrink-0 text-muted-foreground" />
                    <span className="rounded bg-emerald-500/10 px-1.5 py-0.5 font-medium text-emerald-700 dark:text-emerald-300">
                      {g.after}
                    </span>
                  </div>
                </div>
              ))}
            </div>
          )}
          {policyDiff.scenes.length > 0 && (
            <div className="space-y-2">
              {policyDiff.scenes.map((scene) => (
                <div
                  key={`${scene.kind}-${scene.id}`}
                  data-testid={`audit-policy-scene-${scene.id}`}
                  className={cn(
                    "rounded-xl border px-3.5 py-2.5 text-xs",
                    scene.kind === "added"
                      ? "border-emerald-500/30 bg-emerald-500/[0.06]"
                      : scene.kind === "removed"
                        ? "border-rose-500/30 bg-rose-500/[0.06]"
                        : "border-amber-500/30 bg-amber-500/[0.05]",
                  )}
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="font-semibold text-foreground">
                      {scene.name}
                    </span>
                    <StatusBadge
                      size="xs"
                      tone={
                        scene.kind === "added"
                          ? "ok"
                          : scene.kind === "removed"
                            ? "danger"
                            : scene.kind === "reordered"
                              ? "info"
                              : "warn"
                      }
                      label={
                        scene.kind === "added"
                          ? "新增场景"
                          : scene.kind === "removed"
                            ? "移除场景"
                            : scene.kind === "reordered"
                              ? "调整顺序"
                              : "修改场景"
                      }
                    />
                  </div>
                  {(scene.fieldChanges.length > 0 ||
                    scene.conditionChanges.length > 0) && (
                    <ul className="mt-1.5 space-y-1 text-[11px] text-muted-foreground">
                      {scene.fieldChanges.map((detail, idx) => (
                        <li key={`f-${idx}`}>· {detail}</li>
                      ))}
                      {scene.conditionChanges.map((cond, idx) => (
                        <li key={`c-${idx}`}>
                          ·{" "}
                          {cond.kind === "added"
                            ? `新增条件 ${cond.label} ${cond.detail}`
                            : cond.kind === "removed"
                              ? `移除条件 ${cond.label} ${cond.detail}`
                              : `调整条件 ${cond.label}：${cond.detail}`}
                        </li>
                      ))}
                    </ul>
                  )}
                </div>
              ))}
            </div>
          )}
          {policyDiff.topLevel.length === 0 &&
            policyDiff.scenes.length === 0 && (
              <div className="rounded-xl border border-border bg-card px-3 py-2.5 text-xs text-muted-foreground">
                本次策略保存未改变任何场景或全局配置项。
              </div>
            )}
        </div>
      ) : human?.mode === "snapshot" ? (
        <div className="grid grid-cols-1 gap-2 sm:grid-cols-2 lg:grid-cols-3">
          {human.facts.map((fact) => (
            <div
              key={fact.key}
              data-testid={`audit-fact-${fact.key}`}
              className="flex flex-col gap-0.5 rounded-xl border border-border bg-card px-3 py-2"
            >
              <span className="text-[11px] text-muted-foreground">
                {fact.label}
              </span>
              <span className="break-all text-xs font-medium text-foreground">
                {fact.value}
              </span>
            </div>
          ))}
        </div>
      ) : human && human.changes.length > 0 ? (
        <div className="space-y-2">
          {human.changes.map((item) => (
            <div
              key={item.key}
              data-testid={`audit-diff-item-${item.key}`}
              className="flex flex-col gap-1.5 rounded-xl border border-border bg-card px-3.5 py-2.5 sm:flex-row sm:items-center sm:justify-between sm:gap-4"
            >
              <div className="flex shrink-0 items-center gap-2">
                <span className="text-xs font-medium text-foreground">
                  {item.label}
                </span>
                <StatusBadge
                  size="xs"
                  tone={
                    item.kind === "added"
                      ? "ok"
                      : item.kind === "removed"
                        ? "danger"
                        : "warn"
                  }
                  label={
                    item.kind === "added"
                      ? "新增"
                      : item.kind === "removed"
                        ? "移除"
                        : "变更"
                  }
                />
              </div>

              <div className="flex flex-wrap items-center gap-1.5 text-xs">
                {item.beforeDisplay !== undefined && (
                  <span className="max-w-full break-all rounded-md bg-rose-500/10 px-2 py-0.5 text-rose-700 line-through dark:text-rose-300">
                    {item.beforeDisplay}
                  </span>
                )}
                {item.beforeDisplay !== undefined &&
                  item.afterDisplay !== undefined && (
                    <ArrowRight className="size-3 shrink-0 text-muted-foreground" />
                  )}
                {item.afterDisplay !== undefined && (
                  <span className="max-w-full break-all rounded-md bg-emerald-500/10 px-2 py-0.5 font-medium text-emerald-700 dark:text-emerald-300">
                    {item.afterDisplay}
                  </span>
                )}
              </div>
            </div>
          ))}
        </div>
      ) : (
        <div className="rounded-xl border border-border bg-card px-3 py-2.5 text-xs text-muted-foreground">
          本次操作前后配置一致，无实质变更项。
        </div>
      )}
    </div>
  );
}

export function AuditAndSessionsSection() {
  const queryClient = useQueryClient();

  const [actionFilter, setActionFilter] = useState("");
  const [searchKeyword, setSearchKeyword] = useState("");
  const [offset, setOffset] = useState(0);
  const [expandedIds, setExpandedIds] = useState<Set<string>>(() => new Set());
  const [revokeTarget, setRevokeTarget] = useState<AdminSession | null>(null);

  function toggleAuditRow(rowKey: string) {
    setExpandedIds((prev) => {
      const next = new Set(prev);
      if (next.has(rowKey)) next.delete(rowKey);
      else next.add(rowKey);
      return next;
    });
  }

  const sessionsQuery = useQuery({
    queryKey: queryKeys.adminSessions,
    queryFn: ({ signal }) => listAdminSessions({ signal }),
  });

  const auditFilter = {
    action: actionFilter || undefined,
    search: searchKeyword.trim() || undefined,
    limit: AUDIT_PAGE_SIZE,
    offset,
  };

  const auditLogsQuery = useQuery({
    queryKey: queryKeys.auditLogs(auditFilter),
    queryFn: ({ signal }) => listAdminAuditLogs(auditFilter, { signal }),
    placeholderData: keepPreviousData,
  });

  async function handleConfirmRevoke() {
    if (!revokeTarget) return;
    try {
      await revokeAdminSession(revokeTarget.id);
      notifySuccess("已强制下线该管理员会话");
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: queryKeys.adminSessions }),
        queryClient.invalidateQueries({ queryKey: ["audit-logs"] }),
      ]);
    } catch (error) {
      notifyError(error);
      throw error;
    }
  }

  function handleActionChange(val: string) {
    setActionFilter(val === ALL_ACTIONS ? "" : val);
    setOffset(0);
  }

  function handleSearchChange(val: string) {
    setSearchKeyword(val);
    setOffset(0);
  }

  function handleResetFilters() {
    setActionFilter("");
    setSearchKeyword("");
    setOffset(0);
  }

  const sessions = sessionsQuery.data?.items ?? [];
  const auditLogs = auditLogsQuery.data?.items ?? [];
  const hasFilters = Boolean(actionFilter || searchKeyword.trim());
  const currentPage = Math.floor(offset / AUDIT_PAGE_SIZE) + 1;

  return (
    <div className="space-y-6">
      {/* Active Admin Sessions Panel */}
      <DataTableShell
        isLoading={sessionsQuery.isLoading}
        isFetching={sessionsQuery.isFetching}
        isEmpty={!sessionsQuery.isLoading && sessions.length === 0}
        error={sessionsQuery.error}
        onRetry={() => void sessionsQuery.refetch()}
        emptyTitle="暂无活跃管理员会话"
        emptyDescription="当前未检测到已持久化的在线管理员终端会话。"
        skeletonRows={3}
        skeletonCols={5}
        toolbar={
          <>
            <div className="flex items-center gap-2.5">
              <span className="inline-flex size-8 shrink-0 items-center justify-center rounded-xl bg-teal-500/12 text-teal-600 ring-1 ring-teal-500/25 dark:text-teal-300">
                <ShieldCheck className="size-4" />
              </span>
              <div>
                <div className="flex items-center gap-2">
                  <h2 className="text-sm font-semibold text-foreground">
                    在线管理员会话
                  </h2>
                  <StatusBadge tone="teal" dot={false} size="xs" className="tabular-nums">
                    {sessions.length} 个在线
                  </StatusBadge>
                </div>
                <p className="text-xs text-muted-foreground">
                  查看所有已登录运维控制台的终端会话，支持立即吊销异常或闲置的非当前会话。
                </p>
              </div>
            </div>

            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={sessionsQuery.isFetching}
              onClick={() => void sessionsQuery.refetch()}
            >
              <RefreshCw
                className={cn(
                  "size-3.5",
                  sessionsQuery.isFetching && "animate-spin",
                )}
              />
              <span>刷新会话</span>
            </Button>
          </>
        }
      >
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead className="px-4">状态与终端</TableHead>
              <TableHead>来源 IP</TableHead>
              <TableHead>登录时间</TableHead>
              <TableHead>过期时间</TableHead>
              <TableHead className="px-4 text-right">操作</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {sessions.map((session) => (
              <TableRow key={session.id}>
                <TableCell className="px-4">
                  <div className="flex items-start gap-2.5">
                    <Monitor className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
                    <div className="flex flex-wrap items-center gap-2">
                      <span
                        title={session.user_agent || session.id}
                        className="text-xs font-medium text-foreground"
                      >
                        {summarizeUserAgent(session.user_agent)}
                      </span>
                      {session.current ? (
                        <StatusBadge tone="teal" pulse size="xs">
                          当前会话
                        </StatusBadge>
                      ) : (
                        <StatusBadge tone="muted" size="xs">
                          其他终端
                        </StatusBadge>
                      )}
                    </div>
                  </div>
                </TableCell>
                <TableCell className="font-mono text-xs tabular-nums text-foreground">
                  {session.client_ip || "—"}
                </TableCell>
                <TableCell className="text-xs tabular-nums text-muted-foreground">
                  <div>{formatTime(session.created_at, { seconds: true })}</div>
                  <div className="text-[11px]">
                    {formatRelative(session.created_at)}
                  </div>
                </TableCell>
                <TableCell className="font-mono text-xs tabular-nums text-muted-foreground">
                  {formatTime(session.expires_at)}
                </TableCell>
                <TableCell className="px-4 text-right">
                  {session.current ? (
                    <span className="text-xs text-muted-foreground">
                      当前使用中
                    </span>
                  ) : (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={() => setRevokeTarget(session)}
                      className="text-amber-700 hover:border-amber-500/40 hover:bg-amber-500/10 hover:text-amber-700 dark:text-amber-300 dark:hover:text-amber-200"
                    >
                      <LogOut className="size-3.5" />
                      <span>强制下线</span>
                    </Button>
                  )}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </DataTableShell>

      {/* Operator Mutation Audit Log */}
      <DataTableShell
        isLoading={auditLogsQuery.isLoading}
        isFetching={auditLogsQuery.isFetching}
        isEmpty={!auditLogsQuery.isLoading && auditLogs.length === 0}
        error={auditLogsQuery.error}
        onRetry={() => void auditLogsQuery.refetch()}
        emptyTitle={hasFilters ? "没有匹配的审计日志" : "暂无管理员操作审计记录"}
        emptyDescription={
          hasFilters
            ? "尝试调整操作类型筛选或清空搜索关键词。"
            : "后续所有策略变更、上游配置、缓存清理、密钥与会话管理操作都将自动记录于此。"
        }
        emptyAction={
          hasFilters ? (
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={handleResetFilters}
            >
              <RotateCcw className="size-3.5" />
              清空筛选
            </Button>
          ) : undefined
        }
        skeletonRows={5}
        skeletonCols={6}
        pagination={
          auditLogsQuery.data
            ? {
                page: currentPage,
                pageSize: AUDIT_PAGE_SIZE,
                total: auditLogsQuery.data.total,
                hasPrev: offset > 0,
                hasNext: Boolean(auditLogsQuery.data.has_more),
                onPrev: () =>
                  setOffset((prev) => Math.max(0, prev - AUDIT_PAGE_SIZE)),
                onNext: () => setOffset((prev) => prev + AUDIT_PAGE_SIZE),
              }
            : undefined
        }
        toolbar={
          <div className="flex w-full flex-col gap-3">
            <div className="flex flex-wrap items-center justify-between gap-3">
              <div className="flex items-center gap-2.5">
                <span className="inline-flex size-8 shrink-0 items-center justify-center rounded-xl bg-blue-500/12 text-blue-600 ring-1 ring-blue-500/25 dark:text-blue-300">
                  <History className="size-4" />
                </span>
                <div>
                  <h2 className="text-sm font-semibold text-foreground">
                    管理员操作审计日志
                  </h2>
                  <p className="text-xs text-muted-foreground">
                    不可篡改地追踪策略、上游、分类器、缓存、告警与会话的每一次运维写操作（自动脱敏密钥）。
                  </p>
                </div>
              </div>

              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={auditLogsQuery.isFetching}
                onClick={() => void auditLogsQuery.refetch()}
              >
                <RefreshCw
                  className={cn(
                    "size-3.5",
                    auditLogsQuery.isFetching && "animate-spin",
                  )}
                />
                <span>刷新</span>
              </Button>
            </div>

            <div className="flex flex-wrap items-center gap-2.5">
              <Select
                value={actionFilter || ALL_ACTIONS}
                onValueChange={handleActionChange}
              >
                <SelectTrigger
                  aria-label="按操作类型筛选"
                  size="sm"
                  className="w-48"
                >
                  <SelectValue placeholder="全部操作类型" />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value={ALL_ACTIONS}>全部操作类型</SelectItem>
                  {AUDIT_ACTION_OPTIONS.map((opt) => (
                    <SelectItem key={opt.value} value={opt.value}>
                      {opt.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>

              <div className="relative min-w-[220px] flex-1 sm:max-w-xs">
                <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
                <Input
                  aria-label="搜索审计日志"
                  placeholder="搜索操作摘要、目标或 IP…"
                  value={searchKeyword}
                  onChange={(e) => handleSearchChange(e.target.value)}
                  className="h-8 pr-7 pl-8 text-xs"
                />
                {searchKeyword && (
                  <button
                    type="button"
                    aria-label="清空审计日志搜索"
                    onClick={() => handleSearchChange("")}
                    className="absolute top-1/2 right-2 -translate-y-1/2 rounded-md p-0.5 text-muted-foreground transition-colors hover:text-foreground"
                  >
                    <X className="size-3.5" />
                  </button>
                )}
              </div>

              {hasFilters && (
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  onClick={handleResetFilters}
                >
                  <RotateCcw className="size-3.5" />
                  清空筛选
                </Button>
              )}
            </div>
          </div>
        }
      >
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead className="w-[104px] px-4">时间</TableHead>
              <TableHead className="w-[108px]">操作者 / IP</TableHead>
              <TableHead className="w-[116px]">操作类型</TableHead>
              <TableHead className="w-[164px]">目标对象</TableHead>
              <TableHead className="min-w-[220px]">变更摘要</TableHead>
              <TableHead className="w-[96px] px-4 text-right">状态</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {auditLogs.map((log) => {
              const meta = actionBadgeMeta(log.action);
              const okStatus =
                !log.status ||
                log.status === "ok" ||
                log.status === "success";
              const target = formatAuditTarget(log.target_type, log.target_id);
              const rowKey = String(log.id);
              const hasDiff = hasAuditChangePayload(log);
              const isExpanded = hasDiff && expandedIds.has(rowKey);
              const formattedTime = formatTime(log.time, { seconds: true });
              const [datePart, timePart] = formattedTime.split(" ");

              return (
                <Fragment key={rowKey}>
                  <TableRow
                    onClick={
                      hasDiff
                        ? (event) => {
                            if (
                              (event.target as HTMLElement | null)?.closest(
                                "button, a, input, textarea, select",
                              )
                            ) {
                              return;
                            }
                            if (window.getSelection()?.toString()) return;
                            toggleAuditRow(rowKey);
                          }
                        : undefined
                    }
                    className={cn(
                      hasDiff && "cursor-pointer",
                      isExpanded && "bg-well/50",
                    )}
                  >
                    <TableCell className="w-[104px] px-4 font-mono text-xs tabular-nums text-muted-foreground">
                      {timePart ? (
                        <div className="leading-snug">
                          <div>{datePart}</div>
                          <div className="text-[11px] opacity-85">
                            {timePart}
                          </div>
                        </div>
                      ) : (
                        formattedTime
                      )}
                    </TableCell>
                    <TableCell className="w-[108px]">
                      <div className="leading-snug">
                        <div className="text-xs font-medium text-foreground">
                          {log.actor || "admin"}
                        </div>
                        <div className="font-mono text-[11px] tabular-nums text-muted-foreground">
                          {log.client_ip || "—"}
                        </div>
                      </div>
                    </TableCell>
                    <TableCell className="w-[116px]">
                      <StatusBadge tone={meta.tone} size="xs" dot={false}>
                        {meta.label}
                      </StatusBadge>
                    </TableCell>
                    <TableCell className="max-w-[164px] text-xs text-muted-foreground">
                      <div className="flex min-w-0 items-center gap-1">
                        <span
                          className="min-w-0 truncate"
                          title={target.full || undefined}
                        >
                          {target.display}
                        </span>
                        {target.full && (
                          <CopyButton
                            value={target.full}
                            label={`复制目标对象 ${target.display}`}
                            size="icon-xs"
                            className="shrink-0 opacity-70 hover:opacity-100"
                          />
                        )}
                      </div>
                    </TableCell>
                    <TableCell className="min-w-[220px] whitespace-normal text-xs leading-relaxed text-foreground">
                      {log.summary || "—"}
                    </TableCell>
                    <TableCell className="w-[96px] px-4 text-right">
                      <div className="inline-flex flex-col items-end gap-1">
                        <StatusBadge
                          tone={okStatus ? "ok" : "danger"}
                          size="xs"
                        >
                          {okStatus ? "成功" : log.status}
                        </StatusBadge>
                        {hasDiff && (
                          <button
                            type="button"
                            aria-expanded={isExpanded}
                            onClick={(e) => {
                              e.stopPropagation();
                              toggleAuditRow(rowKey);
                            }}
                            className={cn(
                              "inline-flex shrink-0 cursor-pointer items-center gap-0.5 rounded-md px-1.5 py-0.5 text-[11px] font-medium transition-colors",
                              isExpanded
                                ? "bg-primary/12 text-primary"
                                : "text-muted-foreground hover:bg-well hover:text-foreground",
                            )}
                          >
                            <span>{isExpanded ? "收起" : "查看变更"}</span>
                            <ChevronDown
                              aria-hidden
                              className={cn(
                                "size-3.5 transition-transform duration-200",
                                isExpanded && "rotate-180",
                              )}
                            />
                          </button>
                        )}
                      </div>
                    </TableCell>
                  </TableRow>
                  {isExpanded && (
                    <TableRow className="hover:bg-transparent">
                      <TableCell colSpan={6} className="p-0">
                        <AuditDiffInspectorPanel log={log} />
                      </TableCell>
                    </TableRow>
                  )}
                </Fragment>
              );
            })}
          </TableBody>
        </Table>
      </DataTableShell>

      {/* Revoke Non-Current Session Confirm Dialog */}
      <ConfirmDialog
        open={Boolean(revokeTarget)}
        onOpenChange={(open) => {
          if (!open) setRevokeTarget(null);
        }}
        tone="warn"
        title="确认强制下线该管理员会话？"
        description={
          revokeTarget ? (
            <span>
              将立即吊销来自{" "}
              <code className="rounded bg-well px-1.5 py-0.5 font-mono text-xs font-semibold text-foreground">
                {revokeTarget.client_ip || "未知 IP"}
              </code>{" "}
              （{summarizeUserAgent(revokeTarget.user_agent)}）的登录凭证，该终端需重新输入管理员密码才能访问控制台。
            </span>
          ) : (
            ""
          )
        }
        confirmLabel="确认强制下线"
        onConfirm={handleConfirmRevoke}
      />
    </div>
  );
}
