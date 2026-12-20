import type { EChartsOption } from "echarts";
import type {
  Analytics,
  DistributionPoint,
  ErrorPoint,
  RiskSources,
  ScenePoint,
  TrafficPoint,
} from "@/api/types";
import {
  formatCount,
  formatDuration,
  formatPercent,
  formatRPM,
  formatTime,
} from "./format";
import { getChartThemePalette, type ResolvedTheme } from "./theme";

export type {
  Analytics,
  DistributionPoint,
  ErrorPoint,
  RiskSources,
  ScenePoint,
  TrafficPoint,
};

export type Summary = {
  classifierCalls: number;
  total: number;
  checked: number;
  hits: number;
  blocked: number;
  allowed: number;
  clean: number;
  failures: number;
  skipped: number;
  frozen: number;
  hitRate: number | null;
  blockRate: number | null;
  failureRate: number | null;
};

export type Bucket = Summary & {
  time: string;
  start: string;
  end: string;
  label: string;
  endpoints: Record<string, number>;
};

export const endpoints = [
  {
    id: "openai_chat",
    name: "Chat Completions",
    short: "Chat",
    provider: "OpenAI",
    path: "/v1/chat/completions",
    icon: "/brands/openai.svg",
    color: "#3b82f6",
  },
  {
    id: "openai_responses",
    name: "Responses",
    short: "Responses",
    provider: "OpenAI",
    path: "/v1/responses",
    icon: "/brands/openai.svg",
    color: "#8b5cf6",
  },
  {
    id: "anthropic",
    name: "Messages",
    short: "Messages",
    provider: "Anthropic",
    path: "/v1/messages",
    icon: "/brands/anthropic.svg",
    color: "#f59e0b",
  },
  {
    id: "openai_images",
    name: "Images",
    short: "Images",
    provider: "OpenAI",
    path: "/v1/images/generations",
    icon: "/brands/openai.svg",
    color: "#14b8a6",
  },
  {
    id: "gemini",
    name: "Gemini",
    short: "Gemini",
    provider: "Google",
    path: "/v1beta/models",
    icon: "/brands/gemini.svg",
    color: "#38bdf8",
  },
] as const;

export const errorNames: Record<string, string> = {
  classifier_timeout: "调用超时",
  classifier_unavailable: "调用失败",
  classifier_invalid_response: "返回结果无效",
  classifier_input_too_long: "输入超限，跳过审核",
  session_blocked: "会话冻结中",
};

export function ratio(part: number, whole: number): number | null {
  return whole ? (part / whole) * 100 : null;
}

export function summarize(points: TrafficPoint[]): Summary {
  const counts: Record<string, number> = {};
  for (const p of points) {
    counts[p.outcome] = (counts[p.outcome] || 0) + p.count;
  }
  const clean = counts.clean || 0;
  const blocked = counts.blocked || 0;
  const allowed = counts.hit_allowed || 0;
  const failures = counts.unreviewed || 0;
  const hits = blocked + allowed;
  const checked = clean + hits;
  const classifierCalls = points.some((p) => p.classifier_calls !== undefined)
    ? points.reduce((n, p) => n + (p.classifier_calls || 0), 0)
    : checked + failures;
  return {
    classifierCalls,
    total: points.reduce((n, p) => n + p.count, 0),
    checked,
    hits,
    blocked,
    allowed,
    clean,
    failures,
    skipped: counts.input_too_long || 0,
    frozen: counts.session_blocked || 0,
    hitRate: ratio(hits, checked),
    blockRate: ratio(blocked, checked),
    failureRate: ratio(failures, classifierCalls),
  };
}

export function quantile(
  values: { upper: number; count: number }[],
  q: number,
): number | null {
  const totalCount = values.reduce((n, p) => n + p.count, 0);
  if (!totalCount) return null;
  const target = Math.max(1, Math.ceil(totalCount * q));
  let seen = 0;
  for (const point of [...values].sort((a, b) => a.upper - b.upper)) {
    seen += point.count;
    if (seen >= target) return point.upper;
  }
  return null;
}

export function fullDate(value: string | number): string {
  return formatTime(value);
}

export function groupTraffic(data: Analytics): Bucket[] {
  const start = Date.parse(data.since);
  const end = Date.parse(data.until);
  const step = data.step_seconds * 1000;
  if (!Number.isFinite(start) || !Number.isFinite(end) || step <= 0) {
    return [];
  }
  const grouped = new Map<number, TrafficPoint[]>();
  for (const point of data.traffic) {
    const instant = Date.parse(point.time);
    const group = grouped.get(instant) || [];
    group.push(point);
    grouped.set(instant, group);
  }
  const current = new Date(start);
  if (step === 86_400_000) current.setHours(0, 0, 0, 0);
  else if (step === 3_600_000) {
    current.setTime(
      start -
        current.getMinutes() * 60_000 -
        current.getSeconds() * 1000 -
        current.getMilliseconds(),
    );
  } else {
    current.setTime(Math.floor(start / step) * step);
  }

  const buckets: Bucket[] = [];
  while (current.getTime() < end) {
    const instant = current.getTime();
    const points = grouped.get(instant) || [];
    const byEndpoint: Record<string, number> = {};
    for (const point of points) {
      byEndpoint[point.endpoint] =
        (byEndpoint[point.endpoint] || 0) + point.count;
    }
    const time = current.toISOString();
    if (step === 86_400_000) current.setDate(current.getDate() + 1);
    else current.setTime(instant + step);
    buckets.push({
      ...summarize(points),
      time,
      start: new Date(Math.max(start, instant)).toISOString(),
      end: new Date(Math.min(end, current.getTime())).toISOString(),
      label: fullDate(time),
      endpoints: byEndpoint,
    });
  }
  return buckets;
}

export function drilldownQuery(
  query: URLSearchParams,
  data: Pick<Analytics, "since" | "until">,
  extra: Record<string, string>,
): URLSearchParams {
  const next = new URLSearchParams();
  for (const key of ["endpoint", "model"]) {
    if (query.get(key)) next.set(key, query.get(key)!);
  }
  next.set("start", data.since);
  next.set("end", data.until);
  for (const [key, value] of Object.entries(extra)) {
    if (value) next.set(key, value);
  }
  return next;
}

export const percent = (value: number | null) => formatPercent(value, 2);
export const count = (value: number) => formatCount(value);
export const duration = (value: number | null) => formatDuration(value);
export const rpm = (value: number) => formatRPM(value);

export function latencySeries(
  data: Analytics,
  buckets: Bucket[],
  metric = "review_ms",
  q = 0.95,
): (number | null)[] {
  const groups = new Map<number, DistributionPoint[]>();
  for (const point of data.distributions) {
    if (point.metric !== metric) continue;
    const time = Date.parse(point.time);
    const list = groups.get(time) || [];
    list.push(point);
    groups.set(time, list);
  }
  return buckets.map((bucket) =>
    quantile(groups.get(Date.parse(bucket.time)) || [], q),
  );
}

export function averageReview(points: TrafficPoint[]): number | null {
  let samples = 0;
  let total = 0;
  for (const point of points) {
    if (point.classifier_sum_ms === undefined || !point.classifier_calls) {
      continue;
    }
    total += point.classifier_sum_ms;
    samples += point.classifier_calls;
  }
  return samples ? total / samples : null;
}

export function averageReviewSeries(
  data: Analytics,
  buckets: Bucket[],
): (number | null)[] {
  const groups = new Map<number, TrafficPoint[]>();
  for (const point of data.traffic) {
    const time = Date.parse(point.time);
    const list = groups.get(time) || [];
    list.push(point);
    groups.set(time, list);
  }
  return buckets.map((bucket) =>
    averageReview(groups.get(Date.parse(bucket.time)) || []),
  );
}

export function sceneStats(data: Analytics) {
  const groups = new Map<
    string,
    {
      id: string;
      name: string;
      matched: number;
      effective: number;
      blocked: number;
      shadowed: number;
      winners: Record<string, { name: string; count: number }>;
    }
  >();
  for (const p of data.scenes) {
    const g = groups.get(p.scene_id) || {
      id: p.scene_id,
      name: p.name,
      matched: 0,
      effective: 0,
      blocked: 0,
      shadowed: 0,
      winners: {},
    };
    g.matched += p.count;
    if (p.scene_id === p.winner_id) {
      g.effective += p.count;
      if (p.action === "block") g.blocked += p.count;
    } else {
      g.shadowed += p.count;
      const w = g.winners[p.winner_id] || { name: p.winner_name, count: 0 };
      w.count += p.count;
      g.winners[p.winner_id] = w;
    }
    groups.set(p.scene_id, g);
  }
  return [...groups.values()].sort((a, b) => b.effective - a.effective);
}

export function requestsPerMinute(total: number, since: string, until: string) {
  const minutes = (Date.parse(until) - Date.parse(since)) / 60_000;
  return minutes > 0 ? total / minutes : 0;
}

export function endpointGroup(value: string): string {
  return ["openai_images_generations", "openai_images_edits"].includes(value)
    ? "openai_images"
    : value;
}

export function endpointTotals(data: Analytics) {
  return endpoints.map((endpoint) => ({
    ...endpoint,
    value: summarize(
      data.traffic.filter((p) => endpointGroup(p.endpoint) === endpoint.id),
    ).total,
  }));
}

export function cacheMetrics(data: Analytics) {
  return data.distributions.reduce(
    (totals, point) => {
      if (point.metric === "cache_hit") totals.hits += point.count;
      if (point.metric === "cache_lookup") totals.lookups += point.count;
      return totals;
    },
    { hits: 0, lookups: 0 },
  );
}

export function latencyBands(data: Analytics) {
  const bands = [
    { label: "≤ 300 ms", upper: 300, count: 0 },
    { label: "300 ms–1 s", upper: 1000, count: 0 },
    { label: "1–3 s", upper: 3000, count: 0 },
    { label: "> 3 s", upper: Infinity, count: 0 },
  ];
  for (const point of data.distributions) {
    if (point.metric !== "review_ms") continue;
    const band = bands.find((b) => point.upper <= b.upper);
    if (band) band.count += point.count;
  }
  return bands;
}

const escapeHTML = (value: unknown) =>
  String(value).replace(
    /[&<>"']/g,
    (char) =>
      ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[
        char
      ]!,
  );

export function donutOption(
  parts: { name: string; value: number; color: string }[],
  resolvedTheme: ResolvedTheme = "dark",
  centerSubtitle = "命中",
): EChartsOption {
  const palette = getChartThemePalette(resolvedTheme);
  const total = parts.reduce((n, part) => n + part.value, 0);
  return {
    animationDuration: 350,
    ...(total > 0
      ? {
          title: {
            text: count(total),
            subtext: centerSubtitle,
            left: "center",
            top: "37%",
            itemGap: 3,
            textStyle: {
              fontSize: 20,
              fontWeight: 700,
              color: palette.textPrimary,
              fontFamily:
                'Inter, -apple-system, BlinkMacSystemFont, "PingFang SC", sans-serif',
            },
            subtextStyle: {
              fontSize: 11,
              fontWeight: 500,
              color: palette.textMuted,
            },
          },
        }
      : {}),
    tooltip: {
      trigger: "item",
      backgroundColor: palette.tooltipBg,
      borderColor: palette.tooltipBorder,
      padding: [10, 14],
      textStyle: { color: palette.tooltipText, fontSize: 12 },
      extraCssText:
        "border-radius:12px;backdrop-filter:blur(12px);-webkit-backdrop-filter:blur(12px);",
      formatter: ((p: { name: string; value: number }) =>
        `<b>${escapeHTML(p.name)}</b><br/>${count(p.value)} 次 · ${percent(total ? (p.value / total) * 100 : null)}`) as never,
    },
    series: [
      {
        type: "pie",
        radius: ["64%", "86%"],
        center: ["50%", "50%"],
        startAngle: 90,
        label: { show: false },
        labelLine: { show: false },
        stillShowZeroSum: false,
        itemStyle: {
          borderColor: palette.cardBorder,
          borderWidth: 3,
          borderRadius: 6,
        },
        emphasis: { scale: true, scaleSize: 4 },
        data: total
          ? parts.map((p) => ({
              name: p.name,
              value: p.value,
              itemStyle: { color: p.color },
            }))
          : [{ name: "暂无数据", value: 1, itemStyle: { color: palette.emptyTrack } }],
        silent: !total,
      },
    ],
  };
}
