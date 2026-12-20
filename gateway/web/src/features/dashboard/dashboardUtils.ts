import type {
  Analytics,
  LatencyHistogramBucket,
  LatencyPercentiles,
  RealtimeRPM,
  RuntimeStatus,
  TrafficPoint,
} from "@/api/types";
import {
  averageReview,
  cacheMetrics,
  drilldownQuery,
  latencyBands,
  quantile,
  requestsPerMinute,
  summarize,
  type Bucket,
} from "@/lib/analytics";

export type KpiDeltaInfo = {
  value: string;
  direction: "up" | "down" | "flat";
  sentiment: "good" | "bad" | "neutral";
};

export function computeTotalDelta(
  current: number,
  previous?: number,
): KpiDeltaInfo | undefined {
  if (previous === undefined || previous === null || !Number.isFinite(previous)) {
    return undefined;
  }
  if (previous === 0) {
    if (current === 0) {
      return { value: "0%", direction: "flat", sentiment: "neutral" };
    }
    return { value: "+100%", direction: "up", sentiment: "neutral" };
  }
  const pct = ((current - previous) / previous) * 100;
  const abs = Math.abs(pct);
  const formatted = `${pct > 0 ? "+" : pct < 0 ? "-" : ""}${abs >= 100 ? Math.round(abs) : abs.toFixed(1)}%`;
  return {
    value: formatted,
    direction: pct > 0.5 ? "up" : pct < -0.5 ? "down" : "flat",
    sentiment: "neutral",
  };
}

export function resolveHealthScore(runtime?: RuntimeStatus): number {
  if (
    runtime?.health_score !== undefined &&
    Number.isFinite(runtime.health_score)
  ) {
    return Math.max(0, Math.min(100, Math.round(runtime.health_score)));
  }
  if (!runtime) return 100;
  const deps = runtime.dependencies;
  if (!deps) {
    return runtime.classifier === "ok" || runtime.classifier === "not_checked"
      ? 100
      : 60;
  }
  let score = 100;
  if (deps.postgres.status === "error") score -= 35;
  else if (deps.postgres.status === "degraded" || deps.postgres.spooling)
    score -= 15;
  if (deps.redis.status === "error") score -= 15;
  if (deps.review_cache.status === "error") score -= 10;
  if (deps.classifier.status === "error") score -= 30;
  else if (
    deps.classifier.status === "degraded" ||
    deps.classifier.status === "unconfigured"
  )
    score -= 15;
  if (deps.upstream.status === "error") score -= 20;
  return Math.max(0, Math.min(100, score));
}

export function resolveRealtimeRPM(
  analytics?: Analytics,
  total = 0,
): RealtimeRPM {
  if (analytics?.realtime) {
    return analytics.realtime;
  }
  const fallback =
    analytics?.current_rpm ??
    (analytics
      ? requestsPerMinute(total, analytics.since, analytics.until)
      : 0);
  return {
    rpm_1m: fallback,
    rpm_5m: fallback,
    rpm_15m: fallback,
    peak_rpm: fallback,
  };
}

export type AnalyticsGranularity = "1m" | "5m" | "1h" | "1d";

export function deriveAnalyticsGranularity(
  rangeHours: number,
): AnalyticsGranularity {
  if (!Number.isFinite(rangeHours) || rangeHours <= 0) return "1h";
  if (rangeHours <= 2) return "1m";
  if (rangeHours <= 12) return "5m";
  if (rangeHours <= 72) return "1h";
  return "1d";
}

export function resolveBrowserTimezone(): string {
  try {
    const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
    if (tz && tz.trim()) return tz.trim();
  } catch {
    // Fallback cleanly when Intl timeZone is unavailable.
  }
  return "UTC";
}

export function resolveLatencyPercentiles(
  analytics?: Analytics,
  summaryTotal?: number,
): LatencyPercentiles {
  if (!analytics) {
    return { p50: null, p95: null, p99: null, avg: null, max: null };
  }
  const trafficSummary = summarize(analytics.traffic ?? []);
  const total = summaryTotal ?? trafficSummary.total;
  if (analytics.latency_percentiles) {
    const lp = analytics.latency_percentiles;
    const allZeroOrNull =
      (lp.p50 ?? 0) === 0 &&
      (lp.p95 ?? 0) === 0 &&
      (lp.p99 ?? 0) === 0 &&
      (lp.avg ?? 0) === 0 &&
      (lp.max ?? 0) === 0;
    if ((total === 0 || trafficSummary.classifierCalls === 0) && allZeroOrNull) {
      return { p50: null, p95: null, p99: null, avg: null, max: null };
    }
    if (
      lp.p50 !== null ||
      lp.p95 !== null ||
      lp.p99 !== null ||
      lp.avg !== null
    ) {
      return lp;
    }
  }
  const reviewDist = analytics.distributions.filter(
    (d) => d.metric === "review_ms",
  );
  const p50 = quantile(reviewDist, 0.5);
  const p95 = quantile(reviewDist, 0.95);
  const p99 = quantile(reviewDist, 0.99);
  const max = quantile(reviewDist, 1);
  const avg = averageReview(analytics.traffic);
  return { p50, p95, p99, avg, max };
}

export function resolveLatencyHistogram(
  analytics?: Analytics,
): LatencyHistogramBucket[] {
  if (analytics?.latency_histogram && analytics.latency_histogram.length > 0) {
    return analytics.latency_histogram;
  }
  if (!analytics) return [];
  return latencyBands(analytics).map((band) => ({
    bucket: band.label,
    count: band.count,
  }));
}

export function resolveFoldedTotal(analytics?: Analytics): number {
  if (
    analytics?.folded_total !== undefined &&
    Number.isFinite(analytics.folded_total)
  ) {
    return analytics.folded_total;
  }
  if (!analytics) return 0;
  return analytics.distributions.reduce(
    (sum, d) => (d.metric === "folded" ? sum + d.count : sum),
    0,
  );
}

export function resolveFoldedSeries(
  analytics: Analytics | undefined,
  buckets: Bucket[],
): number[] {
  if (!analytics || !buckets.length) return [];
  const byTime = new Map<number, number>();
  for (const point of analytics.distributions) {
    if (point.metric !== "folded") continue;
    const ts = Date.parse(point.time);
    if (!Number.isFinite(ts)) continue;
    byTime.set(ts, (byTime.get(ts) || 0) + point.count);
  }
  return buckets.map((bucket) => byTime.get(Date.parse(bucket.time)) || 0);
}

export function resolveCacheHitRate(
  analytics?: Analytics,
  runtime?: RuntimeStatus,
): { rate: number | null; hits: number; lookups: number } {
  if (analytics) {
    const m = cacheMetrics(analytics);
    if (m.lookups > 0) {
      return {
        rate: (m.hits / m.lookups) * 100,
        hits: m.hits,
        lookups: m.lookups,
      };
    }
  }
  const depRate = runtime?.dependencies?.review_cache?.hit_rate;
  if (depRate !== undefined && Number.isFinite(depRate)) {
    const normalized = depRate <= 1 ? depRate * 100 : depRate;
    return { rate: normalized, hits: 0, lookups: 0 };
  }
  return { rate: null, hits: 0, lookups: 0 };
}

export type ModelBreakdownItem = {
  model: string;
  total: number;
  hits: number;
  blocked: number;
  failures: number;
};

export function aggregateModelBreakdown(
  traffic: TrafficPoint[],
  limit = 8,
): ModelBreakdownItem[] {
  const byModel = new Map<string, TrafficPoint[]>();
  for (const point of traffic) {
    const key = point.model?.trim() || "未指定模型";
    const list = byModel.get(key) || [];
    list.push(point);
    byModel.set(key, list);
  }
  return [...byModel.entries()]
    .map(([model, points]) => {
      const s = summarize(points);
      return {
        model,
        total: s.total,
        hits: s.hits,
        blocked: s.blocked,
        failures: s.failures,
      };
    })
    .filter((item) => item.total > 0)
    .sort((a, b) => b.total - a.total)
    .slice(0, limit);
}

export function aggregateRiskModels(
  traffic: TrafficPoint[],
  limit = 6,
): { model: string; hits: number; blocked: number }[] {
  const byModel = new Map<string, { hits: number; blocked: number }>();
  for (const point of traffic) {
    if (point.outcome !== "blocked" && point.outcome !== "hit_allowed") {
      continue;
    }
    const key = point.model?.trim() || "未指定模型";
    const entry = byModel.get(key) || { hits: 0, blocked: 0 };
    entry.hits += point.count;
    if (point.outcome === "blocked") entry.blocked += point.count;
    byModel.set(key, entry);
  }
  return [...byModel.entries()]
    .map(([model, counts]) => ({ model, ...counts }))
    .filter((item) => item.hits > 0)
    .sort((a, b) => b.blocked - a.blocked || b.hits - a.hits)
    .slice(0, limit);
}

export function aggregateErrorSeries(
  analytics: Analytics | undefined,
  buckets: Bucket[],
): {
  series: number[];
  byKind: { kind: string; count: number }[];
  total: number;
} {
  if (!analytics || !analytics.errors.length) {
    return {
      series: buckets.map(() => 0),
      byKind: [],
      total: 0,
    };
  }
  const byTime = new Map<number, number>();
  const kindTotals = new Map<string, number>();
  let total = 0;

  for (const err of analytics.errors) {
    total += err.count;
    const ts = Date.parse(err.time);
    if (Number.isFinite(ts)) {
      byTime.set(ts, (byTime.get(ts) || 0) + err.count);
    }
    kindTotals.set(err.kind, (kindTotals.get(err.kind) || 0) + err.count);
  }

  return {
    series: buckets.map((b) => byTime.get(Date.parse(b.time)) || 0),
    byKind: [...kindTotals.entries()]
      .map(([kind, count]) => ({ kind, count }))
      .sort((a, b) => b.count - a.count),
    total,
  };
}

export function buildEventsLink(
  searchParams: URLSearchParams,
  analytics: Pick<Analytics, "since" | "until"> | undefined,
  extra: Record<string, string> = {},
): string {
  if (analytics) {
    const qs = drilldownQuery(searchParams, analytics, extra);
    const str = qs.toString();
    return str ? `/events?${str}` : "/events";
  }
  const next = new URLSearchParams();
  for (const key of ["endpoint", "model", "minutes", "range", "start", "end"]) {
    const val = searchParams.get(key);
    if (val) next.set(key, val);
  }
  for (const [k, v] of Object.entries(extra)) {
    if (v) next.set(k, v);
  }
  const str = next.toString();
  return str ? `/events?${str}` : "/events";
}

export function clampPercent(used: number, limit: number): number {
  if (!Number.isFinite(used) || !Number.isFinite(limit) || limit <= 0) return 0;
  return Math.max(0, Math.min(100, (used / limit) * 100));
}
