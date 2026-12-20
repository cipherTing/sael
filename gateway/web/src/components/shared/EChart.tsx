import { useEffect, useMemo, useRef, useState } from "react";
import * as echarts from "echarts/core";
import { BarChart, LineChart, PieChart } from "echarts/charts";
import {
  AxisPointerComponent,
  DataZoomComponent,
  GridComponent,
  LegendComponent,
  MarkLineComponent,
  TitleComponent,
  TooltipComponent,
} from "echarts/components";
import { SVGRenderer } from "echarts/renderers";
import type { EChartsOption, TooltipComponentOption } from "echarts";
import { cn } from "@/lib/utils";
import {
  getChartThemePalette,
  useTheme,
  type ChartThemePalette,
  type ResolvedTheme,
} from "@/lib/theme";
import {
  count,
  duration,
  fullDate,
  percent,
  rpm,
  type Bucket,
} from "@/lib/analytics";
import { placeTooltip } from "./tooltipPosition";

// Strictly tree-shaken ECharts registration: NO HeatmapChart or VisualMapComponent.
echarts.use([
  BarChart,
  LineChart,
  PieChart,
  GridComponent,
  AxisPointerComponent,
  TitleComponent,
  TooltipComponent,
  LegendComponent,
  DataZoomComponent,
  MarkLineComponent,
  SVGRenderer,
]);

export type ChartClickEvent = {
  dataIndex: number;
  seriesName: string;
  name: string;
  value?: unknown;
};

export type EChartProps = {
  /** Static ECharts option or theme-reactive option builder. */
  option: EChartsOption | ((palette: ChartThemePalette) => EChartsOption);
  /** Accessible chart label for screen readers. */
  label: string;
  /** Chart height in pixels. Default: 260. */
  height?: number;
  /** Optional click handler for bar/line/pie drill-down. */
  onChartClick?: (event: ChartClickEvent) => void;
  /** Optional extra container class. */
  className?: string;
};

export function EChart({
  option,
  label,
  height = 260,
  onChartClick,
  className,
}: EChartProps) {
  const { resolvedTheme } = useTheme();
  const palette = useMemo(
    () => getChartThemePalette(resolvedTheme),
    [resolvedTheme],
  );

  const viewportRef = useRef<HTMLDivElement>(null);
  const hostRef = useRef<HTMLDivElement>(null);
  const instanceRef = useRef<echarts.ECharts | null>(null);
  const clickRef = useRef(onChartClick);
  clickRef.current = onChartClick;

  const [width, setWidth] = useState(0);

  // Measure container width once and observe resizes smoothly without re-initializing.
  useEffect(() => {
    const el = viewportRef.current;
    if (!el) return;
    const measure = () => {
      const next = Math.floor(el.getBoundingClientRect().width);
      setWidth((prev) => (prev === next ? prev : next));
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    return () => observer.disconnect();
  }, []);

  // Initialize ECharts instance once when width becomes positive; dispose on unmount only.
  useEffect(() => {
    const host = hostRef.current;
    if (!host || width <= 0) return;
    if (!instanceRef.current) {
      const instance = echarts.init(host, undefined, {
        renderer: "svg",
        width,
        height,
      });
      instance.on("click", (params) => {
        clickRef.current?.({
          dataIndex: params.dataIndex,
          seriesName: params.seriesName || "",
          name: params.name || "",
          value: params.value,
        });
      });
      instanceRef.current = instance;
    } else {
      instanceRef.current.resize({ width, height });
    }
  }, [width, height]);

  useEffect(() => {
    return () => {
      instanceRef.current?.dispose();
      instanceRef.current = null;
    };
  }, []);

  const resolvedOption = useMemo(
    () => (typeof option === "function" ? option(palette) : option),
    [option, palette],
  );

  // Apply option updates reactively when data or resolvedTheme changes.
  useEffect(() => {
    const chart = instanceRef.current;
    const host = hostRef.current;
    if (!chart || !host || width <= 0) return;

    const enhanceTooltip = (
      tip: TooltipComponentOption,
    ): TooltipComponentOption => ({
      backgroundColor: palette.tooltipBg,
      borderColor: palette.tooltipBorder,
      textStyle: { color: palette.tooltipText, fontSize: 12 },
      ...tip,
      confine: false,
      appendTo: "body",
      extraCssText: `${tip.extraCssText || ""};max-width:${Math.max(0, document.documentElement.clientWidth - 24)}px;white-space:normal;overflow-wrap:anywhere;box-sizing:border-box;border-radius:12px;backdrop-filter:blur(12px);-webkit-backdrop-filter:blur(12px);box-shadow:${palette.isDark ? "0 14px 36px rgba(2,6,23,0.48)" : "0 10px 28px rgba(15,23,42,0.12)"};z-index:1000`,
      position: (point, _params, _element, _rect, size) =>
        placeTooltip(
          host.getBoundingClientRect(),
          point,
          size.contentSize,
          [
            document.documentElement.clientWidth,
            document.documentElement.clientHeight,
          ],
        ),
    });

    const mergedTooltip = Array.isArray(resolvedOption.tooltip)
      ? resolvedOption.tooltip.map(enhanceTooltip)
      : resolvedOption.tooltip
        ? enhanceTooltip(resolvedOption.tooltip)
        : undefined;

    chart.setOption(
      {
        backgroundColor: "transparent",
        textStyle: {
          fontFamily:
            'Inter, -apple-system, BlinkMacSystemFont, "PingFang SC", "Segoe UI", sans-serif',
          color: palette.textSecondary,
        },
        ...resolvedOption,
        tooltip: mergedTooltip,
      },
      { notMerge: true, lazyUpdate: true },
    );
  }, [resolvedOption, palette, width, height]);

  return (
    <div
      ref={viewportRef}
      className={cn("relative w-full overflow-hidden", className)}
      role="img"
      aria-label={label}
    >
      <div ref={hostRef} style={{ width: "100%", height }} />
    </div>
  );
}

export function hexToRgba(hex: string, alpha: number): string {
  const clean = hex.replace("#", "").trim();
  if (clean.length === 6) {
    const r = Number.parseInt(clean.slice(0, 2), 16);
    const g = Number.parseInt(clean.slice(2, 4), 16);
    const b = Number.parseInt(clean.slice(4, 6), 16);
    if (Number.isFinite(r) && Number.isFinite(g) && Number.isFinite(b)) {
      return `rgba(${r}, ${g}, ${b}, ${alpha})`;
    }
  }
  return hex;
}

export function verticalAreaGradient(color: string, isDark: boolean) {
  return {
    type: "linear" as const,
    x: 0,
    y: 0,
    x2: 0,
    y2: 1,
    colorStops: [
      { offset: 0, color: hexToRgba(color, isDark ? 0.32 : 0.24) },
      { offset: 0.72, color: hexToRgba(color, isDark ? 0.08 : 0.05) },
      { offset: 1, color: hexToRgba(color, 0.01) },
    ],
  };
}

export function barGradient(
  fromColor: string,
  toColor: string,
  direction: "vertical" | "horizontal" = "vertical",
) {
  return {
    type: "linear" as const,
    x: 0,
    y: 0,
    x2: direction === "horizontal" ? 1 : 0,
    y2: direction === "vertical" ? 1 : 0,
    colorStops: [
      { offset: 0, color: fromColor },
      { offset: 1, color: toColor },
    ],
  };
}

const escapeHTML = (text: unknown) =>
  String(text).replace(
    /[&<>"']/g,
    (c) =>
      ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[
        c
      ]!,
  );

type TooltipItem = {
  axisValue?: string;
  dataIndex: number;
  seriesName: string;
  value: number | null | string;
  color?: string;
};

export type TimeSeriesInput = {
  name: string;
  data: (number | null)[];
  color: string;
  type?: "bar" | "line";
  stack?: string;
  area?: boolean;
};

/**
 * Builds a responsive, theme-aware time-series ECharts option.
 * Caps x-axis label density automatically so dense ranges never balloon SVG width.
 */
export function timeChartOption(
  buckets: Bucket[],
  series: TimeSeriesInput[],
  unit: "count" | "percent" | "ms" | "rpm" = "count",
  resolvedTheme: ResolvedTheme = "dark",
): EChartsOption {
  const palette = getChartThemePalette(resolvedTheme);
  const largestValue = Math.max(
    0,
    ...series.flatMap((s) => s.data.map((value) => value ?? 0)),
  );
  const dense = buckets.length > 48;

  const formatValue = (value: number | null | string) =>
    typeof value !== "number" || !Number.isFinite(value)
      ? "无样本"
      : unit === "percent"
        ? percent(value)
        : unit === "rpm"
          ? `${rpm(value)} RPM`
          : unit === "ms"
            ? duration(value)
            : `${count(value)} 次`;

  // Compute compact x-axis labels while keeping full dates in tooltip.
  const sameDay =
    buckets.length > 1 &&
    buckets[0].label.slice(0, 10) ===
      buckets[buckets.length - 1].label.slice(0, 10);
  const axisLabels = buckets.map((b) =>
    sameDay ? b.label.slice(11) : b.label.slice(5),
  );

  // Cap visible axis ticks to at most ~10 cleanly spaced ticks.
  const maxVisibleTicks = 10;
  const labelInterval =
    buckets.length > maxVisibleTicks
      ? Math.max(1, Math.ceil(buckets.length / maxVisibleTicks) - 1)
      : 0;

  return {
    animationDuration: 280,
    color: series.map((s) => s.color),
    grid: {
      top: 16,
      left: 12,
      right: 16,
      bottom: dense ? 50 : 28,
      containLabel: true,
    },
    ...(dense
      ? {
          dataZoom: [
            {
              type: "inside",
              throttle: 50,
            },
            {
              type: "slider",
              height: 16,
              bottom: 6,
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
        type: series.some((s) => s.type === "bar") ? "shadow" : "line",
        lineStyle: { color: palette.axisLine, type: "dashed" },
        shadowStyle: {
          color: palette.isDark
            ? "rgba(148, 163, 184, 0.08)"
            : "rgba(15, 23, 42, 0.04)",
        },
      },
      formatter: ((items: TooltipItem | TooltipItem[]) => {
        const rows = Array.isArray(items) ? items : [items];
        const b = buckets[rows[0]?.dataIndex];
        if (!b) return "";
        const title = `${fullDate(b.start)} — ${fullDate(b.end)}`;
        return (
          `<div style="font-weight:600;margin-bottom:8px;font-variant-numeric:tabular-nums">${escapeHTML(title)}</div>` +
          rows
            .map(
              (row) =>
                `<div style="display:flex;gap:18px;justify-content:space-between;align-items:center;margin-top:4px;font-variant-numeric:tabular-nums">` +
                `<span style="display:inline-flex;align-items:center;gap:6px;color:${palette.textSecondary}">` +
                `<i style="display:inline-block;width:8px;height:8px;border-radius:999px;background:${escapeHTML(row.color)}"></i>` +
                `${escapeHTML(row.seriesName)}</span>` +
                `<b style="color:${palette.textPrimary}">${escapeHTML(formatValue(row.value))}</b></div>`,
            )
            .join("") +
          (unit === "percent"
            ? `<div style="margin-top:8px;padding-top:6px;border-top:1px solid ${palette.axisLine};color:${palette.textMuted};font-size:11px;font-variant-numeric:tabular-nums">已审 ${count(b.checked)} · 命中 ${count(b.hits)} · 拦截 ${count(b.blocked)}</div>`
            : "")
        );
      }) as never,
    },
    xAxis: {
      type: "category",
      data: axisLabels,
      boundaryGap: series.some((s) => s.type === "bar"),
      axisTick: { show: false },
      axisLine: { lineStyle: { color: palette.axisLine } },
      axisLabel: {
        interval: labelInterval,
        hideOverlap: true,
        color: palette.textMuted,
        fontSize: 11,
        margin: 10,
      },
    },
    yAxis: {
      type: "value",
      min: 0,
      max:
        unit === "percent"
          ? Math.min(100, Math.max(5, Math.ceil((largestValue * 1.1) / 5) * 5))
          : undefined,
      minInterval: unit === "count" ? 1 : undefined,
      axisLabel: {
        color: palette.textMuted,
        fontSize: 11,
        formatter:
          unit === "percent"
            ? "{value}%"
            : unit === "ms"
              ? (value: number) => duration(value)
              : unit === "rpm"
                ? (value: number) => rpm(value)
                : undefined,
      },
      splitLine: { lineStyle: { color: palette.splitLine, type: "dashed" } },
      axisLine: { show: false },
    },
    series: series.map((s) => ({
      name: s.name,
      type: s.type || "line",
      data: s.data,
      stack: s.stack,
      barMaxWidth: 20,
      showSymbol: buckets.length <= 24,
      symbol: "circle",
      symbolSize: 5,
      connectNulls: true,
      smooth: s.type !== "bar" ? 0.25 : false,
      lineStyle: { width: 2.2 },
      areaStyle:
        s.area && s.type !== "bar"
          ? {
              color: verticalAreaGradient(s.color, palette.isDark),
            }
          : undefined,
      itemStyle: {
        color: s.color,
        borderRadius: s.type === "bar" ? [6, 6, 0, 0] : undefined,
      },
      emphasis: { focus: "series" },
    })),
  };
}

export function barChartOption(
  labels: string[],
  values: number[],
  color?: string,
  resolvedTheme: ResolvedTheme = "dark",
): EChartsOption {
  const palette = getChartThemePalette(resolvedTheme);
  const startColor = color || palette.series.teal;
  const endColor =
    startColor === palette.series.blue
      ? palette.series.sky
      : palette.series.blue;
  return {
    animationDuration: 260,
    grid: { top: 8, bottom: 8, left: 8, right: 48, containLabel: true },
    tooltip: {
      trigger: "axis",
      axisPointer: { type: "shadow" },
    },
    xAxis: { type: "value", show: false, min: 0 },
    yAxis: {
      type: "category",
      inverse: true,
      data: labels,
      axisTick: { show: false },
      axisLine: { show: false },
      axisLabel: {
        color: palette.textSecondary,
        width: 132,
        overflow: "truncate",
        fontSize: 12,
      },
    },
    series: [
      {
        type: "bar",
        data: values,
        barMaxWidth: 16,
        itemStyle: {
          color: barGradient(startColor, endColor, "horizontal"),
          borderRadius: [0, 6, 6, 0],
        },
        label: {
          show: true,
          position: "right",
          color: palette.textMuted,
          fontSize: 12,
          formatter: ({ value }: { value: unknown }) =>
            typeof value === "number" ? count(value) : String(value ?? ""),
        },
      },
    ],
  };
}

export function ChartLegend({
  items,
  className,
}: {
  items: { name: string; color: string; value?: string }[];
  className?: string;
}) {
  return (
    <div
      className={cn(
        "flex flex-wrap items-center gap-x-4 gap-y-1.5 text-xs text-muted-foreground",
        className,
      )}
    >
      {items.map((item) => (
        <span key={item.name} className="inline-flex items-center gap-1.5">
          <span
            className="size-2 shrink-0 rounded-full"
            style={{ backgroundColor: item.color }}
          />
          <span>{item.name}</span>
          {item.value !== undefined && (
            <strong className="font-medium tabular-nums text-foreground">
              {item.value}
            </strong>
          )}
        </span>
      ))}
    </div>
  );
}
