import { describe, expect, it } from "vitest";
import {
  averageReview,
  averageReviewSeries,
  cacheMetrics,
  donutOption,
  drilldownQuery,
  duration,
  endpoints,
  groupTraffic,
  latencyBands,
  latencySeries,
  quantile,
  summarize,
  type Analytics,
} from "./analytics";

const data: Analytics = {
  since: "2026-09-24T00:00:00Z",
  until: "2026-09-24T00:03:00Z",
  step_seconds: 60,
  traffic: [
    {
      time: "2026-09-24T00:00:00Z",
      endpoint: "openai_chat",
      model: "test",
      outcome: "clean",
      count: 70,
    },
    {
      time: "2026-09-24T00:00:00Z",
      endpoint: "openai_chat",
      model: "test",
      outcome: "blocked",
      count: 20,
    },
    {
      time: "2026-09-24T00:01:00Z",
      endpoint: "anthropic",
      model: "test",
      outcome: "hit_allowed",
      count: 10,
    },
    {
      time: "2026-09-24T00:01:00Z",
      endpoint: "anthropic",
      model: "test",
      outcome: "unreviewed",
      count: 5,
    },
    {
      time: "2026-09-24T00:01:00Z",
      endpoint: "anthropic",
      model: "test",
      outcome: "disabled",
      count: 95,
    },
  ],
  previous: [],
  distributions: [],
  scenes: [],
  errors: [],
  models: ["test"],
};

describe("analytics helpers", () => {
  it("computes denominators accurately without cache reuse skew", () => {
    expect(summarize(data.traffic)).toMatchObject({
      total: 200,
      checked: 100,
      hits: 30,
      blocked: 20,
      failures: 5,
      hitRate: 30,
      blockRate: 20,
      failureRate: (5 / 105) * 100,
    });
    expect(summarize([])).toMatchObject({
      hitRate: null,
      blockRate: null,
      failureRate: null,
    });
  });

  it("computes actual mean review duration excluding cached requests", () => {
    const points = [
      { ...data.traffic[0], count: 2, classifier_calls: 2, classifier_sum_ms: 70 },
      { ...data.traffic[0], count: 500, classifier_calls: 0, classifier_sum_ms: 0 },
      { ...data.traffic[1], count: 1, classifier_calls: 1, classifier_sum_ms: 80 },
    ];
    expect(averageReview(points)).toBe(50);
    expect(
      averageReviewSeries({ ...data, traffic: points }, groupTraffic(data)),
    ).toEqual([50, null, null]);
  });

  it("combines histogram counts for percentiles and latency bands", () => {
    expect(
      quantile(
        [
          { upper: 20, count: 99 },
          { upper: 5000, count: 1 },
        ],
        0.95,
      ),
    ).toBe(20);

    const measured: Analytics = {
      ...data,
      distributions: [
        {
          time: "2026-09-24T00:00:00Z",
          endpoint: "openai_chat",
          metric: "review_ms",
          upper: 200,
          count: 4,
        },
        {
          time: "2026-09-24T00:00:00Z",
          endpoint: "openai_chat",
          metric: "cache_hit",
          upper: 0,
          count: 8,
        },
        {
          time: "2026-09-24T00:00:00Z",
          endpoint: "openai_chat",
          metric: "cache_lookup",
          upper: 0,
          count: 10,
        },
      ],
    };
    expect(latencySeries(measured, groupTraffic(measured))).toEqual([200, null, null]);
    expect(cacheMetrics(measured)).toEqual({ hits: 8, lookups: 10 });
    expect(latencyBands(measured)[0].count).toBe(4);
  });

  it("retains zero-request buckets and builds drilldown params", () => {
    const buckets = groupTraffic(data);
    expect(buckets).toHaveLength(3);
    expect(buckets[2].total).toBe(0);
    const q = drilldownQuery(
      new URLSearchParams("minutes=1440&endpoint=openai_chat&model=test"),
      data,
      { action: "block", scene: "rule-1" },
    );
    expect(Object.fromEntries(q)).toEqual({
      endpoint: "openai_chat",
      model: "test",
      start: "2026-09-24T00:00:00Z",
      end: "2026-09-24T00:03:00Z",
      action: "block",
      scene: "rule-1",
    });
  });

  it("generates theme-aware frosted-glass donut options with center total and includes Gemini endpoint metadata", () => {
    expect(duration(423.534)).toBe("423.5 ms");
    expect(endpoints.find((e) => e.id === "gemini")?.path).toBe("/v1beta/models");
    const darkOpt = donutOption([{ name: "放行", value: 10, color: "#14b8a6" }], "dark");
    const lightOpt = donutOption([{ name: "放行", value: 10, color: "#0d9488" }], "light");
    expect((darkOpt.tooltip as { backgroundColor: string }).backgroundColor).toBe(
      "rgba(15, 23, 42, 0.88)",
    );
    expect((lightOpt.tooltip as { backgroundColor: string }).backgroundColor).toBe(
      "rgba(255, 255, 255, 0.94)",
    );
    expect((darkOpt.title as { text: string; subtext: string })).toMatchObject({
      text: "10",
      subtext: "命中",
    });
  });
});
