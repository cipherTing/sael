import { useMemo } from "react";
import { Link, useSearchParams } from "react-router";
import { useQuery } from "@tanstack/react-query";
import type { EChartsOption } from "echarts";
import {
  Activity,
  AlertTriangle,
  ArrowUpRight,
  Gauge,
  KeyRound,
  Layers,
  Power,
  ShieldOff,
  Zap,
} from "lucide-react";
import { getReviewAPIOverview, queryKeys } from "@/api/endpoints";
import type { ReviewAPINamedCount, ReviewAPITrendPoint } from "@/api/types";
import { Button } from "@/components/ui/button";
import {
  ChartLegend,
  EChart,
  verticalAreaGradient,
} from "@/components/shared/EChart";
import { EmptyState } from "@/components/shared/EmptyState";
import { ErrorState } from "@/components/shared/ErrorState";
import { KpiCard } from "@/components/shared/KpiCard";
import { RefreshControl } from "@/components/shared/RefreshControl";
import {
  TimeRangePicker,
  rangeFromQuery,
  rangeQuery,
  requestRange,
  type TimeRangeValue,
} from "@/components/shared/TimeRangePicker";
import {
  formatCount,
  formatDuration,
  formatPercent,
  formatRPM,
  formatTime,
} from "@/lib/format";
import {
  getChartThemePalette,
  useTheme,
  type ChartThemePalette,
} from "@/lib/theme";
import { useAutoRefresh } from "@/lib/useAutoRefresh";
import { cn } from "@/lib/utils";

export type ReviewAPIStatsTabProps = {
  enabled: boolean;
  onEnable?: () => void;
  enabling?: boolean;
};

type TooltipRow = {
  dataIndex: number;
  seriesName: string;
  value: number | null | string;
  color?: string;
};

function escapeHTML(value: unknown): string {
  return String(value).replace(
    /[&<>"']/g,
    (ch) =>
      ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[
        ch
      ]!,
  );
}

function buildTrendAxisLabels(trend: ReviewAPITrendPoint[]): {
  labels: string[];
  fullLabels: string[];
  interval: number;
} {
  const fullLabels = trend.map((p) => formatTime(p.time));
  const sameDay =
    fullLabels.length > 1 &&
    fullLabels[0].slice(0, 10) === fullLabels[fullLabels.length - 1].slice(0, 10);
  const labels = fullLabels.map((lbl) =>
    sameDay ? lbl.slice(11) : lbl.slice(5),
  );
  const maxVisibleTicks = 8;
  const interval =
    trend.length > maxVisibleTicks
      ? Math.max(1, Math.ceil(trend.length / maxVisibleTicks) - 1)
      : 0;
  return { labels, fullLabels, interval };
}

function buildTrafficOption(
  trend: ReviewAPITrendPoint[],
  palette: ChartThemePalette,
): EChartsOption {
  const { labels, fullLabels, interval } = buildTrendAxisLabels(trend);
  const dense = trend.length > 48;

  return {
    animationDuration: 280,
    color: [
      palette.series.teal,
      palette.series.amber,
      palette.series.rose,
      palette.series.violet,
    ],
    grid: {
      top: 16,
      left: 10,
      right: 14,
      bottom: dense ? 48 : 26,
      containLabel: true,
    },
    ...(dense
      ? {
          dataZoom: [
            { type: "inside", throttle: 50 },
            {
              type: "slider",
              height: 16,
              bottom: 4,
              borderColor: palette.axisLine,
              fillerColor: "rgba(20, 184, 166, 0.18)",
              handleStyle: {
                color: palette.series.teal,
                borderColor: palette.series.teal,
              },
              textStyle: { color: palette.textMuted, fontSize: 10 },
            },
          ],
        }
      : {}),
    tooltip: {
      trigger: "axis",
      padding: [10, 14],
      axisPointer: {
        type: "line",
        lineStyle: { color: palette.axisLine, type: "dashed" },
      },
      formatter: ((items: TooltipRow | TooltipRow[]) => {
        const rows = Array.isArray(items) ? items : [items];
        const idx = rows[0]?.dataIndex ?? 0;
        const heading = fullLabels[idx] || "";
        return (
          `<div style="font-weight:600;margin-bottom:8px;font-variant-numeric:tabular-nums">${escapeHTML(heading)}</div>` +
          rows
            .map(
              (row) =>
                `<div style="display:flex;gap:18px;justify-content:space-between;align-items:center;margin-top:4px;font-variant-numeric:tabular-nums">` +
                `<span style="display:inline-flex;align-items:center;gap:6px;color:${palette.textSecondary}">` +
                `<i style="display:inline-block;width:8px;height:8px;border-radius:999px;background:${escapeHTML(row.color)}"></i>` +
                `${escapeHTML(row.seriesName)}</span>` +
                `<b style="color:${palette.textPrimary}">${escapeHTML(
                  typeof row.value === "number"
                    ? `${formatCount(row.value)} 次`
                    : "—",
                )}</b></div>`,
            )
            .join("")
        );
      }) as never,
    },
    xAxis: {
      type: "category",
      data: labels,
      boundaryGap: false,
      axisTick: { show: false },
      axisLine: { lineStyle: { color: palette.axisLine } },
      axisLabel: {
        interval,
        hideOverlap: true,
        color: palette.textMuted,
        fontSize: 11,
        margin: 10,
      },
    },
    yAxis: {
      type: "value",
      min: 0,
      minInterval: 1,
      axisLabel: {
        color: palette.textMuted,
        fontSize: 11,
        formatter: (value: number) => formatCount(value),
      },
      splitLine: { lineStyle: { color: palette.splitLine, type: "dashed" } },
      axisLine: { show: false },
    },
    series: [
      {
        name: "总请求",
        type: "line",
        data: trend.map((p) => p.requests),
        showSymbol: trend.length <= 24,
        symbol: "circle",
        symbolSize: 5,
        smooth: 0.25,
        lineStyle: { width: 2.2 },
        areaStyle: {
          color: verticalAreaGradient(palette.series.teal, palette.isDark),
        },
        emphasis: { focus: "series" },
      },
      {
        name: "命中",
        type: "line",
        data: trend.map((p) => p.hits),
        showSymbol: trend.length <= 24,
        symbol: "circle",
        symbolSize: 5,
        smooth: 0.25,
        lineStyle: { width: 2 },
        emphasis: { focus: "series" },
      },
      {
        name: "拦截",
        type: "line",
        data: trend.map((p) => p.blocked),
        showSymbol: trend.length <= 24,
        symbol: "circle",
        symbolSize: 5,
        smooth: 0.25,
        lineStyle: { width: 2 },
        emphasis: { focus: "series" },
      },
      {
        name: "错误",
        type: "line",
        data: trend.map((p) => p.errors),
        showSymbol: trend.length <= 24,
        symbol: "circle",
        symbolSize: 4,
        smooth: 0.2,
        lineStyle: { width: 1.8, type: "dashed" },
        emphasis: { focus: "series" },
      },
    ],
  };
}

function buildLatencyOption(
  trend: ReviewAPITrendPoint[],
  palette: ChartThemePalette,
): EChartsOption {
  const { labels, fullLabels, interval } = buildTrendAxisLabels(trend);
  const dense = trend.length > 48;

  return {
    animationDuration: 280,
    color: [palette.series.teal, palette.series.blue, palette.series.amber],
    grid: {
      top: 16,
      left: 10,
      right: 14,
      bottom: dense ? 48 : 26,
      containLabel: true,
    },
    ...(dense
      ? {
          dataZoom: [
            { type: "inside", throttle: 50 },
            {
              type: "slider",
              height: 16,
              bottom: 4,
              borderColor: palette.axisLine,
              fillerColor: "rgba(59, 130, 246, 0.18)",
              handleStyle: {
                color: palette.series.blue,
                borderColor: palette.series.blue,
              },
              textStyle: { color: palette.textMuted, fontSize: 10 },
            },
          ],
        }
      : {}),
    tooltip: {
      trigger: "axis",
      padding: [10, 14],
      axisPointer: {
        type: "line",
        lineStyle: { color: palette.axisLine, type: "dashed" },
      },
      formatter: ((items: TooltipRow | TooltipRow[]) => {
        const rows = Array.isArray(items) ? items : [items];
        const idx = rows[0]?.dataIndex ?? 0;
        const heading = fullLabels[idx] || "";
        return (
          `<div style="font-weight:600;margin-bottom:8px;font-variant-numeric:tabular-nums">${escapeHTML(heading)}</div>` +
          rows
            .map(
              (row) =>
                `<div style="display:flex;gap:18px;justify-content:space-between;align-items:center;margin-top:4px;font-variant-numeric:tabular-nums">` +
                `<span style="display:inline-flex;align-items:center;gap:6px;color:${palette.textSecondary}">` +
                `<i style="display:inline-block;width:8px;height:8px;border-radius:999px;background:${escapeHTML(row.color)}"></i>` +
                `${escapeHTML(row.seriesName)}</span>` +
                `<b style="color:${palette.textPrimary}">${escapeHTML(
                  typeof row.value === "number"
                    ? formatDuration(row.value)
                    : "无样本",
                )}</b></div>`,
            )
            .join("")
        );
      }) as never,
    },
    xAxis: {
      type: "category",
      data: labels,
      boundaryGap: false,
      axisTick: { show: false },
      axisLine: { lineStyle: { color: palette.axisLine } },
      axisLabel: {
        interval,
        hideOverlap: true,
        color: palette.textMuted,
        fontSize: 11,
        margin: 10,
      },
    },
    yAxis: {
      type: "value",
      min: 0,
      axisLabel: {
        color: palette.textMuted,
        fontSize: 11,
        formatter: (value: number) => formatDuration(value),
      },
      splitLine: { lineStyle: { color: palette.splitLine, type: "dashed" } },
      axisLine: { show: false },
    },
    series: [
      {
        name: "P50",
        type: "line",
        data: trend.map((p) => (p.requests > 0 || p.p50_ms > 0 ? p.p50_ms : null)),
        showSymbol: trend.length <= 24,
        symbol: "circle",
        symbolSize: 5,
        connectNulls: true,
        smooth: 0.25,
        lineStyle: { width: 2.2 },
        emphasis: { focus: "series" },
      },
      {
        name: "P95",
        type: "line",
        data: trend.map((p) => (p.requests > 0 || p.p95_ms > 0 ? p.p95_ms : null)),
        showSymbol: trend.length <= 24,
        symbol: "circle",
        symbolSize: 5,
        connectNulls: true,
        smooth: 0.25,
        lineStyle: { width: 2.2 },
        areaStyle: {
          color: verticalAreaGradient(palette.series.blue, palette.isDark),
        },
        emphasis: { focus: "series" },
      },
      {
        name: "平均耗时",
        type: "line",
        data: trend.map((p) =>
          p.requests > 0 || p.duration_ms > 0 ? p.duration_ms : null,
        ),
        showSymbol: trend.length <= 24,
        symbol: "circle",
        symbolSize: 4,
        connectNulls: true,
        smooth: 0.25,
        lineStyle: { width: 1.8, type: "dashed" },
        emphasis: { focus: "series" },
      },
    ],
  };
}

function splitRankedName(raw: string): { primary: string; secondary?: string } {
  const sepIdx = raw.indexOf(" · ");
  if (sepIdx === -1) return { primary: raw };
  const primary = raw.slice(0, sepIdx).trim();
  const secondary = raw.slice(sepIdx + 3).trim();
  return primary && secondary ? { primary, secondary } : { primary: raw };
}

function RankedListCard({
  title,
  subtitle,
  icon,
  items,
  emptyTitle,
  emptyDescription,
  barClass,
  loading,
  splitSubtitle = false,
  getItemHref,
  getItemLinkTitle,
}: {
  title: string;
  subtitle: string;
  icon: React.ReactNode;
  items: ReviewAPINamedCount[];
  emptyTitle: string;
  emptyDescription: string;
  barClass: string;
  loading: boolean;
  splitSubtitle?: boolean;
  getItemHref?: (item: ReviewAPINamedCount) => string | undefined;
  getItemLinkTitle?: (item: ReviewAPINamedCount) => string | undefined;
}) {
  const total = items.reduce((sum, item) => sum + item.count, 0);
  const peak = items.reduce((max, item) => Math.max(max, item.count), 0);

  return (
    <section className="sael-card flex flex-col rounded-2xl p-5">
      <div className="mb-4 flex items-start justify-between gap-3">
        <div className="min-w-0 space-y-0.5">
          <h3 className="text-sm font-semibold text-foreground">{title}</h3>
          <p className="text-xs text-muted-foreground">{subtitle}</p>
        </div>
        <span className="inline-flex size-8 shrink-0 items-center justify-center rounded-xl border border-border bg-well text-muted-foreground">
          {icon}
        </span>
      </div>

      {loading ? (
        <div className="space-y-3 py-2" role="status" aria-label={`${title}加载中`}>
          {Array.from({ length: 4 }).map((_, idx) => (
            <div key={idx} className="space-y-1.5">
              <div className="flex justify-between gap-2">
                <div className="sael-skeleton h-4 w-32 rounded" />
                <div className="sael-skeleton h-4 w-14 rounded" />
              </div>
              <div className="sael-skeleton h-2 w-full rounded-full" />
            </div>
          ))}
        </div>
      ) : items.length === 0 ? (
        <EmptyState
          compact
          title={emptyTitle}
          description={emptyDescription}
          className="my-auto py-6"
        />
      ) : (
        <ul className={cn(getItemHref ? "space-y-1.5" : "space-y-3")}>
          {items.slice(0, 8).map((item, idx) => {
            const widthPct = peak > 0 ? Math.max(4, (item.count / peak) * 100) : 0;
            const sharePct = total > 0 ? (item.count / total) * 100 : 0;
            const parts = splitSubtitle
              ? splitRankedName(item.name)
              : { primary: item.name };
            const secondary = parts.secondary || (splitSubtitle ? item.masked : undefined);
            const href = getItemHref?.(item);
            const rowContent = (
              <>
                <div className="flex items-start justify-between gap-2 text-xs">
                  <span className="flex min-w-0 items-start gap-2">
                    <span className="mt-0.5 inline-flex size-5 shrink-0 items-center justify-center rounded-md bg-well font-mono text-[11px] font-semibold tabular-nums text-muted-foreground">
                      {idx + 1}
                    </span>
                    <span className="min-w-0 flex-1">
                      <span
                        className={cn(
                          "block truncate font-medium text-foreground",
                          href && "transition-colors group-hover:text-primary",
                        )}
                        title={item.name}
                      >
                        {parts.primary}
                      </span>
                      {secondary && (
                        <code
                          className="mt-0.5 block truncate font-mono text-[11px] text-muted-foreground"
                          title={secondary}
                        >
                          {secondary}
                        </code>
                      )}
                    </span>
                  </span>
                  <span className="inline-flex shrink-0 items-center gap-1 tabular-nums text-muted-foreground">
                    <span>
                      <strong className="font-semibold text-foreground">
                        {formatCount(item.count)}
                      </strong>{" "}
                      <span className="text-[11px]">
                        ({formatPercent(sharePct, 1)})
                      </span>
                    </span>
                    {href && (
                      <ArrowUpRight
                        aria-hidden
                        className="size-3.5 shrink-0 text-muted-foreground/60 transition-transform group-hover:translate-x-0.5 group-hover:-translate-y-0.5 group-hover:text-primary"
                      />
                    )}
                  </span>
                </div>
                <div className="h-1.5 w-full overflow-hidden rounded-full bg-well">
                  <div
                    className={cn("h-full rounded-full transition-all", barClass)}
                    style={{ width: `${widthPct}%` }}
                  />
                </div>
              </>
            );
            return (
              <li
                key={`${item.id ?? item.key_id ?? item.name}-${idx}`}
                className={href ? undefined : "space-y-1.5"}
              >
                {href ? (
                  <Link
                    to={href}
                    title={getItemLinkTitle?.(item)}
                    className="group -mx-2 block space-y-1.5 rounded-xl px-2 py-1.5 transition-colors hover:bg-well/80 focus-visible:ring-2 focus-visible:ring-primary/40 focus-visible:outline-none"
                  >
                    {rowContent}
                  </Link>
                ) : (
                  rowContent
                )}
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}

export function ReviewAPIStatsTab({
  enabled,
  onEnable,
  enabling = false,
}: ReviewAPIStatsTabProps) {
  const [searchParams, setSearchParams] = useSearchParams();
  const { resolvedTheme } = useTheme();
  const palette = useMemo(
    () => getChartThemePalette(resolvedTheme),
    [resolvedTheme],
  );

  const range = useMemo(() => rangeFromQuery(searchParams), [searchParams]);

  const queryParams = useMemo(() => {
    const resolved = requestRange(searchParams);
    resolved.delete("tab");
    if (
      !resolved.has("start") &&
      !resolved.has("end") &&
      !resolved.has("minutes")
    ) {
      resolved.set("minutes", "1440");
    }
    return resolved;
  }, [searchParams]);

  const queryKeyString = queryParams.toString();

  const overviewQuery = useQuery({
    queryKey: queryKeys.reviewAPIOverview(queryKeyString),
    queryFn: ({ signal }) => getReviewAPIOverview(queryParams, { signal }),
  });

  const refresh = useAutoRefresh({
    onRefresh: () => overviewQuery.refetch(),
    intervalSec: 30,
    enabled,
    storageKey: "sael-review-api-stats-refresh",
  });

  function handleRangeChange(next: TimeRangeValue) {
    setSearchParams(rangeQuery(searchParams, next), { replace: true });
  }

  const data = overviewQuery.data;
  const backendDisabled = data?.enabled === false;
  const loading = overviewQuery.isPending;

  const requests = data?.requests ?? 0;
  const rpm = data?.rpm ?? 0;
  const hits = data?.hits ?? 0;
  const blocked = data?.blocked ?? 0;
  const errors = data?.errors ?? 0;
  const cacheHits = data?.cache_hits ?? 0;
  const p50 = data?.p50_ms ?? 0;
  const p95 = data?.p95_ms ?? 0;
  const trend = data?.trend ?? [];
  const scenes = data?.scenes ?? [];
  const keys = data?.keys ?? [];

  const avgDuration = useMemo(() => {
    let weightedSum = 0;
    let totalReqs = 0;
    for (const point of trend) {
      if (point.requests > 0 && Number.isFinite(point.duration_ms)) {
        weightedSum += point.duration_ms * point.requests;
        totalReqs += point.requests;
      }
    }
    if (totalReqs > 0) return weightedSum / totalReqs;
    const positive = trend.filter((p) => p.duration_ms > 0);
    if (positive.length === 0) return null;
    return (
      positive.reduce((acc, p) => acc + p.duration_ms, 0) / positive.length
    );
  }, [trend]);

  const hasLatencySample =
    requests > 0 || p50 > 0 || p95 > 0 || avgDuration !== null;

  const hasTrendData =
    trend.length > 0 &&
    trend.some(
      (p) => p.requests > 0 || p.hits > 0 || p.blocked > 0 || p.errors > 0,
    );

  const hasLatencyData =
    trend.length > 0 &&
    trend.some(
      (p) => p.requests > 0 || p.p50_ms > 0 || p.p95_ms > 0 || p.duration_ms > 0,
    );

  const hitRate = requests > 0 ? (hits / requests) * 100 : null;
  const blockRate = requests > 0 ? (blocked / requests) * 100 : null;
  const cacheRate = requests > 0 ? (cacheHits / requests) * 100 : null;

  return (
    <div className="space-y-5">
      {/* Toolbar */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2.5">
          <TimeRangePicker value={range} onChange={handleRangeChange} />
          <RefreshControl
            refresh={refresh}
            busy={overviewQuery.isFetching && !overviewQuery.isPending}
          />
        </div>
        <Button
          variant="outline"
          size="sm"
          className="h-9 rounded-lg font-medium"
          asChild
        >
          <Link to="/events?request_source=review_api">
            <span>查看审核 API 审计记录</span>
            <ArrowUpRight className="size-3.5 text-muted-foreground" />
          </Link>
        </Button>
      </div>

      {/* Error state */}
      {overviewQuery.isError ? (
        <ErrorState
          error={overviewQuery.error}
          title="审核 API 统计数据加载失败"
          onRetry={() => void overviewQuery.refetch()}
        />
      ) : backendDisabled ? (
        <section className="sael-card rounded-2xl p-8 text-center">
          <div className="mx-auto flex max-w-md flex-col items-center gap-3">
            <span className="inline-flex size-12 items-center justify-center rounded-2xl border border-border bg-well text-muted-foreground">
              <ShieldOff className="size-5" />
            </span>
            <div className="space-y-1">
              <h2 className="text-base font-semibold text-foreground">
                审核 API 当前已停用
              </h2>
              <p className="text-sm leading-relaxed text-muted-foreground">
                开启右上角审核 API 总开关后，外部服务即可调用{" "}
                <code className="rounded bg-well px-1.5 py-0.5 font-mono text-xs text-foreground">
                  POST /v1/moderations
                </code>
                ，此处将实时汇总调用量、命中拦截趋势与响应延迟。
              </p>
            </div>
            {onEnable && (
              <Button
                type="button"
                size="sm"
                className="mt-1"
                disabled={enabling}
                onClick={onEnable}
              >
                <Power className="size-4" />
                立即启用审核 API
              </Button>
            )}
          </div>
        </section>
      ) : (
        <>
          {!enabled && (
            <div className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-amber-500/30 bg-amber-500/[0.06] px-4 py-3 text-xs text-amber-800 dark:border-amber-400/25 dark:bg-amber-400/[0.08] dark:text-amber-200">
              <div className="flex items-center gap-2">
                <AlertTriangle className="size-4 shrink-0 text-amber-600 dark:text-amber-400" />
                <span>
                  审核 API 总开关当前处于停用状态，外部请求将返回 404，以下为所选窗口内的历史统计数据。
                </span>
              </div>
              {onEnable && (
                <Button
                  type="button"
                  size="xs"
                  variant="outline"
                  disabled={enabling}
                  onClick={onEnable}
                >
                  启用接口
                </Button>
              )}
            </div>
          )}

          {/* 4 KPI Tiles */}
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-4">
            <KpiCard
              label="总请求"
              value={formatCount(requests)}
              subvalue={
                errors > 0
                  ? `实时 ${formatRPM(rpm)} RPM · 错误 ${formatCount(errors)} 次`
                  : `实时 ${formatRPM(rpm)} RPM`
              }
              tone="teal"
              icon={<Activity className="size-4" />}
              loading={loading}
            />
            <KpiCard
              label="命中 / 拦截"
              value={`${formatCount(hits)} / ${formatCount(blocked)}`}
              subvalue={
                requests > 0
                  ? `命中率 ${formatPercent(hitRate, 1)} · 拦截率 ${formatPercent(blockRate, 1)}`
                  : "暂无请求样本"
              }
              tone={blocked > 0 ? "rose" : hits > 0 ? "amber" : "default"}
              icon={<AlertTriangle className="size-4" />}
              loading={loading}
            />
            <KpiCard
              label="缓存命中率"
              value={cacheRate !== null ? formatPercent(cacheRate, 1) : "—"}
              subvalue={`缓存命中 ${formatCount(cacheHits)} 次`}
              tone="blue"
              icon={<Zap className="size-4" />}
              loading={loading}
            />
            <KpiCard
              label="延迟 P50 / P95"
              value={
                hasLatencySample
                  ? `${formatDuration(p50)} / ${formatDuration(p95)}`
                  : "—"
              }
              subvalue={
                avgDuration !== null
                  ? `平均耗时 ${formatDuration(avgDuration)}`
                  : "暂无延迟样本"
              }
              tone="default"
              icon={<Gauge className="size-4" />}
              loading={loading}
            />
          </div>

          {/* Trend & Latency Charts */}
          <div className="grid grid-cols-1 gap-5 xl:grid-cols-2">
            <section className="sael-card flex flex-col rounded-2xl p-5">
              <div className="mb-3 flex flex-wrap items-start justify-between gap-3">
                <div className="space-y-0.5">
                  <h3 className="text-sm font-semibold text-foreground">
                    调用量与风险趋势
                  </h3>
                  <p className="text-xs text-muted-foreground">
                    按时段统计总请求、命中、拦截与错误变化
                  </p>
                </div>
                <ChartLegend
                  items={[
                    { name: "总请求", color: palette.series.teal },
                    { name: "命中", color: palette.series.amber },
                    { name: "拦截", color: palette.series.rose },
                    { name: "错误", color: palette.series.violet },
                  ]}
                />
              </div>

              {loading ? (
                <div
                  className="sael-skeleton h-[260px] w-full rounded-xl"
                  role="status"
                  aria-label="调用趋势图加载中"
                />
              ) : hasTrendData ? (
                <EChart
                  label="审核 API 调用量与风险趋势"
                  height={260}
                  option={(p) => buildTrafficOption(trend, p)}
                />
              ) : (
                <EmptyState
                  compact
                  title="所选时间范围内暂无调用趋势"
                  description="产生 POST /v1/moderations 请求后，此处将绘制总请求、命中、拦截与错误趋势曲线。"
                  className="min-h-[260px]"
                />
              )}
            </section>

            <section className="sael-card flex flex-col rounded-2xl p-5">
              <div className="mb-3 flex flex-wrap items-start justify-between gap-3">
                <div className="space-y-0.5">
                  <h3 className="text-sm font-semibold text-foreground">
                    端到端审核延迟趋势
                  </h3>
                  <p className="text-xs text-muted-foreground">
                    追踪各时段 P50、P95 与平均耗时
                  </p>
                </div>
                <ChartLegend
                  items={[
                    { name: "P50", color: palette.series.teal },
                    { name: "P95", color: palette.series.blue },
                    { name: "平均耗时", color: palette.series.amber },
                  ]}
                />
              </div>

              {loading ? (
                <div
                  className="sael-skeleton h-[260px] w-full rounded-xl"
                  role="status"
                  aria-label="延迟趋势图加载中"
                />
              ) : hasLatencyData ? (
                <EChart
                  label="审核 API 延迟趋势"
                  height={260}
                  option={(p) => buildLatencyOption(trend, p)}
                />
              ) : (
                <EmptyState
                  compact
                  title="暂无延迟趋势数据"
                  description="产生有效审核调用后，此处将绘制 P50、P95 与平均耗时变化曲线。"
                  className="min-h-[260px]"
                />
              )}
            </section>
          </div>

          {/* Breakdown Panels: Top Scenes & Top Keys */}
          <div className="grid grid-cols-1 gap-5 lg:grid-cols-2">
            <RankedListCard
              title="高频触发场景"
              subtitle="按所选窗口内生效命中次数排序"
              icon={<Layers className="size-4" />}
              items={scenes}
              emptyTitle="暂无触发场景"
              emptyDescription="当前窗口内尚未产生命中策略场景的审核请求。"
              barClass="bg-amber-500 dark:bg-amber-400"
              loading={loading}
            />

            <RankedListCard
              title="高频调用密钥"
              subtitle="点击密钥行直达该密钥审计记录"
              icon={<KeyRound className="size-4" />}
              items={keys}
              emptyTitle="暂无密钥调用记录"
              emptyDescription="使用已颁发的审核 API 密钥发起调用后将在此排行。"
              barClass="bg-teal-500 dark:bg-teal-400"
              loading={loading}
              splitSubtitle
              getItemHref={(item) => {
                const keyId = (item.id || item.key_id || "").trim();
                return keyId
                  ? `/events?request_source=review_api&review_api_key_id=${encodeURIComponent(keyId)}`
                  : "/events?request_source=review_api";
              }}
              getItemLinkTitle={(item) => {
                const keyId = (item.id || item.key_id || "").trim();
                return keyId
                  ? `查看密钥「${item.name}」的审核记录`
                  : "查看全部审核 API 记录";
              }}
            />
          </div>
        </>
      )}
    </div>
  );
}
