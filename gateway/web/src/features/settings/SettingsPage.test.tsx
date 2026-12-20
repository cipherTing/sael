import { useState } from "react";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, useLocation } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import { toast } from "sonner";
import { APIError } from "@/api/client";
import type {
  AdminAuditLogsResponse,
  AdminSessionsResponse,
  AlertConfig,
  AlertEventsResponse,
  AlertTestResult,
  JevConfig,
  PolicyPatch,
  PolicyResponse,
  PolicyTestResult,
  ReviewCacheStatus,
  RuntimeStatus,
  UpstreamConfig,
  UpstreamProbeResult,
} from "@/api/types";
import {
  ConsoleContext,
  type ConsoleContextValue,
} from "@/layout/ConsoleContext";
import SettingsPage from "./SettingsPage";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const jsonResponse = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });

const BASE_POLICY: PolicyResponse = {
  enabled: true,
  review_api_enabled: false,
  scenes: [
    {
      id: "s1",
      name: "高危拦截",
      conditions: [{ question: "cyber_abuse", threshold: 0.6 }],
      match: "any",
      action: "block",
      review_mode: "blocking",
    },
  ],
  preview_chars: 120,
  retention_days: 30,
  trusted_key_idle_days: 30,
  updated_at: "2026-12-20T09:00:00Z",
  questions: [
    { key: "cyber_abuse", type: "noul", max: 1 },
    { key: "sexual", type: "score", max: 3 },
  ],
};

const BASE_RUNTIME: RuntimeStatus = {
  classifier: "error",
  classifier_mode: "in_process",
  last_checked_at: "2026-12-20T09:10:05Z",
  last_error_kind: "classifier_timeout",
  last_error_at: "2026-12-20T09:12:30Z",
  dependencies: {
    postgres: { status: "ok", latency_ms: 4 },
    redis: { status: "ok", latency_ms: 2 },
    review_cache: { status: "ok", keys: 120, hit_rate: 0.75 },
    classifier: {
      status: "error",
      last_checked_at: "2026-12-20T09:10:05Z",
      last_error_kind: "classifier_timeout",
      last_error_at: "2026-12-20T09:12:30Z",
    },
    upstream: { status: "ok", latency_ms: 42 },
  },
};

function LocationSpy() {
  const loc = useLocation();
  return (
    <div data-testid="location-spy">
      {loc.pathname}
      {loc.search}
    </div>
  );
}

type RenderOptions = {
  initialEntry?: string;
  policy?: PolicyResponse;
  runtime?: RuntimeStatus;
  savePolicy?: (patch: PolicyPatch) => Promise<PolicyResponse>;
  reloadPolicy?: () => Promise<void>;
  reloadRuntime?: () => Promise<void>;
};

function renderSettings(opts: RenderOptions = {}) {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false, staleTime: 0 },
    },
  });

  const savePolicySpy = vi.fn(
    opts.savePolicy ??
      (async (patch: PolicyPatch) => ({
        ...(opts.policy ?? BASE_POLICY),
        ...patch,
        updated_at: "2026-12-20T09:30:00Z",
      })),
  );
  const reloadPolicySpy = vi.fn(opts.reloadPolicy ?? (async () => {}));
  const reloadRuntimeSpy = vi.fn(opts.reloadRuntime ?? (async () => {}));

  function Wrapper() {
    const [policyState, setPolicyState] = useState<PolicyResponse>(
      opts.policy ?? BASE_POLICY,
    );
    const ctx: ConsoleContextValue = {
      policy: policyState,
      runtime: opts.runtime ?? BASE_RUNTIME,
      savePolicy: async (patch) => {
        const next = await savePolicySpy(patch);
        setPolicyState(next);
        return next;
      },
      reloadPolicy: async () => {
        await reloadPolicySpy();
      },
      reloadRuntime: async () => {
        await reloadRuntimeSpy();
      },
    };
    return (
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={[opts.initialEntry ?? "/settings"]}>
          <ConsoleContext.Provider value={ctx}>
            <SettingsPage />
            <LocationSpy />
          </ConsoleContext.Provider>
        </MemoryRouter>
      </QueryClientProvider>
    );
  }

  const utils = render(<Wrapper />);
  return {
    ...utils,
    queryClient,
    savePolicySpy,
    reloadPolicySpy,
    reloadRuntimeSpy,
  };
}

function stubDefaultFetch(
  overrides?: (
    url: string,
    init?: RequestInit,
  ) => Response | Promise<Response> | undefined,
) {
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input.toString();
    const custom = overrides?.(url, init);
    if (custom !== undefined) return custom;

    if (url === "/admin/upstream") {
      return jsonResponse({
        base_url: "https://api.openai.com",
        updated_at: "2026-12-20T08:00:00Z",
      } satisfies UpstreamConfig);
    }
    if (url === "/admin/access") {
      return jsonResponse({
        ingress_listen: ":8080",
        ingress_url: "https://gateway.sael.dev",
        endpoints: [
          { id: "openai_chat", name: "Chat Completions", path: "/v1/chat/completions" },
        ],
      });
    }
    if (url === "/admin/version") {
      return jsonResponse({
        current_version: "v1.4.0",
        revision: "abcdef123456",
        latest_version: "v1.4.0",
        update_available: false,
      });
    }
    if (url === "/admin/jev") {
      return jsonResponse({
        base_url: "https://jev.internal/v1",
        model: "jev-guard-v1",
        api_key_set: true,
        timeout_ms: 5000,
        max_input_chars: 28000,
        updated_at: "2026-12-20T08:00:00Z",
      } satisfies JevConfig);
    }
    if (url === "/admin/review-cache") {
      return jsonResponse({
        ttl_days: 7,
        max_bytes: 256 * 1024 * 1024,
        available: true,
        used_bytes: 64 * 1024 * 1024,
        effective_max_bytes: 256 * 1024 * 1024,
        entries: 1250,
        lookups: 1000,
        hits: 820,
      } satisfies ReviewCacheStatus);
    }
    if (url === "/admin/alerts/config") {
      return jsonResponse({
        enabled: true,
        webhook_url: "https://hooks.example.com/sael",
        has_secret: true,
        on_classifier_error: true,
        on_spool_fallback: true,
        on_block_spike: false,
        block_spike_threshold: 50,
        cooldown_seconds: 300,
      } satisfies AlertConfig);
    }
    if (url === "/admin/alerts/events") {
      return jsonResponse({ items: [] } satisfies AlertEventsResponse);
    }
    if (url === "/admin/sessions") {
      return jsonResponse({ items: [] } satisfies AdminSessionsResponse);
    }
    if (url.startsWith("/admin/audit-logs")) {
      return jsonResponse({
        items: [],
        has_more: false,
        total: 0,
      } satisfies AdminAuditLogsResponse);
    }
    return jsonResponse({});
  });

  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

describe("SettingsPage & Domain Sections", () => {
  it("syncs horizontal TabsList domain navigation with ?section=... query parameter", async () => {
    stubDefaultFetch();
    renderSettings({ initialEntry: "/settings" });

    // Defaults to upstream section with compact PageHeader (no verbose description)
    expect(await screen.findByRole("heading", { name: "上游服务地址" })).toBeTruthy();
    expect(screen.queryByText(/按运维域管理上游代理接入/)).toBeNull();
    expect(screen.getByTestId("location-spy").textContent).toBe("/settings");

    // Switch via horizontal TabsList (Radix activates tabs on mouseDown)
    const tablist = screen.getByRole("tablist", { name: "系统管理分组" });
    const classifierTab = within(tablist).getByRole("tab", {
      name: /分类器诊断/,
    });
    fireEvent.mouseDown(classifierTab, { button: 0, ctrlKey: false });
    fireEvent.click(classifierTab);

    expect(screen.getByTestId("location-spy").textContent).toBe(
      "/settings?section=classifier",
    );
    expect(await screen.findByText("分类器连接参数")).toBeTruthy();

    // Switch to alerts section
    const alertsTab = within(tablist).getByRole("tab", { name: /监控与告警/ });
    fireEvent.mouseDown(alertsTab, { button: 0, ctrlKey: false });
    fireEvent.click(alertsTab);
    expect(screen.getByTestId("location-spy").textContent).toBe(
      "/settings?section=alerts",
    );
    expect(await screen.findByText("Webhook 告警推送")).toBeTruthy();
  });

  it("preserves unsaved UpstreamSection edits across refetch, collapses endpoints, formats devel footer, and probes without duplicate URL box", async () => {
    let upstreamFetchCount = 0;
    const probeResponse: UpstreamProbeResult = {
      ok: true,
      url: "https://api.openai.com",
      status_code: 200,
      latency_ms: 83.4,
      probed_at: "2026-12-20T09:35:00Z",
    };

    stubDefaultFetch((url, init) => {
      if (url === "/admin/upstream" && (!init?.method || init.method === "GET")) {
        upstreamFetchCount += 1;
        return jsonResponse({
          base_url:
            upstreamFetchCount === 1
              ? "https://api.openai.com"
              : "https://remote-changed.example.com",
          updated_at: "2026-12-20T09:00:00Z",
        });
      }
      if (url === "/admin/upstream/probe" && init?.method === "POST") {
        return jsonResponse(probeResponse);
      }
      if (url === "/admin/version") {
        return jsonResponse({
          current_version: "(devel)",
          revision: "abcdef123456",
        });
      }
      return undefined;
    });

    const { queryClient } = renderSettings({
      initialEntry: "/settings?section=upstream",
    });

    const input = (await screen.findByLabelText("上游服务地址")) as HTMLInputElement;
    await waitFor(() => expect(input.value).toBe("https://api.openai.com"));

    // Endpoints are collapsed inside <details>
    expect(await screen.findByText("支持协议路径 (1)")).toBeTruthy();
    const details = screen.getByText("支持协议路径 (1)").closest("details");
    expect(details?.open).toBe(false);

    // 1-line version footer translates "(devel)" to "开发构建"
    expect(await screen.findByText("开发构建")).toBeTruthy();
    expect(screen.queryByText("(devel)")).toBeNull();

    // User edits input -> dirty guard becomes active
    fireEvent.change(input, {
      target: { value: "https://my-unsaved-relay.example.com" },
    });
    expect(input.value).toBe("https://my-unsaved-relay.example.com");

    // Trigger a background refetch returning a different server base_url
    await queryClient.refetchQueries({ queryKey: ["upstream"] });
    expect(upstreamFetchCount).toBeGreaterThanOrEqual(2);
    // Dirty guard MUST prevent wiping user's unsaved edits!
    expect(input.value).toBe("https://my-unsaved-relay.example.com");

    // 1-Click Live Probe (without duplicate 探测地址 box)
    fireEvent.click(screen.getByRole("button", { name: "实时探活测速" }));
    expect(await screen.findByText("探活成功")).toBeTruthy();
    expect(screen.getByText("HTTP 200")).toBeTruthy();
    expect(screen.getByText("83.4 ms")).toBeTruthy();
    expect(screen.queryByText("探测地址")).toBeNull();
  });

  it("collapses ClassifierSection status to 1 line, hides raw codes, and tests connection inline with lightweight probe", async () => {
    const capturedBodies: Array<Record<string, unknown>> = [];
    const testRes: PolicyTestResult = {
      scores: [{ question: "cyber_abuse", type: "noul", value: 0.12 }],
      decision: { action: "allow", hits: [] },
      policy_ready: true,
      classifier_ms: 142,
    };

    stubDefaultFetch((url, init) => {
      if (url === "/admin/jev/test" && init?.method === "POST") {
        capturedBodies.push(JSON.parse(String(init.body)) as Record<string, unknown>);
        return jsonResponse(testRes);
      }
      return undefined;
    });

    renderSettings({ initialEntry: "/settings?section=classifier" });

    // Single-line status metadata & Chinese error strip (no raw in_process / classifier_timeout text)
    expect(await screen.findByText("进程内 SDK")).toBeTruthy();
    expect(screen.queryByText("in_process")).toBeNull();
    expect(screen.getByText("调用超时")).toBeTruthy();
    expect(screen.queryByText("classifier_timeout")).toBeNull();
    expect(screen.queryByText("在线连通测试台")).toBeNull();
    expect(screen.queryByText(/Unicode 码点/)).toBeNull();

    // Clean field labels
    const baseUrlInput = (await screen.findByLabelText(
      "分类器接口地址",
    )) as HTMLInputElement;
    expect(screen.getByLabelText("分类器模型")).toBeTruthy();
    expect(screen.getByLabelText("单次送审上限（字）")).toBeTruthy();
    await waitFor(() =>
      expect(baseUrlInput.value).toBe("https://jev.internal/v1"),
    );

    // Lightweight probe button beside 保存配置 sends "hello" and renders inline OK + latency
    fireEvent.click(screen.getByRole("button", { name: "测试连接" }));
    expect(await screen.findByText("连接正常")).toBeTruthy();
    expect(screen.getByText("142 ms")).toBeTruthy();
    expect(capturedBodies[0]?.text).toBe("hello");

    // Base URL change shows inline security hint requiring explicit API key
    expect(
      screen.queryByText(/修改分类器地址时必须显式提供新的 API Key/),
    ).toBeNull();
    fireEvent.change(baseUrlInput, {
      target: { value: "https://jev-new.internal/v1" },
    });
    expect(
      screen.getByText(/修改分类器地址时必须显式提供新的 API Key/),
    ).toBeTruthy();
  });

  it("hides ClassifierSection error strip when lastErrorKind is absent and shows inline failure on probe error", async () => {
    vi.spyOn(toast, "error").mockImplementation(() => "id");
    stubDefaultFetch((url, init) => {
      if (url === "/admin/jev/test" && init?.method === "POST") {
        return new Response(JSON.stringify({ error: "上游鉴权失败" }), {
          status: 502,
          headers: { "Content-Type": "application/json" },
        });
      }
      return undefined;
    });

    const healthyRuntime: RuntimeStatus = {
      ...BASE_RUNTIME,
      classifier: "ok",
      last_error_kind: undefined,
      last_error_at: undefined,
      dependencies: BASE_RUNTIME.dependencies
        ? {
            ...BASE_RUNTIME.dependencies,
            classifier: {
              status: "ok",
              last_checked_at: "2026-12-20T09:10:05Z",
            },
          }
        : undefined,
    };

    renderSettings({
      initialEntry: "/settings?section=classifier",
      runtime: healthyRuntime,
    });

    expect(await screen.findByText("运行正常")).toBeTruthy();
    expect(screen.queryByText(/最近异常/)).toBeNull();

    const baseUrlInput = (await screen.findByLabelText(
      "分类器接口地址",
    )) as HTMLInputElement;
    await waitFor(() =>
      expect(baseUrlInput.value).toBe("https://jev.internal/v1"),
    );

    fireEvent.click(screen.getByRole("button", { name: "测试连接" }));
    expect(await screen.findByText("连接失败")).toBeTruthy();
    expect(screen.getByText("上游鉴权失败")).toBeTruthy();
  });

  it("shows ErrorState with retry on 503 in CacheSection, uses 3 KPI cards + MB/GB units, saves only ttl_days & max_bytes, and guards header purge", async () => {
    let failFirst = true;
    let putBody: Record<string, unknown> | null = null;
    let purgeCalled = false;

    stubDefaultFetch((url, init) => {
      if (url === "/admin/review-cache" && (!init?.method || init.method === "GET")) {
        if (failFirst) {
          return new Response("审核缓存未配置", { status: 503 });
        }
        return jsonResponse({
          ttl_days: 7,
          max_bytes: 256 * 1024 * 1024,
          available: true,
          used_bytes: 32 * 1024 * 1024,
          effective_max_bytes: 256 * 1024 * 1024,
          entries: 88,
          lookups: 200,
          hits: 150,
        } satisfies ReviewCacheStatus);
      }
      if (url === "/admin/review-cache" && init?.method === "PUT") {
        putBody = JSON.parse(String(init.body)) as Record<string, unknown>;
        return jsonResponse({
          ttl_days: Number(putBody.ttl_days),
          max_bytes: Number(putBody.max_bytes),
          available: true,
          used_bytes: 32 * 1024 * 1024,
          effective_max_bytes: Number(putBody.max_bytes),
          entries: 88,
          lookups: 200,
          hits: 150,
        } satisfies ReviewCacheStatus);
      }
      if (url === "/admin/review-cache/purge" && init?.method === "POST") {
        purgeCalled = true;
        return jsonResponse({ purged: 88 });
      }
      return undefined;
    });

    renderSettings({ initialEntry: "/settings?section=cache" });

    // 503 MUST render ErrorState with retry button
    expect(
      await screen.findByText(/审核缓存未配置或暂不可用/),
    ).toBeTruthy();
    const retryBtn = screen.getByRole("button", { name: "重试" });

    // Retry recovers cleanly
    failFirst = false;
    fireEvent.click(retryBtn);

    expect(await screen.findByText("75%")).toBeTruthy();
    expect(screen.getByText("缓存条目数")).toBeTruthy();
    expect(screen.queryByText("缓存运行状态")).toBeNull();
    expect(screen.queryByText("缓存已启用")).toBeNull();
    expect(screen.queryByText(/MiB/)).toBeNull();
    expect(screen.queryByText("一键清空全部审核缓存")).toBeNull();

    // Update capacity preset to 512 MB and save -> verify DisallowUnknownFields contract
    fireEvent.click(screen.getByRole("button", { name: "512 MB" }));
    expect(screen.getByRole("button", { name: "1 GB" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "保存缓存配置" }));

    await waitFor(() => expect(putBody).not.toBeNull());
    expect(putBody).toEqual({
      ttl_days: 7,
      max_bytes: 512 * 1024 * 1024,
    });
    expect("enabled" in (putBody ?? {})).toBe(false);

    // Header 清空缓存 button requires ConfirmDialog
    fireEvent.click(screen.getByRole("button", { name: "清空缓存" }));
    expect(await screen.findByText("确认清空全部审核缓存？")).toBeTruthy();
    expect(purgeCalled).toBe(false);

    fireEvent.click(screen.getByRole("button", { name: "确认清空缓存" }));
    await waitFor(() => expect(purgeCalled).toBe(true));
  });

  it("unifies disable confirmation copy, caps idle days to 3650, removes poster/table leak, and saves StorageSection", async () => {
    stubDefaultFetch();
    const { savePolicySpy } = renderSettings({
      initialEntry: "/settings?section=storage",
    });

    // No 40%/60% poster, no raw audit_events table name, no redundant switch status badge
    expect(screen.queryByText(/audit_events/)).toBeNull();
    expect(screen.queryByText(/首尾折叠策略说明/)).toBeNull();
    expect(screen.queryByText(/106,751/)).toBeNull();
    expect(screen.queryByText("已开启")).toBeNull();
    expect(screen.queryByText("运行中")).toBeNull();

    // Global moderation master switch OFF unifies 审核 terminology
    const masterSwitch = screen.getByRole("switch", {
      name: "全局安全审核总开关",
    });
    fireEvent.click(masterSwitch);

    expect(await screen.findByText("确认关闭全局安全审核？")).toBeTruthy();
    const confirmBtn = screen.getByRole("button", {
      name: "确认关闭全局审核",
    }) as HTMLButtonElement;
    expect(confirmBtn.disabled).toBe(true);

    const phraseInput = screen.getByLabelText("输入确认口令 关闭全局审核");
    fireEvent.change(phraseInput, { target: { value: "关闭全局审核" } });
    expect(confirmBtn.disabled).toBe(false);

    fireEvent.click(confirmBtn);
    await waitFor(() =>
      expect(savePolicySpy).toHaveBeenCalledWith({
        enabled: false,
        expected_updated_at: "2026-12-20T09:00:00Z",
      }),
    );

    // Idle days rejects > 3650 (Go ns overflow fix)
    const idleInput = screen.getByLabelText(
      "可信凭证闲置回收（天）",
    ) as HTMLInputElement;
    expect(idleInput.max).toBe("3650");
    fireEvent.change(idleInput, { target: { value: "3651" } });
    fireEvent.click(screen.getByRole("button", { name: "保存存储与保留配置" }));
    expect(
      await screen.findByText("可信凭证闲置回收天数须为 1–3,650 之间的整数"),
    ).toBeTruthy();

    // Update retention_days, preview_chars, and valid idle days and save
    const retentionInput = screen.getByLabelText("数据保留天数");
    const previewInput = screen.getByLabelText("摘要保留字数");
    fireEvent.change(retentionInput, { target: { value: "90" } });
    fireEvent.change(previewInput, { target: { value: "0" } });
    fireEvent.change(idleInput, { target: { value: "30" } });

    fireEvent.click(screen.getByRole("button", { name: "保存存储与保留配置" }));

    await waitFor(() =>
      expect(savePolicySpy).toHaveBeenLastCalledWith({
        retention_days: 90,
        preview_chars: 0,
        trusted_key_idle_days: 30,
        expected_updated_at: "2026-12-20T09:30:00Z",
      }),
    );
  });

  it("handles 409 optimistic concurrency conflict cleanly in StorageSection", async () => {
    stubDefaultFetch();
    vi.spyOn(toast, "error").mockImplementation(() => "id");
    const { reloadPolicySpy } = renderSettings({
      initialEntry: "/settings?section=storage",
      savePolicy: async () => {
        throw new APIError(409, "策略已被其他管理员修改", undefined, "conflict");
      },
    });

    const retentionInput = screen.getByLabelText("数据保留天数");
    fireEvent.change(retentionInput, { target: { value: "45" } });
    fireEvent.click(screen.getByRole("button", { name: "保存存储与保留配置" }));

    expect(await screen.findByText("检测到策略版本冲突")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "载入线上最新配置" }));
    await waitFor(() => expect(reloadPolicySpy).toHaveBeenCalledTimes(1));
  });

  it("triggers testAlertWebhook with unsaved draft, unifies labels, and demotes Prometheus URL bar without raw preview modal", async () => {
    const testResult: AlertTestResult = {
      ok: true,
      status_code: 204,
      latency_ms: 46.2,
    };
    let capturedTestBody: Record<string, unknown> | null = null;

    stubDefaultFetch((url, init) => {
      if (url === "/admin/alerts/test" && init?.method === "POST") {
        capturedTestBody = init.body
          ? (JSON.parse(String(init.body)) as Record<string, unknown>)
          : null;
        return jsonResponse(testResult);
      }
      if (url === "/admin/alerts/events") {
        return jsonResponse({
          items: [
            {
              id: 1,
              time: "2026-12-20T09:20:00Z",
              kind: "spool_fallback",
              severity: "info",
              title: "进入本地暂存",
              message: "数据库恢复后自动回放",
              delivered: false,
              error: "timeout",
            },
          ],
        } satisfies AlertEventsResponse);
      }
      return undefined;
    });

    renderSettings({ initialEntry: "/settings?section=alerts" });
    const webhookInput = (await screen.findByLabelText(
      "Webhook URL",
    )) as HTMLInputElement;
    await waitFor(() =>
      expect(webhookInput.value).toBe("https://hooks.example.com/sael"),
    );

    // Switch moved to card header, no redundant badge or raw /metrics modal
    expect(screen.getByRole("switch", { name: "启用 Webhook 告警通知" })).toBeTruthy();
    expect(screen.queryByText("推送已启用")).toBeNull();
    expect(screen.queryByRole("button", { name: "实时预览" })).toBeNull();
    expect(screen.getByLabelText("拦截飙升阈值（次/分钟）")).toBeTruthy();
    expect(screen.getByText("单分钟拦截数超过阈值")).toBeTruthy();
    expect(screen.getByText("数据库异常时启用本地暂存，避免记录丢失")).toBeTruthy();

    // Unified severity & delivery labels
    expect(await screen.findByText("提示")).toBeTruthy();
    expect(screen.getByText("发送失败")).toBeTruthy();

    // Compact Prometheus URL bar + collapsible YAML example
    expect(screen.getByText("指标采集地址")).toBeTruthy();
    const promDetails = screen
      .getByText("Prometheus 采集配置示例")
      .closest("details");
    expect(promDetails?.open).toBe(false);

    // Edit unsaved draft URL & secret before clicking test button
    fireEvent.change(webhookInput, {
      target: { value: "https://draft-hooks.example.com/alert" },
    });
    fireEvent.change(screen.getByLabelText("HMAC 签名密钥（可选）"), {
      target: { value: "draft-hmac-secret" },
    });

    // Send test alert webhook -> must transmit draft URL & secret
    fireEvent.click(screen.getByRole("button", { name: "发送测试告警" }));
    expect(await screen.findByText("测试告警已送达")).toBeTruthy();
    expect(capturedTestBody).toEqual({
      webhook_url: "https://draft-hooks.example.com/alert",
      secret: "draft-hmac-secret",
    });
    expect(screen.getByText("HTTP 204")).toBeTruthy();
    expect(screen.getByText("耗时 46.2 ms")).toBeTruthy();
  });

  it("filters audit logs and revokes non-current admin session via ConfirmDialog in AuditAndSessionsSection", async () => {
    const auditRequests: string[] = [];
    const revokedIds: string[] = [];

    stubDefaultFetch((url, init) => {
      if (url === "/admin/sessions" && (!init?.method || init.method === "GET")) {
        return jsonResponse({
          items: [
            {
              id: "sess-current",
              client_ip: "10.0.0.1",
              user_agent: "Mozilla/5.0 (Macintosh) Chrome/131.0",
              created_at: "2026-12-20T08:00:00Z",
              expires_at: "2027-01-19T08:00:00Z",
              current: true,
            },
            {
              id: "sess-other",
              client_ip: "10.0.0.88",
              user_agent: "Mozilla/5.0 (Windows) Firefox/133.0",
              created_at: "2026-12-19T12:00:00Z",
              expires_at: "2027-01-18T12:00:00Z",
              current: false,
            },
          ],
        } satisfies AdminSessionsResponse);
      }
      if (url === "/admin/sessions/sess-other" && init?.method === "DELETE") {
        revokedIds.push("sess-other");
        return jsonResponse({ revoked: true });
      }
      if (url.startsWith("/admin/audit-logs")) {
        auditRequests.push(url);
        const isFiltered = url.includes("search=upstream");
        return jsonResponse({
          items: isFiltered
            ? [
                {
                  id: 2,
                  time: "2026-12-20T09:15:00Z",
                  actor: "admin",
                  action: "upstream.update",
                  target_type: "upstream",
                  target_id: "default",
                  summary: "更新上游地址为 https://api.openai.com",
                  client_ip: "10.0.0.1",
                  status: "ok",
                },
              ]
            : [
                {
                  id: 1,
                  time: "2026-12-20T09:00:00Z",
                  actor: "admin",
                  action: "policy.update",
                  target_type: "policy",
                  target_id: "default",
                  summary: "更新审查策略",
                  client_ip: "10.0.0.1",
                  status: "ok",
                },
              ],
          has_more: false,
          total: 1,
        } satisfies AdminAuditLogsResponse);
      }
      return undefined;
    });

    renderSettings({ initialEntry: "/settings?section=audit" });

    // Current session shows badge, hides raw Mozilla UA behind title tooltip, and has no revoke button
    expect(await screen.findByText("当前会话")).toBeTruthy();
    const chromeLabel = screen.getByText("Chrome · macOS");
    expect(chromeLabel.getAttribute("title")).toBe(
      "Mozilla/5.0 (Macintosh) Chrome/131.0",
    );
    expect(screen.queryByText(/Mozilla\/5\.0/)).toBeNull();
    expect(screen.getByText("10.0.0.88")).toBeTruthy();
    const revokeButtons = screen.getAllByRole("button", { name: "强制下线" });
    expect(revokeButtons).toHaveLength(1);

    // Revoke non-current session guarded by ConfirmDialog
    fireEvent.click(revokeButtons[0]);
    expect(await screen.findByText("确认强制下线该管理员会话？")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "确认强制下线" }));
    await waitFor(() => expect(revokedIds).toEqual(["sess-other"]));

    // Filter audit logs by keyword
    expect(await screen.findByText("更新审查策略")).toBeTruthy();
    const searchInput = screen.getByLabelText("搜索审计日志");
    fireEvent.change(searchInput, { target: { value: "upstream" } });

    expect(
      await screen.findByText("更新上游地址为 https://api.openai.com"),
    ).toBeTruthy();
    expect(auditRequests.some((u) => u.includes("search=upstream"))).toBe(true);

    // Inline × clear button appears when search is non-empty and clears back to unfiltered logs
    const clearBtn = screen.getByRole("button", { name: "清空审计日志搜索" });
    fireEvent.click(clearBtn);
    expect((searchInput as HTMLInputElement).value).toBe("");
    expect(await screen.findByText("更新审查策略")).toBeTruthy();
  });

  it("renders Chinese target labels, hides redundant single-fact snapshots, and displays pure Chinese diffs without raw JSON toggle", async () => {
    const writeTextMock = vi.fn(async () => {});
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText: writeTextMock },
      configurable: true,
    });

    stubDefaultFetch((url) => {
      if (url.startsWith("/admin/audit-logs")) {
        return jsonResponse({
          items: [
            {
              id: 101,
              time: "2026-12-20T09:20:00Z",
              actor: "admin",
              action: "alert_config.update",
              target_type: "alert_config",
              target_id: "default",
              summary: "更新 Webhook 告警配置",
              client_ip: "10.0.0.1",
              status: "ok",
              before_json: {
                enabled: true,
                webhook_url: "https://old.example.com/hook",
                cooldown_seconds: 300,
              },
              after_json: {
                enabled: true,
                webhook_url: "https://new.example.com/hook",
                cooldown_seconds: 600,
                on_block_spike: true,
              },
            },
            {
              id: 102,
              time: "2026-12-20T09:18:00Z",
              actor: "admin",
              action: "review_api_key.create",
              target_type: "review_api_key",
              target_id: "rak_new",
              summary: "新建密钥「新业务通道」",
              client_ip: "10.0.0.1",
              status: "ok",
              after_json: {
                id: "rak_new",
                name: "新业务通道",
              },
            },
            {
              id: 103,
              time: "2026-12-20T09:10:00Z",
              actor: "admin",
              action: "review_cache.purge",
              target_type: "review_cache",
              target_id: "default",
              summary: "清空 88 条审核缓存",
              client_ip: "10.0.0.1",
              status: "ok",
              after_json: {
                purged: 88,
              },
            },
            {
              id: 104,
              time: "2026-12-20T09:05:00Z",
              actor: "admin",
              action: "policy.update",
              target_type: "policy",
              target_id: "default",
              summary: "更新审核策略",
              client_ip: "10.0.0.1",
              status: "ok",
              before_json: {
                enabled: true,
                scenes: [],
              },
              after_json: {
                enabled: false,
                scenes: [
                  {
                    id: "scene_1",
                    name: "色情拦截",
                    match: "any",
                    action: "block",
                    review_mode: "blocking",
                    enabled: true,
                    conditions: [
                      { question: "sexual", threshold: 2, record_only: false },
                    ],
                  },
                ],
              },
            },
            {
              id: 105,
              time: "2026-12-20T09:02:00Z",
              actor: "admin",
              action: "trusted_key.note",
              target_type: "trusted_key",
              target_id: "0faa9e1234567890abcdef",
              summary: "更新凭证备注",
              client_ip: "10.0.0.1",
              status: "ok",
              after_json: {
                sample_rate: 30,
                deleted_keys: 2,
                note: "内部评测通道",
              },
            },
          ],
          has_more: false,
          total: 5,
        } satisfies AdminAuditLogsResponse);
      }
      return undefined;
    });

    renderSettings({ initialEntry: "/settings?section=audit" });
    expect(await screen.findByText("更新 Webhook 告警配置")).toBeTruthy();

    // 11-type AUDIT_TARGET_LABELS map raw target_type:id to human Chinese while preserving copy & tooltip
    const auditTable = screen.getByText("更新 Webhook 告警配置").closest("table")!;
    expect(within(auditTable).getByText("告警配置")).toBeTruthy();
    expect(within(auditTable).getByText("审核缓存")).toBeTruthy();
    expect(within(auditTable).getByText("全局策略")).toBeTruthy();
    const trustedTarget = within(auditTable).getByText("可信凭证 · 0faa9e…");
    expect(trustedTarget.getAttribute("title")).toBe(
      "trusted_key:0faa9e1234567890abcdef",
    );

    // review_cache.purge single-fact snapshot (88 already in summary) MUST skip 查看变更 (4 out of 5 rows)
    const expandButtons = screen.getAllByRole("button", { name: "查看变更" });
    expect(expandButtons).toHaveLength(4);

    // Clicking the target CopyButton must NOT expand the row and copies raw target
    fireEvent.click(
      screen.getByRole("button", { name: "复制目标对象 告警配置" }),
    );
    expect(screen.queryByTestId("audit-diff-panel-101")).toBeNull();
    expect(writeTextMock).toHaveBeenCalledWith("alert_config:default");

    // Default expanded view renders pure Chinese field diffs — ZERO <pre> JSON blocks & NO 原始快照 button!
    fireEvent.click(expandButtons[0]);
    const panel = await screen.findByTestId("audit-diff-panel-101");
    expect(panel.querySelectorAll("pre")).toHaveLength(0);
    expect(within(panel).queryByRole("button", { name: "原始快照" })).toBeNull();
    expect(within(panel).getByText("变更对比")).toBeTruthy();
    expect(within(panel).getByText("共 3 处变动")).toBeTruthy();

    const webhookItem = within(panel).getByTestId("audit-diff-item-webhook_url");
    expect(within(webhookItem).getByText("Webhook 地址")).toBeTruthy();
    expect(
      within(webhookItem).getByText("https://old.example.com/hook"),
    ).toBeTruthy();
    expect(
      within(webhookItem).getByText("https://new.example.com/hook"),
    ).toBeTruthy();

    const cooldownItem = within(panel).getByTestId(
      "audit-diff-item-cooldown_seconds",
    );
    expect(within(cooldownItem).getByText("告警冷却时间")).toBeTruthy();
    expect(within(cooldownItem).getByText("300 秒")).toBeTruthy();
    expect(within(cooldownItem).getByText("600 秒")).toBeTruthy();

    const spikeItem = within(panel).getByTestId(
      "audit-diff-item-on_block_spike",
    );
    expect(within(spikeItem).getByText("拦截飙升告警")).toBeTruthy();
    expect(within(spikeItem).getByText("已开启")).toBeTruthy();

    // Unchanged field `enabled` must NOT appear
    expect(within(panel).queryByTestId("audit-diff-item-enabled")).toBeNull();

    // One-sided snapshot (after_json only) shows clean Chinese fact cards
    fireEvent.click(screen.getByText("新建密钥「新业务通道」"));
    const createPanel = await screen.findByTestId("audit-diff-panel-102");
    expect(within(createPanel).getByText("操作明细")).toBeTruthy();
    expect(within(createPanel).queryByText("无变更前快照")).toBeNull();
    expect(
      within(within(createPanel).getByTestId("audit-fact-name")).getByText("新业务通道"),
    ).toBeTruthy();

    // Unified sampling & deleted_keys wording
    fireEvent.click(screen.getByText("更新凭证备注"));
    const notePanel = await screen.findByTestId("audit-diff-panel-105");
    expect(within(notePanel).getByText("抽样 (30%)")).toBeTruthy();
    expect(within(notePanel).getByText("清理冻结记录")).toBeTruthy();

    // Policy update row reuses structured Chinese policy diff
    fireEvent.click(screen.getByText("更新审核策略"));
    const policyPanel = await screen.findByTestId("audit-diff-panel-104");
    expect(policyPanel.querySelectorAll("pre")).toHaveLength(0);
    expect(
      within(
        within(policyPanel).getByTestId("audit-policy-top-enabled"),
      ).getByText("全局内容审核总开关"),
    ).toBeTruthy();
    expect(
      within(
        within(policyPanel).getByTestId("audit-policy-scene-scene_1"),
      ).getByText("色情拦截"),
    ).toBeTruthy();
    expect(
      within(
        within(policyPanel).getByTestId("audit-policy-scene-scene_1"),
      ).getByText("新增场景"),
    ).toBeTruthy();

    // Redundant single-fact row cannot expand on click
    fireEvent.click(screen.getByText("清空 88 条审核缓存"));
    expect(screen.queryByTestId("audit-diff-panel-103")).toBeNull();

    // Collapse first row cleanly
    fireEvent.click(
      within(screen.getByText("更新 Webhook 告警配置").closest("tr")!).getByRole(
        "button",
        { name: "收起" },
      ),
    );
    expect(screen.queryByTestId("audit-diff-panel-101")).toBeNull();
  });
});
