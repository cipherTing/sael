import { useState } from "react";
import { MemoryRouter } from "react-router";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { APIError } from "@/api/client";
import * as endpoints from "@/api/endpoints";
import type {
  AccessInfo,
  PolicyPatch,
  PolicyResponse,
  ReviewAPIKey,
  ReviewAPIOverview,
} from "@/api/types";
import {
  ConsoleContext,
  type ConsoleContextValue,
} from "@/layout/ConsoleContext";
import { ThemeProvider } from "@/lib/theme";
import ReviewAPIPage from "./ReviewAPIPage";

vi.mock("@/api/endpoints", async () => {
  const actual =
    await vi.importActual<typeof import("@/api/endpoints")>("@/api/endpoints");
  return {
    ...actual,
    getReviewAPIOverview: vi.fn(),
    listReviewAPIKeys: vi.fn(),
    createReviewAPIKey: vi.fn(),
    updateReviewAPIKey: vi.fn(),
    revokeReviewAPIKey: vi.fn(),
    getAccess: vi.fn(),
  };
});

const mockedGetOverview = vi.mocked(endpoints.getReviewAPIOverview);
const mockedListKeys = vi.mocked(endpoints.listReviewAPIKeys);
const mockedCreateKey = vi.mocked(endpoints.createReviewAPIKey);
const mockedUpdateKey = vi.mocked(endpoints.updateReviewAPIKey);
const mockedRevokeKey = vi.mocked(endpoints.revokeReviewAPIKey);
const mockedGetAccess = vi.mocked(endpoints.getAccess);

const BASE_POLICY: PolicyResponse = {
  enabled: true,
  review_api_enabled: true,
  scenes: [],
  questions: [],
  preview_chars: 300,
  retention_days: 30,
  updated_at: "2026-12-20T08:00:00Z",
};

const EMPTY_TREND_OVERVIEW: ReviewAPIOverview = {
  enabled: true,
  since: "2026-12-19T09:00:00Z",
  until: "2026-12-20T09:00:00Z",
  requests: 1250,
  rpm: 12.5,
  allowed: 1100,
  hits: 140,
  blocked: 45,
  errors: 10,
  cache_hits: 375,
  p50_ms: 42,
  p95_ms: 185,
  outcomes: [
    { name: "allowed", count: 1100 },
    { name: "hit", count: 95 },
    { name: "blocked", count: 45 },
    { name: "error", count: 10 },
  ],
  scenes: [{ name: "提示词注入防护", count: 80 }],
  keys: [{ name: "客服机器人 · sk-sael-******", count: 900 }],
  trend: [],
};

const POPULATED_TREND_OVERVIEW: ReviewAPIOverview = {
  ...EMPTY_TREND_OVERVIEW,
  trend: [
    {
      time: "2026-12-20T08:00:00Z",
      requests: 600,
      hits: 60,
      blocked: 20,
      errors: 4,
      duration_ms: 58,
      p50_ms: 40,
      p95_ms: 170,
    },
    {
      time: "2026-12-20T09:00:00Z",
      requests: 650,
      hits: 80,
      blocked: 25,
      errors: 6,
      duration_ms: 66,
      p50_ms: 45,
      p95_ms: 195,
    },
  ],
};

const SAMPLE_KEYS: ReviewAPIKey[] = [
  {
    id: "rak_active_1",
    name: "客服机器人",
    note: "线上主链路",
    masked: "sk-sael-review-aaa******",
    created_at: "2026-12-10T08:00:00Z",
    last_used_at: "2026-12-20T08:50:00Z",
    disabled: false,
    request_count: 912,
  },
  {
    id: "rak_disabled_2",
    name: "灰度测试服务",
    note: "临时暂停",
    masked: "sk-sael-review-bbb******",
    created_at: "2026-12-12T10:00:00Z",
    disabled: true,
    request_count: 18,
  },
  {
    id: "rak_revoked_3",
    name: "历史旧密钥",
    note: "已轮换废弃",
    masked: "sk-sael-review-ccc******",
    created_at: "2026-12-01T08:00:00Z",
    revoked_at: "2026-12-15T12:00:00Z",
    disabled: false,
    request_count: 420,
  },
];

const SAMPLE_ACCESS: AccessInfo = {
  ingress_url: "https://gateway.example.com/",
  endpoints: [],
};

function selectTab(name: string) {
  const tab = screen.getByRole("tab", { name });
  fireEvent.mouseDown(tab, { button: 0, ctrlKey: false });
  fireEvent.click(tab);
}

function renderReviewAPI({
  initialEntry = "/review-api",
  initialPolicy = BASE_POLICY,
  savePolicySpy,
  reloadPolicySpy,
}: {
  initialEntry?: string;
  initialPolicy?: PolicyResponse;
  savePolicySpy?: (patch: PolicyPatch) => Promise<PolicyResponse>;
  reloadPolicySpy?: () => Promise<void>;
} = {}) {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false, staleTime: 0 },
    },
  });

  const savePolicyMock = vi.fn(
    savePolicySpy ??
      (async (patch: PolicyPatch): Promise<PolicyResponse> => ({
        ...initialPolicy,
        ...patch,
        updated_at: "2026-12-20T09:05:00Z",
      })),
  );
  const reloadPolicyMock = vi.fn(reloadPolicySpy ?? (async () => {}));

  function Wrapper() {
    const [policy, setPolicy] = useState<PolicyResponse>(initialPolicy);

    const ctx: ConsoleContextValue = {
      policy,
      runtime: undefined,
      savePolicy: async (patch: PolicyPatch) => {
        const updated = await savePolicyMock(patch);
        setPolicy(updated);
        return updated;
      },
      reloadPolicy: async () => {
        await reloadPolicyMock();
      },
      reloadRuntime: async () => {},
    };

    return (
      <ThemeProvider defaultTheme="dark">
        <QueryClientProvider client={queryClient}>
          <MemoryRouter initialEntries={[initialEntry]}>
            <ConsoleContext.Provider value={ctx}>
              <ReviewAPIPage />
            </ConsoleContext.Provider>
          </MemoryRouter>
        </QueryClientProvider>
      </ThemeProvider>
    );
  }

  return {
    ...render(<Wrapper />),
    savePolicyMock,
    reloadPolicyMock,
    queryClient,
  };
}

beforeEach(() => {
  mockedGetOverview.mockResolvedValue(EMPTY_TREND_OVERVIEW);
  mockedListKeys.mockResolvedValue(SAMPLE_KEYS);
  mockedGetAccess.mockResolvedValue(SAMPLE_ACCESS);
  mockedCreateKey.mockReset();
  mockedUpdateKey.mockReset();
  mockedRevokeKey.mockReset();
});

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

describe("ReviewAPIPage", () => {
  it("guards disabling the master switch with ConfirmDialog and only patches policy on confirm", async () => {
    const { savePolicyMock } = renderReviewAPI({
      initialPolicy: { ...BASE_POLICY, review_api_enabled: true },
    });

    const masterSwitch = screen.getByRole("switch", {
      name: "审核 API 总开关",
    });
    expect(masterSwitch.getAttribute("data-state")).toBe("checked");

    // Attempt to disable -> must open ConfirmDialog and NOT patch yet.
    fireEvent.click(masterSwitch);
    expect(await screen.findByText("停用审核 API？")).toBeTruthy();
    expect(savePolicyMock).not.toHaveBeenCalled();

    // Canceling closes dialog without calling savePolicy.
    fireEvent.click(screen.getByRole("button", { name: "取消" }));
    await waitFor(() => {
      expect(screen.queryByText("停用审核 API？")).toBeNull();
    });
    expect(savePolicyMock).not.toHaveBeenCalled();

    // Attempt to disable again and confirm -> calls savePolicy with expected_updated_at.
    fireEvent.click(masterSwitch);
    expect(await screen.findByText("停用审核 API？")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "确认停用" }));

    await waitFor(() => {
      expect(savePolicyMock).toHaveBeenCalledWith({
        review_api_enabled: false,
        expected_updated_at: "2026-12-20T08:00:00Z",
      });
    });

    // Turning back ON saves directly without ConfirmDialog.
    await waitFor(() => {
      expect(
        screen
          .getByRole("switch", { name: "审核 API 总开关" })
          .getAttribute("data-state"),
      ).toBe("unchecked");
    });
    fireEvent.click(screen.getByRole("switch", { name: "审核 API 总开关" }));

    await waitFor(() => {
      expect(savePolicyMock).toHaveBeenCalledWith({
        review_api_enabled: true,
        expected_updated_at: "2026-12-20T09:05:00Z",
      });
    });
  });

  it("persists newly created plaintext secret across tab switches (keys -> docs -> stats -> keys) until dismissed", async () => {
    const mintedSecret = "sk-sael-review-one-time-plaintext-secret-998877";
    const createdKey: ReviewAPIKey = {
      id: "rak_new_1",
      name: "新业务审核通道",
      note: "内容风控集群",
      masked: "sk-sael-review-one******",
      created_at: "2026-12-20T09:10:00Z",
      disabled: false,
      request_count: 0,
      secret: mintedSecret,
    };
    mockedCreateKey.mockResolvedValue(createdKey);

    renderReviewAPI({ initialEntry: "/review-api?tab=keys" });

    // Wait for keys table to load, then open create modal.
    await screen.findByText("客服机器人");
    fireEvent.click(screen.getByRole("button", { name: "创建密钥" }));

    const nameInput = await screen.findByLabelText(/密钥名称/);
    const noteInput = screen.getByLabelText(/备注/);
    fireEvent.change(nameInput, { target: { value: "新业务审核通道" } });
    fireEvent.change(noteInput, { target: { value: "内容风控集群" } });
    fireEvent.click(screen.getByRole("button", { name: "确认创建" }));

    await waitFor(() => {
      expect(mockedCreateKey).toHaveBeenCalledWith({
        name: "新业务审核通道",
        note: "内容风控集群",
      });
    });

    // Persistent secret banner appears above tabs.
    expect(await screen.findByText(mintedSecret)).toBeTruthy();
    expect(
      screen.getByRole("button", { name: "复制" }),
    ).toBeTruthy();

    // Switch keys -> docs -> stats -> keys: secret banner MUST stay visible!
    selectTab("接入文档");
    expect(
      await screen.findByText("https://gateway.example.com/v1/moderations"),
    ).toBeTruthy();
    expect(screen.getByText(mintedSecret)).toBeTruthy();

    selectTab("监控统计");
    expect(await screen.findByText("查看审核 API 审计记录")).toBeTruthy();
    expect(screen.getByText(mintedSecret)).toBeTruthy();

    selectTab("密钥管理");
    expect(await screen.findByText("客服机器人")).toBeTruthy();
    expect(screen.getByText(mintedSecret)).toBeTruthy();

    // Explicit dismiss button clears the banner.
    fireEvent.click(
      screen.getByRole("button", { name: "我已安全复制并关闭" }),
    );
    expect(screen.queryByText(mintedSecret)).toBeNull();
  });

  it("supports key editing (PATCH), disabled toggling (PATCH), and ConfirmDialog-guarded revocation (DELETE)", async () => {
    mockedUpdateKey.mockImplementation(async (id, input) => ({
      ...SAMPLE_KEYS.find((k) => k.id === id)!,
      ...input,
    }));
    mockedRevokeKey.mockResolvedValue({ revoked: true });

    renderReviewAPI({ initialEntry: "/review-api?tab=keys" });
    await screen.findByText("客服机器人");

    // 1. Revoked key's enable/disable switch must be disabled.
    const revokedSwitch = screen.getByRole("switch", {
      name: "停用密钥 历史旧密钥",
    });
    expect((revokedSwitch as HTMLButtonElement).disabled).toBe(true);

    // 2. Toggle active key -> PATCH { disabled: true }
    const activeSwitch = screen.getByRole("switch", {
      name: "停用密钥 客服机器人",
    });
    fireEvent.click(activeSwitch);
    await waitFor(() => {
      expect(mockedUpdateKey).toHaveBeenCalledWith("rak_active_1", {
        disabled: true,
      });
    });

    // 3. Edit key name & note -> PATCH { name, note }
    fireEvent.click(
      screen.getByRole("button", { name: "编辑密钥 客服机器人" }),
    );
    const editName = await screen.findByLabelText(/密钥名称/);
    const editNote = screen.getByLabelText(/备注/);
    fireEvent.change(editName, { target: { value: "客服机器人 V2" } });
    fireEvent.change(editNote, { target: { value: "更新后的说明" } });
    fireEvent.click(screen.getByRole("button", { name: "保存修改" }));

    await waitFor(() => {
      expect(mockedUpdateKey).toHaveBeenCalledWith("rak_active_1", {
        name: "客服机器人 V2",
        note: "更新后的说明",
      });
    });

    // 4. Revoke key -> NEVER deletes on single click; requires ConfirmDialog confirmation.
    fireEvent.click(
      screen.getByRole("button", { name: "撤销密钥 客服机器人" }),
    );
    const confirmHeading = await screen.findByText("永久撤销该审核 API 密钥？");
    expect(confirmHeading).toBeTruthy();
    expect(mockedRevokeKey).not.toHaveBeenCalled();

    const dialog = screen.getByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "确认永久撤销" }));

    await waitFor(() => {
      expect(mockedRevokeKey).toHaveBeenCalledWith("rak_active_1");
    });
    await waitFor(() => {
      expect(screen.queryByText("永久撤销该审核 API 密钥？")).toBeNull();
    });
  });

  it("renders stats KPI cards, audit events link, and EmptyState without blank EChart when trend is empty", async () => {
    mockedGetOverview.mockResolvedValue(EMPTY_TREND_OVERVIEW);

    renderReviewAPI({ initialEntry: "/review-api?tab=stats" });

    // Wait for 4 consolidated KPI cards to render.
    expect(await screen.findByText("1,250")).toBeTruthy();
    expect(screen.getByText("140 / 45")).toBeTruthy();
    expect(screen.getByText("命中率 11.2% · 拦截率 3.6%")).toBeTruthy();
    expect(screen.getByText("30%")).toBeTruthy(); // 375 / 1250 = 30%
    expect(screen.getByText("42 ms / 185 ms")).toBeTruthy();

    // React Router link to /events?request_source=review_api (no double arrow text)
    const eventsLink = screen.getByRole("link", {
      name: "查看审核 API 审计记录",
    });
    expect(eventsLink.getAttribute("href")).toBe(
      "/events?request_source=review_api",
    );

    // Trend is empty -> EmptyState is rendered AND zero EChart canvases (role="img") exist!
    expect(screen.getByText("所选时间范围内暂无调用趋势")).toBeTruthy();
    expect(screen.getByText("暂无延迟趋势数据")).toBeTruthy();
    expect(screen.queryAllByRole("img")).toHaveLength(0);

    // Balanced 2-col breakdown panels (redundant 结果分布 card removed)
    expect(screen.getByText("高频触发场景")).toBeTruthy();
    expect(screen.getByText("高频调用密钥")).toBeTruthy();
    expect(screen.getByText("提示词注入防护")).toBeTruthy();
    expect(screen.getByText("客服机器人")).toBeTruthy();
    expect(screen.getByText("sk-sael-******")).toBeTruthy();
    expect(screen.queryByText("结果分布")).toBeNull();
  });

  it("reloads policy automatically when master switch encounters HTTP 409 conflict (L13)", async () => {
    const { reloadPolicyMock } = renderReviewAPI({
      initialPolicy: { ...BASE_POLICY, review_api_enabled: false },
      savePolicySpy: async () => {
        throw new APIError(409, "策略版本冲突", undefined, "conflict");
      },
    });

    fireEvent.click(screen.getByRole("switch", { name: "审核 API 总开关" }));
    await waitFor(() => {
      expect(reloadPolicyMock).toHaveBeenCalledTimes(1);
    });
  });

  it("renders trend & latency ECharts when trend has data and shows docs folding callout", async () => {
    mockedGetOverview.mockResolvedValue(POPULATED_TREND_OVERVIEW);

    renderReviewAPI({ initialEntry: "/review-api?tab=stats" });

    expect(
      await screen.findByRole("img", { name: "审核 API 调用量与风险趋势" }),
    ).toBeTruthy();
    expect(
      screen.getByRole("img", { name: "审核 API 延迟趋势" }),
    ).toBeTruthy();
    // Weighted average across 600*58 + 650*66 = 77700 / 1250 = 62.16 -> 62.2 ms
    expect(screen.getByText("平均耗时 62.2 ms")).toBeTruthy();

    // Switch to Docs tab -> verify real endpoint, snippet switching, and 40%/60% folding callout.
    selectTab("接入文档");
    expect(
      await screen.findByText("https://gateway.example.com/v1/moderations"),
    ).toBeTruthy();
    expect(screen.getByText(/40% \/ 60% 首尾折叠/)).toBeTruthy();
    expect(screen.getAllByText("original_chars").length).toBeGreaterThan(0);
    expect(screen.getAllByText("omitted_chars").length).toBeGreaterThan(0);

    fireEvent.click(screen.getByRole("tab", { name: "Python" }));
    expect(screen.getByText(/import requests/)).toBeTruthy();
  });

  it("renders per-key audit drill-down links on every key row and clickable Top Keys rows in stats", async () => {
    mockedGetOverview.mockResolvedValue({
      ...EMPTY_TREND_OVERVIEW,
      keys: [
        {
          id: "rak_active_1",
          name: "客服机器人 · sk-sael-review-aaa******",
          count: 900,
        },
        {
          key_id: "rak_alt_2",
          name: "风控旁路 · sk-sael-review-bbb******",
          count: 250,
        },
        {
          name: "未认证",
          count: 50,
        },
      ],
    });

    renderReviewAPI({ initialEntry: "/review-api?tab=keys" });
    await screen.findByText("客服机器人");

    // Every key row (active, disabled, revoked) has a compact 查看记录 ↗ link with encoded review_api_key_id
    const keyLinks = screen.getAllByRole("link", { name: /查看记录/ });
    expect(keyLinks).toHaveLength(SAMPLE_KEYS.length);
    expect(keyLinks.map((el) => el.getAttribute("href"))).toEqual([
      "/events?request_source=review_api&review_api_key_id=rak_active_1",
      "/events?request_source=review_api&review_api_key_id=rak_disabled_2",
      "/events?request_source=review_api&review_api_key_id=rak_revoked_3",
    ]);
    // Keys with request_count > 0 && !last_used_at render "—", NOT "尚未使用"
    expect(screen.queryByText("尚未使用")).toBeNull();
    expect(screen.getAllByText("—")).toHaveLength(2);
    // Duplicate footer breakdown removed
    expect(screen.queryByText(/共 3 个密钥/)).toBeNull();

    // Switch to Stats tab -> Top 调用密钥 rows are clickable <Link>s with fallback when no ID
    selectTab("监控统计");
    expect(await screen.findByText("风控旁路")).toBeTruthy();

    const activeTopKeyLink = screen.getByRole("link", { name: /客服机器人/ });
    expect(activeTopKeyLink.getAttribute("href")).toBe(
      "/events?request_source=review_api&review_api_key_id=rak_active_1",
    );

    const altTopKeyLink = screen.getByRole("link", { name: /风控旁路/ });
    expect(altTopKeyLink.getAttribute("href")).toBe(
      "/events?request_source=review_api&review_api_key_id=rak_alt_2",
    );

    const unauthTopKeyLink = screen.getByRole("link", { name: /未认证/ });
    expect(unauthTopKeyLink.getAttribute("href")).toBe(
      "/events?request_source=review_api",
    );
  });

  it("renders ErrorState with retry on stats failure and supports key search & status filtering", async () => {
    mockedGetOverview.mockRejectedValueOnce(new Error("overview upstream error"));

    renderReviewAPI({ initialEntry: "/review-api?tab=stats" });

    expect(await screen.findByText("审核 API 统计数据加载失败")).toBeTruthy();
    expect(screen.getByText("overview upstream error")).toBeTruthy();

    mockedGetOverview.mockResolvedValueOnce(EMPTY_TREND_OVERVIEW);
    fireEvent.click(screen.getByRole("button", { name: "重试" }));
    expect(await screen.findByText("1,250")).toBeTruthy();

    // Switch to Keys tab and filter by status & search keyword.
    selectTab("密钥管理");
    await screen.findByText("客服机器人");

    const filterGroup = screen.getByRole("group", { name: "按状态筛选密钥" });
    fireEvent.click(within(filterGroup).getByRole("button", { name: /已停用/ }));
    expect(screen.getByText("灰度测试服务")).toBeTruthy();
    expect(screen.queryByText("客服机器人")).toBeNull();

    fireEvent.click(within(filterGroup).getByRole("button", { name: /全部/ }));
    fireEvent.change(screen.getByLabelText("搜索审核 API 密钥"), {
      target: { value: "ccc" },
    });
    expect(screen.getByText("历史旧密钥")).toBeTruthy();
    expect(screen.queryByText("客服机器人")).toBeNull();
  });
});
