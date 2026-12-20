import type { ReactNode } from "react";
import { MemoryRouter, Route, Routes } from "react-router";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import * as endpoints from "@/api/endpoints";
import type {
  AlertEventsResponse,
  Analytics,
  PolicyResponse,
  ReviewAPIOverview,
  RiskSources,
  RuntimeStatus,
} from "@/api/types";
import { TooltipProvider } from "@/components/ui/tooltip";
import {
  ConsoleContext,
  type ConsoleContextValue,
} from "@/layout/ConsoleContext";
import { ThemeProvider } from "@/lib/theme";
import DashboardPage from "./DashboardPage";
import {
  computeTotalDelta,
  deriveAnalyticsGranularity,
  resolveFoldedTotal,
  resolveLatencyPercentiles,
} from "./dashboardUtils";

vi.mock("@/api/endpoints", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/api/endpoints")>();
  return {
    ...actual,
    getAnalytics: vi.fn(),
    getRiskSources: vi.fn(),
    getObservedModels: vi.fn(),
    listAlertEvents: vi.fn(),
    getReviewAPIOverview: vi.fn(),
    probeUpstream: vi.fn(),
  };
});

const samplePolicy: PolicyResponse = {
  enabled: true,
  review_api_enabled: true,
  scenes: [],
  preview_chars: 200,
  retention_days: 30,
  trusted_key_idle_days: 30,
  questions: [],
};

const sampleRuntime: RuntimeStatus = {
  classifier: "degraded",
  classifier_mode: "in_process",
  health_score: 78,
  active_session_blocks: 3,
  last_error_kind: "classifier_timeout",
  last_error_at: new Date(Date.now() - 120_000).toISOString(),
  diagnosis: [
    {
      severity: "warning",
      title: "分类器存在偶发超时",
      impact: "最近 5 分钟内出现 2 次分类器超时",
      action: "前往分类器设置排查",
      route: "/settings?section=classifier",
    },
  ],
  dependencies: {
    postgres: {
      status: "degraded",
      latency_ms: 14,
      spooling: true,
      spool_bytes: 16384,
      spool_lines: 42,
    },
    redis: {
      status: "ok",
      latency_ms: 2.3,
      used_memory_bytes: 10485760,
      maxmemory_bytes: 134217728,
    },
    review_cache: {
      status: "ok",
      latency_ms: 1.8,
      keys: 256,
      hit_rate: 0.64,
    },
    classifier: {
      status: "degraded",
      latency_ms: 420,
      last_error_kind: "classifier_timeout",
      last_error_at: new Date(Date.now() - 120_000).toISOString(),
    },
    upstream: {
      url: "https://api.openai.com",
      status: "ok",
      latency_ms: 88,
    },
  },
  guardrails: {
    max_body_bytes: 10485760,
    max_in_flight_body_bytes: 134217728,
    in_flight_body_bytes: 16777216,
    body_read_timeout_ms: 15000,
    ws_read_limit: 4194304,
    async_review_concurrency: 64,
    review_active: 12,
    review_api_max_concurrent: 32,
    review_api_active: 4,
    ws_active_conns: 7,
    go_mem_limit_bytes: 536870912,
    heap_alloc_bytes: 134217728,
  },
};

const sampleAnalytics: Analytics = {
  since: "2026-12-20T00:00:00Z",
  until: "2026-12-20T02:00:00Z",
  step_seconds: 3600,
  folded_total: 19,
  previous_total: 100,
  realtime: {
    rpm_1m: 14.5,
    rpm_5m: 11.2,
    rpm_15m: 8.4,
    peak_rpm: 29.5,
  },
  latency_percentiles: {
    p50: 145,
    p95: 480,
    p99: 890,
    avg: 210,
    max: 1120,
  },
  latency_histogram: [
    { bucket: "≤100ms", count: 40 },
    { bucket: "100-300ms", count: 75 },
    { bucket: "300ms-1s", count: 25 },
  ],
  traffic: [
    {
      time: "2026-12-20T00:00:00Z",
      endpoint: "openai_chat",
      model: "gpt-4.1",
      outcome: "clean",
      count: 110,
      classifier_calls: 110,
      classifier_sum_ms: 22000,
    },
    {
      time: "2026-12-20T00:00:00Z",
      endpoint: "openai_chat",
      model: "gpt-4.1",
      outcome: "blocked",
      count: 12,
      classifier_calls: 12,
      classifier_sum_ms: 3000,
    },
    {
      time: "2026-12-20T01:00:00Z",
      endpoint: "openai_responses",
      model: "o3-mini",
      outcome: "unreviewed",
      count: 3,
      classifier_calls: 3,
      classifier_sum_ms: 900,
    },
  ],
  previous: [],
  distributions: [
    {
      time: "2026-12-20T00:00:00Z",
      endpoint: "openai_chat",
      metric: "cache_lookup",
      upper: 0,
      count: 100,
    },
    {
      time: "2026-12-20T00:00:00Z",
      endpoint: "openai_chat",
      metric: "cache_hit",
      upper: 0,
      count: 68,
    },
  ],
  scenes: [
    {
      time: "2026-12-20T00:00:00Z",
      endpoint: "openai_chat",
      scene_id: "scene-cyber",
      name: "网络攻击防护",
      action: "block",
      winner_id: "scene-cyber",
      winner_name: "网络攻击防护",
      count: 12,
    },
  ],
  errors: [
    {
      time: "2026-12-20T01:00:00Z",
      endpoint: "openai_responses",
      kind: "classifier_timeout",
      count: 3,
    },
  ],
  models: ["gpt-4.1", "o3-mini"],
};

const sampleRiskSources: RiskSources = {
  keys: [
    { credential_id: "cred-1", masked_key: "sk-abc...1234", count: 9 },
  ],
  ips: [{ client_ip: "203.0.113.8", count: 7 }],
};

const sampleAlerts: AlertEventsResponse = {
  items: [
    {
      id: 1,
      time: new Date().toISOString(),
      kind: "classifier_error",
      severity: "warning",
      title: "分类器超时告警",
      message: "近 5 分钟分类器超时 3 次",
      delivered: true,
    },
  ],
};

const sampleReviewApiOverview: ReviewAPIOverview = {
  enabled: true,
  since: "2026-12-20T00:00:00Z",
  until: "2026-12-20T02:00:00Z",
  requests: 320,
  rpm: 2.67,
  allowed: 305,
  hits: 15,
  blocked: 9,
  errors: 0,
  cache_hits: 140,
  p50_ms: 120,
  p95_ms: 340,
  outcomes: [],
  scenes: [],
  keys: [],
  trend: [],
};

function renderDashboard(
  overrides?: Partial<ConsoleContextValue>,
  initialRoute = "/",
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const ctx: ConsoleContextValue = {
    policy: samplePolicy,
    runtime: sampleRuntime,
    savePolicy: vi.fn(),
    reloadPolicy: vi.fn().mockResolvedValue(undefined),
    reloadRuntime: vi.fn().mockResolvedValue(undefined),
    ...overrides,
  };

  function Wrapper({ children }: { children: ReactNode }) {
    return (
      <ThemeProvider defaultTheme="dark">
        <QueryClientProvider client={client}>
          <TooltipProvider>
            <ConsoleContext.Provider value={ctx}>
              <MemoryRouter initialEntries={[initialRoute]}>
                <Routes>
                  <Route path="/" element={children} />
                  <Route
                    path="/settings"
                    element={<div>SETTINGS_DESTINATION</div>}
                  />
                  <Route
                    path="/events"
                    element={<div>EVENTS_DESTINATION</div>}
                  />
                  <Route
                    path="/controls"
                    element={<div>CONTROLS_DESTINATION</div>}
                  />
                  <Route
                    path="/review-api"
                    element={<div>REVIEW_API_DESTINATION</div>}
                  />
                </Routes>
              </MemoryRouter>
            </ConsoleContext.Provider>
          </TooltipProvider>
        </QueryClientProvider>
      </ThemeProvider>
    );
  }

  return render(<DashboardPage />, { wrapper: Wrapper });
}

beforeEach(() => {
  vi.mocked(endpoints.getAnalytics).mockResolvedValue(sampleAnalytics);
  vi.mocked(endpoints.getRiskSources).mockResolvedValue(sampleRiskSources);
  vi.mocked(endpoints.getObservedModels).mockResolvedValue({
    models: ["gpt-4.1", "o3-mini"],
  });
  vi.mocked(endpoints.listAlertEvents).mockResolvedValue(sampleAlerts);
  vi.mocked(endpoints.getReviewAPIOverview).mockResolvedValue(
    sampleReviewApiOverview,
  );
  vi.mocked(endpoints.probeUpstream).mockResolvedValue({
    ok: true,
    url: "https://api.openai.com",
    status_code: 200,
    latency_ms: 54,
    probed_at: new Date().toISOString(),
  });
});

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

describe("DashboardPage", () => {
  it("renders Hero Cockpit, Health Score Ring diagnosis popover, RPM toggle, and 4 KPI cards", async () => {
    renderDashboard();

    await waitFor(() => {
      expect(screen.getByText("14.5")).toBeTruthy();
    });

    // Health score ring (78) + clickable diagnosis popover navigation
    expect(screen.getByText("78")).toBeTruthy();
    fireEvent.click(
      screen.getByRole("button", { name: /系统健康评分 78 分/ }),
    );
    expect(screen.getByText("分类器存在偶发超时")).toBeTruthy();

    // RPM window switch [1m | 5m | 15m]
    fireEvent.click(screen.getByRole("button", { name: "5m" }));
    expect(screen.getByText("11.2")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "15m" }));
    expect(screen.getByText("8.4")).toBeTruthy();

    // KPI cards: folded pill, latency P95, 平均 (no duplicate 冻结 badge / 活跃 WS / 审核并发 / 告警 shortcut)
    expect(screen.getByText(/首尾折叠 19/)).toBeTruthy();
    expect(screen.queryByText(/冻结 3/)).toBeNull();
    expect(screen.queryByRole("link", { name: "前往告警配置" })).toBeNull();
    expect(screen.queryByText("活跃 WS")).toBeNull();
    expect(screen.queryByText("审核缓存命中率")).toBeNull();
    expect(screen.getByText("近 15 分钟实时请求速率")).toBeTruthy();
    expect(screen.getByText("480 ms")).toBeTruthy();
    expect(screen.getByText("平均")).toBeTruthy();
    expect(screen.queryByText(/^Avg\b/)).toBeNull();

    // Analytics widgets deduplicated & renamed
    expect(screen.getByText("分类器响应耗时分布")).toBeTruthy();
    expect(screen.queryByText(/次命中/)).toBeNull();
    expect(screen.getByRole("tab", { name: "高频风险来源" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "凭证" })).toBeTruthy();

    // Single TimeRangePicker (no duplicate on Dashboard even with Review API enabled)
    expect(screen.getAllByRole("button", { name: /时间范围：/ }).length).toBe(1);
    expect(screen.getByText("审核 API")).toBeTruthy();
    expect(screen.getByText("实时 RPM")).toBeTruthy();
    expect(screen.queryByText("平均 RPM")).toBeNull();
    expect(screen.getByText("分类器超时告警")).toBeTruthy();
    expect(screen.getAllByText("警告")).toHaveLength(2);
    expect(screen.getByText("已送达")).toBeTruthy();

    // Signal, granularity, and timezone threaded on analytics query (M5)
    expect(endpoints.getAnalytics).toHaveBeenCalledWith(
      expect.any(URLSearchParams),
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
    const analyticsQs = vi.mocked(endpoints.getAnalytics).mock.calls[0]?.[0];
    expect(analyticsQs?.get("granularity")).toBe("1h");
    expect(analyticsQs?.get("timezone")).toBeTruthy();

    expect(endpoints.getRiskSources).toHaveBeenCalledWith(
      expect.any(URLSearchParams),
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );

    // 2nd view pill "风险焦点" toggles cleanly; duplicate "模型分布" tab removed
    expect(screen.queryByRole("tab", { name: "模型分布" })).toBeNull();
    fireEvent.click(screen.getByRole("tab", { name: "风险焦点" }));
    expect(screen.getByText("风险命中与拦截焦点")).toBeTruthy();
  });

  it("renders 5 dependencies, PG spool badge, classifier error, collapsed guardrails when <= 50%, and live upstream probe", async () => {
    renderDashboard();

    await waitFor(() => {
      expect(screen.getByText("PostgreSQL")).toBeTruthy();
    });

    expect(screen.getByText(/本地暂存降级中/)).toBeTruthy();
    expect(screen.getByText(/256 条/)).toBeTruthy();
    expect(screen.getByText(/WebSocket 连接 7/)).toBeTruthy();
    expect(screen.getByText(/最近故障：调用超时/)).toBeTruthy();
    // All guardrail utilizations are <= 50%, so bars collapse to one quiet summary line
    expect(screen.queryByText("请求体内存占用")).toBeNull();
    expect(screen.queryByText("服务内存占用")).toBeNull();
    expect(
      screen.getByText(/请求体 16 MB \/ 128 MB · 并发 12 \/ 64 · 内存 128 MB \/ 512 MB/),
    ).toBeTruthy();

    // Expanding shows the detailed labels
    fireEvent.click(
      screen.getByRole("button", { name: /请求体 16 MB \/ 128 MB/ }),
    );
    expect(screen.getByText("请求体内存占用")).toBeTruthy();
    expect(screen.getByText("异步审核并发")).toBeTruthy();
    expect(screen.getByText("服务内存占用")).toBeTruthy();

    // Clickable dependency links route to exact settings sections & classifier failure drilldown
    expect(
      screen.getByRole("link", { name: /PostgreSQL/ }).getAttribute("href"),
    ).toBe("/settings?section=storage");
    expect(
      screen.getByRole("link", { name: /审核缓存/ }).getAttribute("href"),
    ).toBe("/settings?section=cache");
    expect(
      screen.getByRole("link", { name: /Jev 分类器/ }).getAttribute("href"),
    ).toBe("/settings?section=classifier");
    expect(
      screen.getByRole("link", { name: /上游网关/ }).getAttribute("href"),
    ).toBe("/settings?section=upstream");
    expect(
      screen.getByRole("link", { name: /最近故障：调用超时/ }).getAttribute("href"),
    ).toBe("/events?kind=failure&error_kind=classifier_timeout");

    // 主 Redis intentionally stays non-clickable (no Redis settings section)
    expect(screen.getByText("主 Redis").closest("a")).toBeNull();

    // Click live upstream probe button -> probes without navigating away
    fireEvent.click(
      screen.getByRole("button", { name: "探测上游连通性并测速" }),
    );
    await waitFor(() => {
      expect(endpoints.probeUpstream).toHaveBeenCalledTimes(1);
      expect(screen.getByText("54 ms")).toBeTruthy();
    });
    expect(screen.queryByText("SETTINGS_DESTINATION")).toBeNull();
  });

  it("shows clean empty states instead of blank charts when analytics has no traffic", async () => {
    vi.mocked(endpoints.getAnalytics).mockResolvedValue({
      ...sampleAnalytics,
      folded_total: 0,
      traffic: [],
      distributions: [],
      scenes: [],
      errors: [],
      latency_histogram: [],
    });
    vi.mocked(endpoints.getRiskSources).mockResolvedValue({
      keys: [],
      ips: [],
    });

    renderDashboard({ policy: { ...samplePolicy, review_api_enabled: false } });

    await waitFor(() => {
      expect(screen.getByText("当前时段暂无流量数据")).toBeTruthy();
    });
    expect(screen.getByText("暂无延迟分布样本")).toBeTruthy();
    expect(screen.getByText("当前时段无场景命中")).toBeTruthy();
    expect(screen.queryByText("审核 API")).toBeNull();
  });

  it("hides 0 ms on unprobed upstream & unmeasured classifier, shows < 1 ms on ok PG/Redis, and uses sky badge for info-only diagnosis", async () => {
    renderDashboard({
      runtime: {
        ...sampleRuntime,
        health_score: 100,
        diagnosis: [
          {
            severity: "info",
            title: "上游尚未探活",
            impact: "建议点击测速确认连通性",
            action: "立即探测",
          },
        ],
        dependencies: {
          postgres: { status: "ok", latency_ms: 0 },
          redis: { status: "ok", latency_ms: 0 },
          review_cache: { status: "ok", keys: 10, hit_rate: 0.5 },
          classifier: { status: "ok", latency_ms: 0 },
          upstream: { status: "unknown", latency_ms: 0 },
        },
      },
    });

    await waitFor(() => {
      expect(screen.getByText("PostgreSQL")).toBeTruthy();
    });

    // Confirmed ok PG/Redis with 0ms render "< 1 ms"; NEVER raw "0 ms"
    expect(screen.getAllByText("< 1 ms")).toHaveLength(2);
    expect(screen.queryByText("0 ms")).toBeNull();

    // Info-only diagnosis badge on 100/100 ring uses bg-sky-500 (not bg-amber-500)
    const ringBtn = screen.getByRole("button", { name: /系统健康评分 100 分/ });
    expect(ringBtn.querySelector(".bg-sky-500")).toBeTruthy();
    expect(ringBtn.querySelector(".bg-amber-500")).toBeNull();
  });

  it("auto-expands guardrails when any exceeds 50% and omits '/ 无限制' and '0 B' formatting", async () => {
    renderDashboard({
      runtime: {
        ...sampleRuntime,
        guardrails: {
          ...sampleRuntime.guardrails!,
          in_flight_body_bytes: 0,
          max_in_flight_body_bytes: 536870912,
          review_active: 40,
          async_review_concurrency: 64,
          heap_alloc_bytes: 8692695,
          go_mem_limit_bytes: 0,
        },
      },
    });

    await waitFor(() => {
      expect(screen.getByText("请求体内存占用")).toBeTruthy();
    });

    expect(screen.getByText("0 / 512 MB")).toBeTruthy();
    expect(screen.getByText("服务内存占用")).toBeTruthy();
    expect(screen.getByText("8.29 MB")).toBeTruthy();
    expect(screen.queryByText(/无限制/)).toBeNull();
  });

  it("computes delta, folded totals, granularity, and empty-traffic null latency percentiles in dashboardUtils", () => {
    expect(computeTotalDelta(125, 100)).toEqual({
      value: "+25.0%",
      direction: "up",
      sentiment: "neutral",
    });
    expect(computeTotalDelta(50, 100)).toEqual({
      value: "-50.0%",
      direction: "down",
      sentiment: "neutral",
    });
    expect(resolveFoldedTotal(sampleAnalytics)).toBe(19);
    expect(deriveAnalyticsGranularity(0.25)).toBe("1m");
    expect(deriveAnalyticsGranularity(1)).toBe("1m");
    expect(deriveAnalyticsGranularity(6)).toBe("5m");
    expect(deriveAnalyticsGranularity(24)).toBe("1h");
    expect(deriveAnalyticsGranularity(168)).toBe("1d");
    expect(deriveAnalyticsGranularity(720)).toBe("1d");

    // M8: all-zero percentiles when traffic total === 0 resolve to null ("—")
    expect(
      resolveLatencyPercentiles({
        ...sampleAnalytics,
        traffic: [],
        distributions: [],
        latency_percentiles: { p50: 0, p95: 0, p99: 0, avg: 0, max: 0 },
      }),
    ).toEqual({ p50: null, p95: null, p99: null, avg: null, max: null });
  });
});
