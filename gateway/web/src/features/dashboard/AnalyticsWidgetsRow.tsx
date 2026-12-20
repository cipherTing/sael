import { useMemo, useState } from "react";
import { useNavigate } from "react-router";
import type { EChartsOption } from "echarts";
import {
  AlertTriangle,
  CheckCircle2,
  Flame,
  KeyRound,
  Layers,
  Network,
  ShieldAlert,
} from "lucide-react";
import type { Analytics, RiskSources } from "@/api/types";
import {
  barGradient,
  EChart,
  EmptyState,
  timeChartOption,
} from "@/components/shared";
import {
  donutOption,
  errorNames,
  sceneStats,
  type Bucket,
} from "@/lib/analytics";
import { formatCount, formatPercent } from "@/lib/format";
import { getChartThemePalette, useTheme } from "@/lib/theme";
import { cn } from "@/lib/utils";
import {
  aggregateErrorSeries,
  aggregateRiskModels,
  buildEventsLink,
  resolveLatencyHistogram,
} from "./dashboardUtils";

type RightTab = "errors" | "risk";
type RiskDim = "keys" | "ips" | "models";

const COMPACT_BUCKET_LABELS: Record<string, string> = {
  "<=50ms": "≤50",
  "≤50ms": "≤50",
  "50-100ms": "50-100",
  "100-200ms": "100-200",
  "200-500ms": "200-500",
  "500ms-1s": "0.5-1s",
  "500-1000ms": "0.5-1s",
  "1-2s": "1-2s",
  "2-5s": "2-5s",
  ">5s": ">5s",
};

function compactBucketLabel(bucket: string): string {
  const key = bucket.replace(/\s+/g, "");
  return COMPACT_BUCKET_LABELS[key] ?? bucket.replace(/ms$/i, "");
}

function escapeHTML(value: unknown): string {
  return String(value).replace(
    /[&<>"']/g,
    (c) =>
      ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[
        c
      ]!,
  );
}

type AnalyticsWidgetsRowProps = {
  analytics?: Analytics;
  buckets: Bucket[];
  riskSources?: RiskSources;
  searchParams: URLSearchParams;
  loading?: boolean;
};

export function AnalyticsWidgetsRow({
  analytics,
  buckets,
  riskSources,
  searchParams,
  loading = false,
}: AnalyticsWidgetsRowProps) {
  const navigate = useNavigate();
  const { resolvedTheme } = useTheme();
  const [rightTab, setRightTab] = useState<RightTab>("risk");
  const [riskDim, setRiskDim] = useState<RiskDim>("keys");

  const palette = useMemo(
    () => getChartThemePalette(resolvedTheme),
    [resolvedTheme],
  );

  // 1. Latency Histogram
  const histogram = useMemo(
    () => resolveLatencyHistogram(analytics),
    [analytics],
  );
  const hasHistogramData = useMemo(
    () => histogram.some((h) => h.count > 0),
    [histogram],
  );

  const histogramOption = useMemo<EChartsOption | null>(() => {
    if (!hasHistogramData) return null;
    const compactLabels = histogram.map((h) => compactBucketLabel(h.bucket));
    return {
      animationDuration: 280,
      grid: { top: 14, left: 6, right: 8, bottom: 36, containLabel: true },
      tooltip: {
        trigger: "axis",
        axisPointer: { type: "shadow" },
        padding: [10, 14],
        formatter: ((
          items:
            | { dataIndex: number; value: number }
            | { dataIndex: number; value: number }[],
        ) => {
          const first = Array.isArray(items) ? items[0] : items;
          const bucket = histogram[first?.dataIndex ?? 0];
          if (!bucket) return "";
          return (
            `<div style="font-weight:600;margin-bottom:4px;font-variant-numeric:tabular-nums">${escapeHTML(bucket.bucket)}</div>` +
            `<div style="font-variant-numeric:tabular-nums;color:${palette.textSecondary}">请求数：<b style="color:${palette.textPrimary}">${escapeHTML(formatCount(bucket.count))} 次</b></div>`
          );
        }) as never,
      },
      xAxis: {
        type: "category",
        data: compactLabels,
        axisTick: { show: false },
        axisLine: { lineStyle: { color: palette.axisLine } },
        axisLabel: {
          color: palette.textMuted,
          fontSize: 10,
          interval: 0,
          hideOverlap: false,
          rotate: 22,
          margin: 8,
        },
      },
      yAxis: {
        type: "value",
        min: 0,
        minInterval: 1,
        axisLine: { show: false },
        axisLabel: { color: palette.textMuted, fontSize: 11 },
        splitLine: { lineStyle: { color: palette.splitLine, type: "dashed" } },
      },
      series: [
        {
          name: "请求数",
          type: "bar",
          data: histogram.map((h) => h.count),
          barMaxWidth: 26,
          itemStyle: {
            color: barGradient(
              palette.series.teal,
              palette.series.blue,
              "vertical",
            ),
            borderRadius: [6, 6, 0, 0],
          },
        },
      ],
    };
  }, [hasHistogramData, histogram, palette]);

  // 2. Scene Donut
  const scenes = useMemo(
    () => (analytics ? sceneStats(analytics) : []),
    [analytics],
  );
  const sceneColors = useMemo(
    () => [
      palette.series.rose,
      palette.series.amber,
      palette.series.teal,
      palette.series.blue,
      palette.series.violet,
      palette.series.sky,
    ],
    [palette.series],
  );
  const sceneParts = useMemo(
    () =>
      scenes.slice(0, 6).map((scene, idx) => ({
        id: scene.id,
        name: scene.name || scene.id,
        value: scene.effective > 0 ? scene.effective : scene.matched,
        blocked: scene.blocked,
        color: sceneColors[idx % sceneColors.length],
      })),
    [scenes, sceneColors],
  );
  const totalSceneHits = useMemo(
    () => sceneParts.reduce((sum, s) => sum + s.value, 0),
    [sceneParts],
  );
  const sceneDonut = useMemo(
    () => (totalSceneHits > 0 ? donutOption(sceneParts, resolvedTheme) : null),
    [sceneParts, resolvedTheme, totalSceneHits],
  );

  // 3. Error Trend + Risk Sources
  const errorData = useMemo(
    () => aggregateErrorSeries(analytics, buckets),
    [analytics, buckets],
  );
  const errorChartOption = useMemo(() => {
    if (!buckets.length || errorData.total === 0) return null;
    return timeChartOption(
      buckets,
      [
        {
          name: "异常次数",
          data: errorData.series,
          color: palette.series.rose,
          type: "bar",
        },
      ],
      "count",
      resolvedTheme,
    );
  }, [buckets, errorData, palette.series.rose, resolvedTheme]);

  const riskModels = useMemo(
    () => aggregateRiskModels(analytics?.traffic ?? [], 6),
    [analytics?.traffic],
  );
  const topKeys = riskSources?.keys ?? [];
  const topIps = riskSources?.ips ?? [];
  const peakKeyCount = topKeys.reduce((m, item) => Math.max(m, item.count), 0);
  const peakIpCount = topIps.reduce((m, item) => Math.max(m, item.count), 0);
  const peakModelHits = riskModels.reduce((m, item) => Math.max(m, item.hits), 0);

  return (
    <div className="grid grid-cols-1 gap-4 md:grid-cols-3">
      {/* Widget 1: Latency Distribution Histogram */}
      <section
        aria-label="审核延迟分布直方图"
        className="sael-card flex flex-col justify-between rounded-2xl p-5"
      >
        <div className="flex items-start justify-between gap-2 pb-2">
          <div>
            <h2 className="text-sm font-semibold text-foreground">
              审核延迟分布
            </h2>
            <p className="text-xs text-muted-foreground">
              分类器响应耗时分布
            </p>
          </div>
        </div>

        <div className="flex flex-1 flex-col justify-center">
          {loading && !analytics ? (
            <div className="sael-skeleton h-[236px] w-full rounded-xl" />
          ) : histogramOption ? (
            <EChart
              option={histogramOption}
              label="审核延迟分布直方图"
              height={236}
            />
          ) : (
            <EmptyState
              compact
              title="暂无延迟分布样本"
              description="当产生有效审核调用后将自动绘制耗时分桶直方图。"
            />
          )}
        </div>
      </section>

      {/* Widget 2: Hit Scene Donut */}
      <section
        aria-label="命中场景分布"
        className="sael-card flex flex-col justify-between rounded-2xl p-5"
      >
        <div className="flex items-start justify-between gap-2 pb-2">
          <div>
            <h2 className="text-sm font-semibold text-foreground">
              命中场景分布
            </h2>
            <p className="text-xs text-muted-foreground">
              点击扇区或场景名下钻审计记录
            </p>
          </div>
        </div>

        <div className="flex flex-1 flex-col justify-start">
          {loading && !analytics ? (
            <div className="sael-skeleton h-[240px] w-full rounded-xl" />
          ) : sceneDonut ? (
            <div className="flex flex-col gap-3">
              <EChart
                option={sceneDonut}
                label="命中场景占比环形图"
                height={165}
                onChartClick={(e) => {
                  const target = sceneParts[e.dataIndex];
                  if (!target) return;
                  navigate(
                    buildEventsLink(searchParams, analytics, {
                      kind: "hit",
                      scene: target.id,
                    }),
                  );
                }}
              />
              <div className="space-y-1">
                {sceneParts.map((part) => {
                  const pct = totalSceneHits
                    ? (part.value / totalSceneHits) * 100
                    : 0;
                  return (
                    <button
                      key={part.id}
                      type="button"
                      onClick={() =>
                        navigate(
                          buildEventsLink(searchParams, analytics, {
                            kind: "hit",
                            scene: part.id,
                          }),
                        )
                      }
                      className="flex w-full cursor-pointer items-center justify-between gap-2 rounded-lg px-2 py-1 text-left text-xs transition-colors hover:bg-accent"
                    >
                      <span className="flex min-w-0 items-center gap-2">
                        <span
                          className="size-2 shrink-0 rounded-full"
                          style={{ backgroundColor: part.color }}
                        />
                        <span
                          className="truncate font-medium text-foreground"
                          title={part.name}
                        >
                          {part.name}
                        </span>
                      </span>
                      <span className="shrink-0 tabular-nums text-muted-foreground">
                        {formatCount(part.value)} ({formatPercent(pct, 1)})
                      </span>
                    </button>
                  );
                })}
              </div>
            </div>
          ) : (
            <EmptyState
              compact
              className="my-auto"
              icon={<ShieldAlert className="size-5 text-emerald-500" />}
              title="当前时段无场景命中"
              description="所有送审流量均未触发风控场景阈值。"
            />
          )}
        </div>
      </section>

      {/* Widget 3: Error Trend & Top Risk Sources */}
      <section
        aria-label="异常趋势与风险来源排行"
        className="sael-card flex flex-col justify-between rounded-2xl p-5"
      >
        <div className="flex flex-wrap items-center justify-between gap-2 pb-3">
          <div
            role="tablist"
            aria-label="异常与风险来源切换"
            className="inline-flex rounded-xl border border-border bg-well p-0.5"
          >
            <button
              type="button"
              role="tab"
              aria-selected={rightTab === "risk"}
              onClick={() => setRightTab("risk")}
              className={cn(
                "inline-flex cursor-pointer items-center gap-1 rounded-lg px-2.5 py-1 text-xs font-medium transition-colors",
                rightTab === "risk"
                  ? "bg-card text-foreground shadow-xs"
                  : "text-muted-foreground hover:text-foreground",
              )}
            >
              <Flame className="size-3.5 text-amber-500" />
              高频风险来源
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={rightTab === "errors"}
              onClick={() => setRightTab("errors")}
              className={cn(
                "inline-flex cursor-pointer items-center gap-1 rounded-lg px-2.5 py-1 text-xs font-medium transition-colors",
                rightTab === "errors"
                  ? "bg-card text-foreground shadow-xs"
                  : "text-muted-foreground hover:text-foreground",
              )}
            >
              <AlertTriangle className="size-3.5 text-rose-500" />
              故障趋势
              {errorData.total > 0 && (
                <span className="rounded-full bg-rose-500/15 px-1.5 text-[10px] font-semibold tabular-nums text-rose-600 dark:text-rose-300">
                  {errorData.total}
                </span>
              )}
            </button>
          </div>

          {rightTab === "risk" && (
            <div className="inline-flex items-center gap-1 text-[11px]">
              {(
                [
                  { id: "keys", label: "凭证", icon: KeyRound },
                  { id: "ips", label: "IP", icon: Network },
                  { id: "models", label: "模型", icon: Layers },
                ] as const
              ).map(({ id, label }) => (
                <button
                  key={id}
                  type="button"
                  onClick={() => setRiskDim(id)}
                  className={cn(
                    "cursor-pointer rounded-md px-2 py-0.5 font-medium transition-colors",
                    riskDim === id
                      ? "bg-primary/15 text-primary"
                      : "text-muted-foreground hover:bg-accent hover:text-foreground",
                  )}
                >
                  {label}
                </button>
              ))}
            </div>
          )}
        </div>

        <div className="flex flex-1 flex-col justify-start">
          {loading && !analytics ? (
            <div className="sael-skeleton h-[210px] w-full rounded-xl" />
          ) : rightTab === "errors" ? (
            errorChartOption ? (
              <div className="space-y-2.5">
                <EChart
                  option={errorChartOption}
                  label="异常与分类器故障趋势图"
                  height={165}
                  onChartClick={(e) => {
                    const b = buckets[e.dataIndex];
                    if (!b) return;
                    navigate(
                      buildEventsLink(searchParams, analytics, {
                        kind: "failure",
                        start: b.start,
                        end: b.end,
                      }),
                    );
                  }}
                />
                <div className="flex flex-wrap gap-1.5">
                  {errorData.byKind.slice(0, 4).map((item) => (
                    <button
                      key={item.kind}
                      type="button"
                      onClick={() =>
                        navigate(
                          buildEventsLink(searchParams, analytics, {
                            kind: "failure",
                            error_kind: item.kind,
                          }),
                        )
                      }
                      className="inline-flex cursor-pointer items-center gap-1 rounded-lg border border-rose-500/25 bg-rose-500/[0.06] px-2 py-0.5 text-[11px] text-rose-700 transition-opacity hover:opacity-85 dark:text-rose-300"
                    >
                      <span>{errorNames[item.kind] || item.kind}</span>
                      <strong className="tabular-nums">{item.count}</strong>
                    </button>
                  ))}
                </div>
              </div>
            ) : (
              <EmptyState
                compact
                className="my-auto"
                icon={<CheckCircle2 className="size-5 text-emerald-500" />}
                title="当前时段零故障"
                description="分类器调用与网关审核链路未发生超时或错误。"
              />
            )
          ) : riskDim === "keys" ? (
            topKeys.length > 0 ? (
              <div className="space-y-2">
                {topKeys.slice(0, 6).map((item, idx) => {
                  const widthPct =
                    peakKeyCount > 0
                      ? Math.max(6, (item.count / peakKeyCount) * 100)
                      : 0;
                  return (
                    <button
                      key={item.credential_id}
                      type="button"
                      onClick={() =>
                        navigate(
                          buildEventsLink(searchParams, analytics, {
                            kind: "hit",
                            credential_id: item.credential_id,
                          }),
                        )
                      }
                      className="sael-well flex w-full cursor-pointer flex-col gap-1.5 rounded-xl px-3 py-2 text-left text-xs transition-colors hover:border-teal-500/40"
                    >
                      <div className="flex w-full items-center justify-between gap-2">
                        <span className="flex min-w-0 items-center gap-2">
                          <span className="w-4 shrink-0 text-[11px] font-bold tabular-nums text-muted-foreground">
                            {idx + 1}
                          </span>
                          <code className="truncate font-mono text-foreground">
                            {item.masked_key || item.credential_id}
                          </code>
                        </span>
                        <span className="shrink-0 rounded-full bg-rose-500/12 px-2 py-0.5 text-[11px] font-semibold tabular-nums text-rose-600 dark:text-rose-300">
                          {formatCount(item.count)} 次
                        </span>
                      </div>
                      <div className="h-1 w-full overflow-hidden rounded-full bg-slate-200/70 dark:bg-slate-800/80">
                        <div
                          className="h-full rounded-full bg-gradient-to-r from-rose-500/85 to-pink-400/75"
                          style={{ width: `${widthPct}%` }}
                        />
                      </div>
                    </button>
                  );
                })}
              </div>
            ) : (
              <EmptyState
                compact
                className="my-auto"
                title="暂无风险凭证记录"
                description="命中规则的 API 凭证将在此按触发频次排行。"
              />
            )
          ) : riskDim === "ips" ? (
            topIps.length > 0 ? (
              <div className="space-y-2">
                {topIps.slice(0, 6).map((item, idx) => {
                  const widthPct =
                    peakIpCount > 0
                      ? Math.max(6, (item.count / peakIpCount) * 100)
                      : 0;
                  return (
                    <button
                      key={item.client_ip}
                      type="button"
                      onClick={() =>
                        navigate(
                          buildEventsLink(searchParams, analytics, {
                            kind: "hit",
                            client_ip: item.client_ip,
                          }),
                        )
                      }
                      className="sael-well flex w-full cursor-pointer flex-col gap-1.5 rounded-xl px-3 py-2 text-left text-xs transition-colors hover:border-teal-500/40"
                    >
                      <div className="flex w-full items-center justify-between gap-2">
                        <span className="flex min-w-0 items-center gap-2">
                          <span className="w-4 shrink-0 text-[11px] font-bold tabular-nums text-muted-foreground">
                            {idx + 1}
                          </span>
                          <code className="truncate font-mono text-foreground">
                            {item.client_ip}
                          </code>
                        </span>
                        <span className="shrink-0 rounded-full bg-amber-500/12 px-2 py-0.5 text-[11px] font-semibold tabular-nums text-amber-700 dark:text-amber-300">
                          {formatCount(item.count)} 次
                        </span>
                      </div>
                      <div className="h-1 w-full overflow-hidden rounded-full bg-slate-200/70 dark:bg-slate-800/80">
                        <div
                          className="h-full rounded-full bg-gradient-to-r from-amber-500/85 to-orange-400/75"
                          style={{ width: `${widthPct}%` }}
                        />
                      </div>
                    </button>
                  );
                })}
              </div>
            ) : (
              <EmptyState
                compact
                className="my-auto"
                title="暂无风险来源 IP"
                description="触发风控策略的客户端 IP 将自动汇总于此。"
              />
            )
          ) : riskModels.length > 0 ? (
            <div className="space-y-2">
              {riskModels.map((item, idx) => {
                const widthPct =
                  peakModelHits > 0
                    ? Math.max(6, (item.hits / peakModelHits) * 100)
                    : 0;
                return (
                  <button
                    key={item.model}
                    type="button"
                    onClick={() =>
                      item.model !== "未指定模型" &&
                      navigate(
                        buildEventsLink(searchParams, analytics, {
                          kind: "hit",
                          model: item.model,
                        }),
                      )
                    }
                    className="sael-well flex w-full cursor-pointer flex-col gap-1.5 rounded-xl px-3 py-2 text-left text-xs transition-colors hover:border-teal-500/40"
                  >
                    <div className="flex w-full items-center justify-between gap-2">
                      <span className="flex min-w-0 items-center gap-2">
                        <span className="w-4 shrink-0 text-[11px] font-bold tabular-nums text-muted-foreground">
                          {idx + 1}
                        </span>
                        <span className="truncate font-medium text-foreground">
                          {item.model}
                        </span>
                      </span>
                      <span className="shrink-0 tabular-nums text-muted-foreground">
                        命中 {formatCount(item.hits)} ·{" "}
                        <strong className="text-rose-600 dark:text-rose-400">
                          拦 {formatCount(item.blocked)}
                        </strong>
                      </span>
                    </div>
                    <div className="h-1 w-full overflow-hidden rounded-full bg-slate-200/70 dark:bg-slate-800/80">
                      <div
                        className="h-full rounded-full bg-gradient-to-r from-teal-500/85 to-blue-500/75"
                        style={{ width: `${widthPct}%` }}
                      />
                    </div>
                  </button>
                );
              })}
            </div>
          ) : (
            <EmptyState
              compact
              className="my-auto"
              title="暂无风险模型记录"
              description="当前时段未统计到触发风控的模型请求。"
            />
          )}
        </div>
      </section>
    </div>
  );
}
