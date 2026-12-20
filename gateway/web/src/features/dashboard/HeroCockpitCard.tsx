import { useState } from "react";
import { Link } from "react-router";
import {
  Activity,
  Clock,
  Gauge,
  Scissors,
  ShieldAlert,
  ShieldCheck,
} from "lucide-react";
import type { Analytics, RuntimeStatus } from "@/api/types";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import {
  RefreshControl,
  TimeRangePicker,
  type TimeRangeValue,
} from "@/components/shared";
import { endpoints, type Summary } from "@/lib/analytics";
import {
  formatClock,
  formatCompactCount,
  formatCount,
  formatDuration,
  formatPercent,
  formatRPM,
} from "@/lib/format";
import type { UseAutoRefreshResult } from "@/lib/useAutoRefresh";
import { cn } from "@/lib/utils";
import { HealthScoreRing } from "./HealthScoreRing";
import {
  buildEventsLink,
  computeTotalDelta,
  resolveFoldedTotal,
  resolveHealthScore,
  resolveLatencyPercentiles,
  resolveRealtimeRPM,
} from "./dashboardUtils";

type RpmWindow = "1m" | "5m" | "15m";

type HeroCockpitCardProps = {
  analytics?: Analytics;
  summary: Summary;
  runtime?: RuntimeStatus;
  range: TimeRangeValue;
  endpoint: string;
  model: string;
  modelOptions: string[];
  searchParams: URLSearchParams;
  refresh: UseAutoRefreshResult;
  isFetching: boolean;
  isLoading: boolean;
  onRangeChange: (next: TimeRangeValue) => void;
  onEndpointChange: (next: string) => void;
  onModelChange: (next: string) => void;
};

function slaTone(sla: number | null) {
  if (sla === null) return { bar: "from-slate-400 to-slate-500", text: "text-foreground" };
  if (sla >= 99.5) return { bar: "from-emerald-500 to-teal-400", text: "text-emerald-600 dark:text-emerald-400" };
  if (sla >= 97) return { bar: "from-amber-500 to-orange-400", text: "text-amber-600 dark:text-amber-400" };
  return { bar: "from-rose-500 to-pink-500", text: "text-rose-600 dark:text-rose-400" };
}

export function HeroCockpitCard({
  analytics,
  summary,
  runtime,
  range,
  endpoint,
  model,
  modelOptions,
  searchParams,
  refresh,
  isFetching,
  isLoading,
  onRangeChange,
  onEndpointChange,
  onModelChange,
}: HeroCockpitCardProps) {
  const [rpmWindow, setRpmWindow] = useState<RpmWindow>("1m");

  const healthScore = resolveHealthScore(runtime);
  const realtime = resolveRealtimeRPM(analytics, summary.total);
  const activeRpm =
    rpmWindow === "1m"
      ? realtime.rpm_1m
      : rpmWindow === "5m"
        ? realtime.rpm_5m
        : realtime.rpm_15m;

  const foldedTotal = resolveFoldedTotal(analytics);
  const totalDelta = computeTotalDelta(summary.total, analytics?.previous_total);
  const slaPercent =
    summary.failureRate !== null ? Math.max(0, 100 - summary.failureRate) : null;
  const slaStyle = slaTone(slaPercent);
  const latency = resolveLatencyPercentiles(analytics, summary.total);

  const totalEventsHref = buildEventsLink(searchParams, analytics);
  const foldedEventsHref = buildEventsLink(searchParams, analytics, {
    folded: "true",
  });
  const failureEventsHref = buildEventsLink(searchParams, analytics, {
    kind: "failure",
  });
  const hitEventsHref = buildEventsLink(searchParams, analytics, {
    kind: "hit",
  });

  return (
    <section
      aria-label="运维总览指挥舱"
      className="sael-hero-surface relative overflow-hidden rounded-3xl p-5 ring-1 ring-slate-900/5 sm:p-6 dark:ring-slate-700/60"
    >
      {/* Subtle top luminous telemetry hairline */}
      <span
        aria-hidden="true"
        className="pointer-events-none absolute inset-x-0 top-0 h-[2px] bg-gradient-to-r from-teal-400/80 via-blue-500/70 to-transparent"
      />

      {/* Cockpit Toolbar */}
      <div className="flex flex-col gap-3.5 pb-5 xl:flex-row xl:items-center xl:justify-between">
        <div className="flex items-center gap-2.5">
          <span className="inline-flex size-9 shrink-0 items-center justify-center rounded-xl bg-teal-500/12 text-teal-600 ring-1 ring-teal-500/25 dark:bg-teal-400/12 dark:text-teal-300 dark:ring-teal-400/25">
            <Activity className="size-4.5" />
          </span>
          <div className="min-w-0">
            <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
              <h1 className="text-lg font-bold tracking-tight whitespace-nowrap text-foreground sm:text-xl">
                安全监控总览
              </h1>
              {refresh.lastUpdated && (
                <span className="inline-flex items-center gap-1 text-xs whitespace-nowrap tabular-nums text-muted-foreground">
                  <Clock className="size-3 shrink-0" />
                  更新于 {formatClock(refresh.lastUpdated)}
                </span>
              )}
            </div>
          </div>
        </div>

        {/* Single unified toolbar controls — zero duplication */}
        <div className="flex flex-wrap items-center gap-2">
          <TimeRangePicker value={range} onChange={onRangeChange} />

          <Select
            value={endpoint || "__all__"}
            onValueChange={(val) =>
              onEndpointChange(val === "__all__" ? "" : val)
            }
          >
            <SelectTrigger
              aria-label="筛选接口端点"
              className="h-9 min-w-[132px] text-xs"
            >
              <SelectValue placeholder="全部端点" />
            </SelectTrigger>
            <SelectContent position="popper">
              <SelectItem value="__all__">全部端点</SelectItem>
              {endpoints.map((ep) => (
                <SelectItem key={ep.id} value={ep.id}>
                  {ep.provider} · {ep.short}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>

          <Select
            value={model || "__all__"}
            onValueChange={(val) => onModelChange(val === "__all__" ? "" : val)}
          >
            <SelectTrigger
              aria-label="筛选模型"
              className="h-9 min-w-[136px] max-w-[200px] text-xs"
            >
              <SelectValue placeholder="全部模型" />
            </SelectTrigger>
            <SelectContent position="popper">
              <SelectItem value="__all__">全部模型</SelectItem>
              {modelOptions.map((item) => (
                <SelectItem key={item} value={item}>
                  {item}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>

          <RefreshControl refresh={refresh} busy={isFetching} />
        </div>
      </div>

      {/* 12-Col Hero Body */}
      <div className="grid grid-cols-1 gap-4 lg:grid-cols-12">
        {/* Left 5 Cols: Health Score Ring + Live Pulse Telemetry + Full-Width Mini-Stats Strip */}
        <div className="sael-well flex flex-col justify-between gap-4 rounded-2xl p-4 ring-1 ring-slate-900/5 sm:p-5 lg:col-span-5 dark:ring-slate-700/50">
          <div className="flex flex-col items-center gap-4 sm:flex-row sm:items-center">
            <div className="flex shrink-0 justify-center">
              <HealthScoreRing
                score={healthScore}
                diagnosis={runtime?.diagnosis}
                loading={!runtime && isLoading}
              />
            </div>

            <div className="w-full min-w-0 flex-1 space-y-2.5 border-t border-border pt-3.5 sm:border-t-0 sm:border-l sm:pt-0 sm:pl-5">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="inline-flex items-center gap-2 text-xs font-medium whitespace-nowrap text-muted-foreground">
                  <span className="relative flex size-2 shrink-0">
                    <span className="sael-pulse-ring absolute inline-flex size-full rounded-full bg-blue-500" />
                    <span className="relative inline-flex size-2 rounded-full bg-blue-500" />
                  </span>
                  <span>实时请求速率</span>
                </div>

                {/* [1m | 5m | 15m] pill toggle */}
                <div
                  role="group"
                  aria-label="实时 RPM 统计窗口"
                  className="inline-flex rounded-lg border border-border bg-card p-0.5"
                >
                  {(["1m", "5m", "15m"] as const).map((win) => (
                    <button
                      key={win}
                      type="button"
                      aria-pressed={rpmWindow === win}
                      onClick={() => setRpmWindow(win)}
                      className={cn(
                        "cursor-pointer rounded-md px-2 py-0.5 text-[11px] font-semibold tabular-nums transition-colors",
                        rpmWindow === win
                          ? "bg-primary text-primary-foreground shadow-xs"
                          : "text-muted-foreground hover:text-foreground",
                      )}
                    >
                      {win}
                    </button>
                  ))}
                </div>
              </div>

              {isLoading && !analytics ? (
                <div className="sael-skeleton h-9 w-32 rounded-lg" />
              ) : (
                <div className="flex items-baseline gap-2">
                  <span className="text-3xl font-bold tracking-tight tabular-nums text-foreground sm:text-4xl">
                    {formatRPM(activeRpm)}
                  </span>
                  <span className="text-xs font-semibold tracking-wider text-blue-600 uppercase dark:text-blue-400">
                    RPM
                  </span>
                </div>
              )}

              <p className="text-[11px] text-muted-foreground">
                近{" "}
                {rpmWindow === "1m"
                  ? "1 分钟"
                  : rpmWindow === "5m"
                    ? "5 分钟"
                    : "15 分钟"}
                实时请求速率
              </p>
            </div>
          </div>

          <div className="flex items-center justify-between rounded-xl border border-border bg-card/85 px-3.5 py-2 text-xs">
            <span className="text-[11px] whitespace-nowrap text-muted-foreground">
              峰值 RPM
            </span>
            <span className="font-semibold whitespace-nowrap tabular-nums text-foreground">
              {formatRPM(realtime.peak_rpm)}
            </span>
          </div>
        </div>

        {/* Right 7 Cols: 4 High-Contrast KPI Cards */}
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:col-span-7">
          {/* KPI 1: 请求与审核总量 */}
          <article className="sael-well relative flex flex-col justify-between overflow-hidden rounded-2xl p-4 ring-1 ring-slate-900/5 transition-colors hover:border-teal-500/35 dark:ring-slate-700/50">
            <div className="flex items-center justify-between gap-2">
              <span className="inline-flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
                <Activity className="size-3.5 text-teal-500" />
                请求与审核总量
              </span>
              <Link
                to={totalEventsHref}
                className="inline-flex items-center gap-0.5 text-[11px] font-medium text-primary hover:underline"
              >
                详情 →
              </Link>
            </div>

            <div className="mt-2.5 flex items-baseline justify-between gap-2">
              {isLoading && !analytics ? (
                <div className="sael-skeleton h-8 w-24 rounded-lg" />
              ) : (
                <div className="text-2xl font-bold tracking-tight tabular-nums text-foreground sm:text-[1.75rem]">
                  {formatCompactCount(summary.total)}
                </div>
              )}
              {totalDelta && !isLoading && (
                <span className="rounded-full bg-slate-500/12 px-2 py-0.5 text-[11px] font-semibold tabular-nums text-slate-600 dark:text-slate-300">
                  环比 {totalDelta.value}
                </span>
              )}
            </div>

            <div className="mt-3 flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
              <span className="tabular-nums">
                洁净放行{" "}
                <strong className="font-semibold text-foreground">
                  {formatCount(summary.clean)}
                </strong>
              </span>
              <Link
                to={foldedEventsHref}
                className={cn(
                  "inline-flex items-center gap-1 rounded-full px-2 py-0.5 text-[11px] font-semibold tabular-nums ring-1 transition-opacity hover:opacity-85",
                  foldedTotal > 0
                    ? "bg-amber-500/12 text-amber-700 ring-amber-500/25 dark:text-amber-300 dark:ring-amber-400/25"
                    : "bg-slate-500/10 text-muted-foreground ring-border",
                )}
              >
                <Scissors className="size-3" />
                首尾折叠 {formatCount(foldedTotal)}
              </Link>
            </div>
          </article>

          {/* KPI 2: 审核可用率 */}
          <article className="sael-well relative flex flex-col justify-between overflow-hidden rounded-2xl p-4 ring-1 ring-slate-900/5 transition-colors hover:border-emerald-500/35 dark:ring-slate-700/50">
            <div className="flex items-center justify-between gap-2">
              <span className="inline-flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
                <ShieldCheck className="size-3.5 text-emerald-500" />
                审核可用率
              </span>
              <Link
                to={failureEventsHref}
                className="inline-flex items-center gap-0.5 text-[11px] font-medium text-primary hover:underline"
              >
                详情 →
              </Link>
            </div>

            <div className="mt-2.5 flex items-baseline justify-between gap-2">
              {isLoading && !analytics ? (
                <div className="sael-skeleton h-8 w-24 rounded-lg" />
              ) : (
                <div
                  className={cn(
                    "text-2xl font-bold tracking-tight tabular-nums sm:text-[1.75rem]",
                    slaStyle.text,
                  )}
                >
                  {slaPercent !== null ? formatPercent(slaPercent, 2) : "—"}
                </div>
              )}
              <span className="text-xs tabular-nums text-muted-foreground">
                分类失败{" "}
                <strong
                  className={cn(
                    "font-semibold",
                    summary.failures > 0
                      ? "text-rose-600 dark:text-rose-400"
                      : "text-foreground",
                  )}
                >
                  {formatCount(summary.failures)}
                </strong>
              </span>
            </div>

            <div className="mt-3 space-y-1.5">
              <div className="h-1.5 w-full overflow-hidden rounded-full bg-slate-200 dark:bg-slate-800">
                <div
                  className={cn(
                    "h-full rounded-full bg-gradient-to-r transition-all duration-500",
                    slaStyle.bar,
                  )}
                  style={{
                    width: `${slaPercent !== null ? Math.min(100, Math.max(0, slaPercent)) : 0}%`,
                  }}
                />
              </div>
              <div className="flex items-center justify-between text-[11px] tabular-nums text-muted-foreground">
                <span>已送审 {formatCount(summary.checked)}</span>
                <span>调用 {formatCount(summary.classifierCalls)}</span>
              </div>
            </div>
          </article>

          {/* KPI 3: 风控拦截 */}
          <article className="sael-well relative flex flex-col justify-between overflow-hidden rounded-2xl p-4 ring-1 ring-slate-900/5 transition-colors hover:border-rose-500/35 dark:ring-slate-700/50">
            <div className="flex items-center justify-between gap-2">
              <span className="inline-flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
                <ShieldAlert className="size-3.5 text-rose-500" />
                风控拦截
              </span>
              <Link
                to={hitEventsHref}
                className="inline-flex items-center gap-0.5 text-[11px] font-medium text-primary hover:underline"
              >
                详情 →
              </Link>
            </div>

            <div className="mt-2.5 flex items-baseline gap-2 tabular-nums">
              {isLoading && !analytics ? (
                <div className="sael-skeleton h-8 w-24 rounded-lg" />
              ) : (
                <>
                  <span className="text-2xl font-bold tracking-tight text-foreground sm:text-[1.75rem]">
                    {formatCount(summary.blocked)}
                  </span>
                  <span className="text-xs text-muted-foreground">次拦截</span>
                </>
              )}
            </div>

            <div className="mt-3 flex items-center justify-between text-xs tabular-nums text-muted-foreground">
              <span>
                策略命中{" "}
                <strong className="font-semibold text-foreground">
                  {formatCount(summary.hits)}
                </strong>
              </span>
            </div>
          </article>

          {/* KPI 4: 审核延迟分位 */}
          <article className="sael-well relative flex flex-col justify-between overflow-hidden rounded-2xl p-4 ring-1 ring-slate-900/5 transition-colors hover:border-blue-500/35 dark:ring-slate-700/50">
            <div className="flex items-center justify-between gap-2">
              <span className="inline-flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
                <Gauge className="size-3.5 text-blue-500" />
                审核延迟 P95
              </span>
              <Link
                to={totalEventsHref}
                className="inline-flex items-center gap-0.5 text-[11px] font-medium text-primary hover:underline"
              >
                详情 →
              </Link>
            </div>

            <div className="mt-2.5">
              {isLoading && !analytics ? (
                <div className="sael-skeleton h-8 w-24 rounded-lg" />
              ) : (
                <div className="text-2xl font-bold tracking-tight tabular-nums text-foreground sm:text-[1.75rem]">
                  {formatDuration(latency.p95)}
                </div>
              )}
            </div>

            <div className="mt-3 flex flex-wrap items-center gap-1.5 text-[11px] tabular-nums">
              <span className="rounded-lg border border-border bg-card px-2 py-0.5 text-muted-foreground">
                P50{" "}
                <strong className="font-semibold text-foreground">
                  {formatDuration(latency.p50)}
                </strong>
              </span>
              <span className="rounded-lg border border-border bg-card px-2 py-0.5 text-muted-foreground">
                平均{" "}
                <strong className="font-semibold text-foreground">
                  {formatDuration(latency.avg)}
                </strong>
              </span>
              <span className="rounded-lg border border-border bg-card px-2 py-0.5 text-muted-foreground">
                P99{" "}
                <strong className="font-semibold text-foreground">
                  {formatDuration(latency.p99)}
                </strong>
              </span>
            </div>
          </article>
        </div>
      </div>
    </section>
  );
}
