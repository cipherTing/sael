import { useState } from "react";
import { Link } from "react-router";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import {
  Activity,
  Bot,
  ChevronRight,
  Database,
  Globe,
  HardDrive,
  Loader2,
  Radio,
  Server,
  Zap,
} from "lucide-react";
import { probeUpstream, queryKeys } from "@/api/endpoints";
import type { RuntimeStatus, UpstreamProbeResult } from "@/api/types";
import { Button } from "@/components/ui/button";
import { StatusBadge, type StatusTone } from "@/components/shared/StatusBadge";
import { errorNames } from "@/lib/analytics";
import {
  formatBytes,
  formatCount,
  formatDuration,
  formatPercent,
  formatRelative,
} from "@/lib/format";
import { notifyError, notifySuccess } from "@/lib/notifications";
import { cn } from "@/lib/utils";
import { clampPercent } from "./dashboardUtils";

type RuntimeHealthPanelProps = {
  runtime?: RuntimeStatus;
  loading?: boolean;
};

function statusTone(status?: string): { tone: StatusTone; label: string } {
  switch (status) {
    case "ok":
      return { tone: "ok", label: "正常" };
    case "degraded":
      return { tone: "warn", label: "降级" };
    case "disabled":
      return { tone: "muted", label: "未启用" };
    case "unconfigured":
      return { tone: "warn", label: "未配置" };
    case "error":
      return { tone: "danger", label: "异常" };
    default:
      return { tone: "info", label: "待探测" };
  }
}

function guardrailBarTone(pct: number): string {
  if (pct >= 85) return "from-rose-500 to-pink-500";
  if (pct >= 65) return "from-amber-500 to-orange-400";
  return "from-teal-500 to-blue-500";
}

function formatDependencyLatency(
  latencyMs: number | undefined,
  allowSubMsWhenOk: boolean,
  isOk: boolean,
): string | null {
  if (latencyMs === undefined || !Number.isFinite(latencyMs)) return null;
  if (latencyMs > 0) return formatDuration(latencyMs);
  if (allowSubMsWhenOk && isOk && latencyMs === 0) return "< 1 ms";
  return null;
}

export function RuntimeHealthPanel({
  runtime,
  loading = false,
}: RuntimeHealthPanelProps) {
  const queryClient = useQueryClient();
  const [probeResult, setProbeResult] = useState<UpstreamProbeResult | null>(
    null,
  );
  const [guardrailsExpanded, setGuardrailsExpanded] = useState(false);

  const probeMutation = useMutation({
    mutationFn: () => probeUpstream(),
    onSuccess: (res) => {
      setProbeResult(res);
      if (res.ok) {
        notifySuccess(`上游探活成功 · ${formatDuration(res.latency_ms)}`);
      } else {
        notifyError(new Error(res.error || "上游连通性探测失败"));
      }
      void queryClient.invalidateQueries({ queryKey: queryKeys.runtime });
    },
    onError: (err) => {
      notifyError(err);
    },
  });

  const deps = runtime?.dependencies;
  const guardrails = runtime?.guardrails;

  const pgMeta = statusTone(deps?.postgres.status);
  const redisMeta = statusTone(deps?.redis.status);
  const cacheMeta = statusTone(deps?.review_cache.status);
  const classifierStatus =
    deps?.classifier.status ??
    (runtime?.classifier === "ok"
      ? "ok"
      : runtime?.classifier === "not_checked"
        ? "unknown"
        : runtime?.classifier
          ? "error"
          : "unknown");
  const classifierMeta = statusTone(classifierStatus);

  const upstreamStatus = probeResult
    ? probeResult.ok
      ? "ok"
      : "error"
    : deps?.upstream.status;
  const upstreamMeta = statusTone(upstreamStatus);
  const upstreamLatency =
    probeResult?.latency_ms ?? deps?.upstream.latency_ms;
  const pgLatencyText = formatDependencyLatency(
    deps?.postgres.latency_ms,
    true,
    deps?.postgres.status === "ok",
  );
  const redisLatencyText =
    deps?.redis.status === "ok"
      ? formatDependencyLatency(deps.redis.latency_ms, true, true)
      : null;
  const classifierLatencyText = formatDependencyLatency(
    deps?.classifier.latency_ms,
    false,
    false,
  );
  const upstreamLatencyText =
    upstreamStatus !== "unknown"
      ? formatDependencyLatency(
          upstreamLatency,
          Boolean(probeResult?.ok),
          Boolean(probeResult?.ok),
        )
      : null;

  const lastErrKind =
    deps?.classifier.last_error_kind ?? runtime?.last_error_kind;
  const lastErrAt = deps?.classifier.last_error_at ?? runtime?.last_error_at;

  const bodyPct = guardrails
    ? clampPercent(
        guardrails.in_flight_body_bytes,
        guardrails.max_in_flight_body_bytes,
      )
    : 0;
  const reviewPct = guardrails
    ? clampPercent(
        guardrails.review_active,
        guardrails.async_review_concurrency,
      )
    : 0;
  const heapPct = guardrails
    ? clampPercent(guardrails.heap_alloc_bytes, guardrails.go_mem_limit_bytes)
    : 0;
  const anyGuardrailHigh = bodyPct > 50 || reviewPct > 50 || heapPct > 50;
  const showGuardrailBars = anyGuardrailHigh || guardrailsExpanded;

  const bodyText = guardrails
    ? guardrails.max_in_flight_body_bytes > 0
      ? `${guardrails.in_flight_body_bytes <= 0 ? "0" : formatBytes(guardrails.in_flight_body_bytes)} / ${formatBytes(guardrails.max_in_flight_body_bytes)}`
      : formatBytes(guardrails.in_flight_body_bytes)
    : "—";
  const reviewText = guardrails
    ? `${formatCount(guardrails.review_active)} / ${formatCount(guardrails.async_review_concurrency)}`
    : "—";
  const heapText = guardrails
    ? guardrails.go_mem_limit_bytes > 0
      ? `${formatBytes(guardrails.heap_alloc_bytes)} / ${formatBytes(guardrails.go_mem_limit_bytes)}`
      : formatBytes(guardrails.heap_alloc_bytes)
    : "—";

  return (
    <section
      aria-label="核心依赖与实时护栏"
      className="sael-card flex h-full flex-col justify-between gap-5 rounded-2xl p-5"
    >
      <div className="space-y-3.5">
        <div className="flex items-center justify-between gap-2">
          <div>
            <h2 className="text-sm font-semibold text-foreground">
              核心依赖状态
            </h2>
            <p className="text-xs text-muted-foreground">
              实时健康探测与上游连通性
            </p>
          </div>
          {runtime?.classifier_mode && (
            <StatusBadge tone="teal" size="xs" dot={false}>
              {runtime.classifier_mode === "in_process"
                ? "进程内分类器"
                : "CLI 分类器"}
            </StatusBadge>
          )}
        </div>

        {loading && !runtime ? (
          <div className="space-y-2.5">
            {Array.from({ length: 5 }).map((_, i) => (
              <div key={i} className="sael-skeleton h-11 w-full rounded-xl" />
            ))}
          </div>
        ) : (
          <div className="space-y-2">
            {/* 1. PostgreSQL -> /settings?section=storage */}
            <Link
              to="/settings?section=storage"
              className="sael-well group flex flex-col gap-1.5 rounded-xl px-3 py-2.5 text-xs transition-colors hover:border-teal-500/35 hover:bg-accent/60 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
            >
              <div className="flex items-center justify-between gap-2">
                <span className="inline-flex items-center gap-2 font-medium text-foreground">
                  <Database className="size-3.5 text-blue-500" />
                  PostgreSQL
                </span>
                <div className="flex items-center gap-1.5 tabular-nums">
                  {pgLatencyText && (
                    <span className="text-[11px] text-muted-foreground">
                      {pgLatencyText}
                    </span>
                  )}
                  <StatusBadge tone={pgMeta.tone} size="xs">
                    {pgMeta.label}
                  </StatusBadge>
                  <ChevronRight className="size-3.5 shrink-0 text-muted-foreground/50 transition-all group-hover:translate-x-0.5 group-hover:text-foreground" />
                </div>
              </div>
              {deps?.postgres.spooling && (
                <div className="flex items-center justify-between rounded-lg bg-amber-500/12 px-2 py-1 text-[11px] font-medium text-amber-700 dark:text-amber-300">
                  <span>本地暂存降级中</span>
                  <span className="tabular-nums">
                    {formatCount(deps.postgres.spool_lines ?? 0)} 条 ·{" "}
                    {formatBytes(deps.postgres.spool_bytes ?? 0)}
                  </span>
                </div>
              )}
            </Link>

            {/* 2. 主 Redis (intentionally non-clickable: no Redis settings tab) */}
            <div className="sael-well flex items-center justify-between gap-2 rounded-xl px-3 py-2.5 text-xs">
              <span className="inline-flex items-center gap-2 font-medium text-foreground">
                <Server className="size-3.5 text-rose-500" />
                主 Redis
              </span>
              <div className="flex items-center gap-2 tabular-nums">
                {deps?.redis.used_memory_bytes !== undefined &&
                  deps.redis.status === "ok" && (
                    <span className="text-[11px] text-muted-foreground">
                      {formatBytes(deps.redis.used_memory_bytes)}
                    </span>
                  )}
                {redisLatencyText && (
                  <span className="text-[11px] text-muted-foreground">
                    {redisLatencyText}
                  </span>
                )}
                <StatusBadge tone={redisMeta.tone} size="xs">
                  {redisMeta.label}
                </StatusBadge>
              </div>
            </div>

            {/* 3. 审核缓存 -> /settings?section=cache */}
            <Link
              to="/settings?section=cache"
              className="sael-well group flex items-center justify-between gap-2 rounded-xl px-3 py-2.5 text-xs transition-colors hover:border-teal-500/35 hover:bg-accent/60 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
            >
              <span className="inline-flex items-center gap-2 font-medium text-foreground">
                <HardDrive className="size-3.5 text-teal-500" />
                审核缓存
              </span>
              <div className="flex items-center gap-1.5 tabular-nums">
                {deps?.review_cache.status === "ok" && (
                  <span className="text-[11px] text-muted-foreground">
                    {formatCount(deps.review_cache.keys ?? 0)} 条
                    {deps.review_cache.hit_rate !== undefined
                      ? ` · ${formatPercent(
                          deps.review_cache.hit_rate <= 1
                            ? deps.review_cache.hit_rate * 100
                            : deps.review_cache.hit_rate,
                          1,
                        )}`
                      : ""}
                  </span>
                )}
                <StatusBadge tone={cacheMeta.tone} size="xs">
                  {cacheMeta.label}
                </StatusBadge>
                <ChevronRight className="size-3.5 shrink-0 text-muted-foreground/50 transition-all group-hover:translate-x-0.5 group-hover:text-foreground" />
              </div>
            </Link>

            {/* 4. 分类器 -> /settings?section=classifier (+ sibling error link to /events) */}
            <div className="sael-well flex flex-col gap-1.5 rounded-xl px-3 py-2.5 text-xs">
              <Link
                to="/settings?section=classifier"
                className="group -mx-1.5 -my-1 flex items-center justify-between gap-2 rounded-lg px-1.5 py-1 transition-colors hover:bg-accent/60 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
              >
                <span className="inline-flex items-center gap-2 font-medium text-foreground">
                  <Bot className="size-3.5 text-violet-500" />
                  Jev 分类器
                </span>
                <div className="flex items-center gap-1.5 tabular-nums">
                  {classifierLatencyText && (
                    <span className="text-[11px] text-muted-foreground">
                      {classifierLatencyText}
                    </span>
                  )}
                  <StatusBadge
                    tone={classifierMeta.tone}
                    size="xs"
                    pulse={classifierStatus === "error"}
                  >
                    {classifierMeta.label}
                  </StatusBadge>
                  <ChevronRight className="size-3.5 shrink-0 text-muted-foreground/50 transition-all group-hover:translate-x-0.5 group-hover:text-foreground" />
                </div>
              </Link>
              {(classifierStatus === "degraded" ||
                classifierStatus === "error" ||
                lastErrKind) &&
                lastErrKind && (
                  <Link
                    to={`/events?kind=failure&error_kind=${encodeURIComponent(lastErrKind)}`}
                    className="group flex items-center justify-between gap-2 rounded-lg bg-rose-500/10 px-2 py-1 text-[11px] text-rose-700 transition-colors hover:bg-rose-500/18 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none dark:text-rose-300 dark:hover:bg-rose-500/20"
                  >
                    <span className="truncate font-medium">
                      最近故障：{errorNames[lastErrKind] || lastErrKind}
                    </span>
                    <span className="inline-flex shrink-0 items-center gap-1 tabular-nums opacity-85">
                      {lastErrAt && formatRelative(lastErrAt)}
                      <ChevronRight className="size-3 transition-transform group-hover:translate-x-0.5" />
                    </span>
                  </Link>
                )}
            </div>

            {/* 5. 上游网关 -> /settings?section=upstream (with sibling 测速 button outside <Link>) */}
            <div className="sael-well flex flex-col gap-1.5 rounded-xl px-3 py-2.5 text-xs">
              <div className="flex items-center justify-between gap-2">
                <Link
                  to="/settings?section=upstream"
                  className="group -mx-1.5 -my-1 flex min-w-0 flex-1 items-center justify-between gap-2 rounded-lg px-1.5 py-1 transition-colors hover:bg-accent/60 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
                >
                  <span className="inline-flex min-w-0 items-center gap-2 font-medium text-foreground">
                    <Globe className="size-3.5 shrink-0 text-sky-500" />
                    <span className="truncate">上游网关</span>
                  </span>
                  <div className="flex shrink-0 items-center gap-1.5 tabular-nums">
                    {upstreamLatencyText && (
                      <span className="text-[11px] text-muted-foreground">
                        {upstreamLatencyText}
                      </span>
                    )}
                    <StatusBadge tone={upstreamMeta.tone} size="xs">
                      {upstreamMeta.label}
                    </StatusBadge>
                    <ChevronRight className="size-3.5 shrink-0 text-muted-foreground/50 transition-all group-hover:translate-x-0.5 group-hover:text-foreground" />
                  </div>
                </Link>
                <Button
                  type="button"
                  size="xs"
                  variant="outline"
                  disabled={probeMutation.isPending}
                  onClick={() => probeMutation.mutate()}
                  aria-label="探测上游连通性并测速"
                  className="h-6 shrink-0 px-2 text-[11px]"
                >
                  {probeMutation.isPending ? (
                    <Loader2 className="size-3 animate-spin" />
                  ) : (
                    <Zap className="size-3 text-teal-500" />
                  )}
                  测速
                </Button>
              </div>
              {(probeResult?.error || deps?.upstream.error) && (
                <p className="truncate text-[11px] text-rose-600 dark:text-rose-400">
                  {probeResult?.error || deps?.upstream.error}
                </p>
              )}
            </div>
          </div>
        )}
      </div>

      {/* 3 Live Guardrails */}
      <div className="space-y-3 border-t border-border pt-4">
        <div className="flex items-center justify-between gap-2">
          <span className="inline-flex items-center gap-1.5 text-xs font-semibold text-foreground">
            <Activity className="size-3.5 text-teal-500" />
            实时运行护栏
          </span>
          <span className="inline-flex items-center gap-1 rounded-full bg-blue-500/12 px-2 py-0.5 text-[11px] font-semibold tabular-nums text-blue-700 dark:text-blue-300">
            <Radio className="size-3" />
            WebSocket 连接 {formatCount(guardrails?.ws_active_conns ?? 0)}
          </span>
        </div>

        {showGuardrailBars ? (
          <div className="space-y-2.5 text-xs">
            {/* Guardrail 1: 请求体内存占用 */}
            <div className="space-y-1">
              <div className="flex items-center justify-between tabular-nums">
                <span className="text-muted-foreground">请求体内存占用</span>
                <span className="font-medium text-foreground">{bodyText}</span>
              </div>
              <div className="h-1.5 w-full overflow-hidden rounded-full bg-slate-200 dark:bg-slate-800">
                <div
                  className={cn(
                    "h-full rounded-full bg-gradient-to-r transition-all duration-500",
                    guardrailBarTone(bodyPct),
                  )}
                  style={{ width: `${bodyPct}%` }}
                />
              </div>
            </div>

            {/* Guardrail 2: 异步审核并发 */}
            <div className="space-y-1">
              <div className="flex items-center justify-between tabular-nums">
                <span className="text-muted-foreground">异步审核并发</span>
                <span className="font-medium text-foreground">{reviewText}</span>
              </div>
              <div className="h-1.5 w-full overflow-hidden rounded-full bg-slate-200 dark:bg-slate-800">
                <div
                  className={cn(
                    "h-full rounded-full bg-gradient-to-r transition-all duration-500",
                    guardrailBarTone(reviewPct),
                  )}
                  style={{ width: `${reviewPct}%` }}
                />
              </div>
            </div>

            {/* Guardrail 3: 服务内存占用 */}
            <div className="space-y-1">
              <div className="flex items-center justify-between tabular-nums">
                <span className="text-muted-foreground">服务内存占用</span>
                <span className="font-medium text-foreground">{heapText}</span>
              </div>
              <div className="h-1.5 w-full overflow-hidden rounded-full bg-slate-200 dark:bg-slate-800">
                <div
                  className={cn(
                    "h-full rounded-full bg-gradient-to-r transition-all duration-500",
                    guardrailBarTone(heapPct),
                  )}
                  style={{ width: `${heapPct}%` }}
                />
              </div>
            </div>

            {!anyGuardrailHigh && (
              <button
                type="button"
                onClick={() => setGuardrailsExpanded(false)}
                className="text-[11px] font-medium text-muted-foreground transition-colors hover:text-foreground"
              >
                收起详情
              </button>
            )}
          </div>
        ) : (
          <button
            type="button"
            onClick={() => setGuardrailsExpanded(true)}
            aria-expanded={false}
            className="flex w-full items-center justify-between gap-2 rounded-lg px-1 py-1 text-left text-[11px] tabular-nums text-muted-foreground transition-colors hover:bg-accent/60 hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
          >
            <span className="truncate">
              请求体 {bodyText} · 并发 {reviewText} · 内存 {heapText}
            </span>
            <ChevronRight className="size-3.5 shrink-0 opacity-60" />
          </button>
        )}
      </div>
    </section>
  );
}
