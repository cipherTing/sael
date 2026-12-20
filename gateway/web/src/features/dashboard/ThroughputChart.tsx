import { useMemo, useState } from "react";
import { useNavigate } from "react-router";
import { ShieldAlert, TrendingUp } from "lucide-react";
import type { Analytics } from "@/api/types";
import {
  ChartLegend,
  EChart,
  EmptyState,
  timeChartOption,
  type ChartClickEvent,
} from "@/components/shared";
import type { Bucket, Summary } from "@/lib/analytics";
import { formatCount } from "@/lib/format";
import { getChartThemePalette, useTheme } from "@/lib/theme";
import { cn } from "@/lib/utils";
import {
  buildEventsLink,
  resolveFoldedSeries,
  resolveFoldedTotal,
} from "./dashboardUtils";

type ChartMode = "trend" | "risk";

type ThroughputChartProps = {
  analytics?: Analytics;
  buckets: Bucket[];
  summary: Summary;
  searchParams: URLSearchParams;
  loading?: boolean;
};

export function ThroughputChart({
  analytics,
  buckets,
  summary,
  searchParams,
  loading = false,
}: ThroughputChartProps) {
  const navigate = useNavigate();
  const { resolvedTheme } = useTheme();
  const [mode, setMode] = useState<ChartMode>("trend");

  const palette = useMemo(
    () => getChartThemePalette(resolvedTheme),
    [resolvedTheme],
  );

  const foldedSeries = useMemo(
    () => resolveFoldedSeries(analytics, buckets),
    [analytics, buckets],
  );
  const foldedTotal = useMemo(() => resolveFoldedTotal(analytics), [analytics]);

  const trendOption = useMemo(() => {
    if (!buckets.length) return null;
    return timeChartOption(
      buckets,
      [
        {
          name: "放行",
          data: buckets.map((b) => b.clean),
          color: palette.series.teal,
          type: "line",
          area: true,
        },
        {
          name: "命中",
          data: buckets.map((b) => b.hits),
          color: palette.series.amber,
          type: "line",
          area: true,
        },
        {
          name: "拦截",
          data: buckets.map((b) => b.blocked),
          color: palette.series.rose,
          type: "line",
          area: true,
        },
        {
          name: "折叠送审",
          data: foldedSeries,
          color: palette.series.blue,
          type: "line",
          area: false,
        },
      ],
      "count",
      resolvedTheme,
    );
  }, [buckets, foldedSeries, palette, resolvedTheme]);

  const riskOption = useMemo(() => {
    if (!buckets.length) return null;
    return timeChartOption(
      buckets,
      [
        {
          name: "命中",
          data: buckets.map((b) => b.hits),
          color: palette.series.amber,
          type: "line",
          area: true,
        },
        {
          name: "拦截",
          data: buckets.map((b) => b.blocked),
          color: palette.series.rose,
          type: "line",
          area: true,
        },
        {
          name: "折叠送审",
          data: foldedSeries,
          color: palette.series.blue,
          type: "line",
          area: true,
        },
      ],
      "count",
      resolvedTheme,
    );
  }, [buckets, foldedSeries, palette, resolvedTheme]);

  function handleTrendClick(e: ChartClickEvent) {
    const bucket = buckets[e.dataIndex];
    if (!bucket) return;
    const extra: Record<string, string> = {
      start: bucket.start,
      end: bucket.end,
    };
    if (e.seriesName === "拦截") {
      extra.kind = "hit";
      extra.action = "block";
    } else if (e.seriesName === "命中") {
      extra.kind = "hit";
    } else if (e.seriesName === "折叠送审") {
      extra.folded = "true";
    }
    navigate(buildEventsLink(searchParams, analytics, extra));
  }

  const hasTrendData = summary.total > 0 || foldedTotal > 0;
  const hasRiskData = summary.hits > 0 || summary.blocked > 0 || foldedTotal > 0;

  return (
    <section
      aria-label="流量趋势与风险焦点"
      className="sael-card flex h-full flex-col rounded-2xl p-5"
    >
      <div className="flex flex-wrap items-start justify-between gap-3 pb-3">
        <div>
          <h2 className="text-sm font-semibold text-foreground">
            {mode === "trend" ? "吞吐量与处置趋势" : "风险命中与拦截焦点"}
          </h2>
          <p className="text-xs text-muted-foreground">
            {mode === "trend"
              ? "点击任意时间点可下钻至审计记录明细"
              : "独立缩放命中、拦截与折叠送审曲线，突出异常风险尖峰"}
          </p>
        </div>

        <div
          role="tablist"
          aria-label="趋势视图切换"
          className="inline-flex rounded-lg border border-border bg-well p-0.5"
        >
          <button
            type="button"
            role="tab"
            aria-selected={mode === "trend"}
            onClick={() => setMode("trend")}
            className={cn(
              "inline-flex cursor-pointer items-center gap-1.5 rounded-md px-2.5 py-1 text-xs font-medium transition-colors",
              mode === "trend"
                ? "bg-card text-foreground shadow-xs"
                : "text-muted-foreground hover:text-foreground",
            )}
          >
            <TrendingUp className="size-3.5 text-teal-500" />
            流量趋势
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={mode === "risk"}
            onClick={() => setMode("risk")}
            className={cn(
              "inline-flex cursor-pointer items-center gap-1.5 rounded-md px-2.5 py-1 text-xs font-medium transition-colors",
              mode === "risk"
                ? "bg-card text-foreground shadow-xs"
                : "text-muted-foreground hover:text-foreground",
            )}
          >
            <ShieldAlert className="size-3.5 text-rose-500" />
            风险焦点
          </button>
        </div>
      </div>

      {mode === "trend" && hasTrendData && (
        <ChartLegend
          className="pb-2"
          items={[
            {
              name: "放行",
              color: palette.series.teal,
              value: formatCount(summary.clean),
            },
            {
              name: "命中",
              color: palette.series.amber,
              value: formatCount(summary.hits),
            },
            {
              name: "拦截",
              color: palette.series.rose,
              value: formatCount(summary.blocked),
            },
            {
              name: "折叠送审",
              color: palette.series.blue,
              value: formatCount(foldedTotal),
            },
          ]}
        />
      )}

      {mode === "risk" && hasRiskData && (
        <ChartLegend
          className="pb-2"
          items={[
            {
              name: "命中",
              color: palette.series.amber,
              value: formatCount(summary.hits),
            },
            {
              name: "拦截",
              color: palette.series.rose,
              value: formatCount(summary.blocked),
            },
            {
              name: "折叠送审",
              color: palette.series.blue,
              value: formatCount(foldedTotal),
            },
          ]}
        />
      )}

      <div className="flex flex-1 flex-col">
        {loading && !analytics ? (
          <div className="sael-skeleton h-[340px] w-full rounded-xl" />
        ) : mode === "trend" ? (
          hasTrendData && trendOption ? (
            <EChart
              option={trendOption}
              label="请求放行、命中、拦截与折叠送审趋势图"
              height={340}
              onChartClick={handleTrendClick}
            />
          ) : (
            <EmptyState
              compact
              className="my-auto"
              title="当前时段暂无流量数据"
              description="调整时间范围或端点筛选后即可查看实时吞吐量与处置趋势。"
            />
          )
        ) : hasRiskData && riskOption ? (
          <EChart
            option={riskOption}
            label="命中、拦截与折叠送审风险焦点趋势图"
            height={340}
            onChartClick={handleTrendClick}
          />
        ) : (
          <EmptyState
            compact
            className="my-auto"
            title="当前时段暂无风险命中与拦截波动"
            description="所选时间窗口内未产生策略命中、拦截或折叠送审事件。"
          />
        )}
      </div>
    </section>
  );
}
