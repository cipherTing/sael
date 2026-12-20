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
  PolicyResponse,
  RuntimeStatus,
  SessionBlocksResponse,
  TrustedKeysPage,
} from "@/api/types";
import { TooltipProvider } from "@/components/ui/tooltip";
import {
  ConsoleContext,
  type ConsoleContextValue,
} from "@/layout/ConsoleContext";
import { ThemeProvider } from "@/lib/theme";
import ControlsPage from "./ControlsPage";
import {
  buildSessionBlockEventsLink,
  computeTrustedKeyExpiryEta,
} from "./controlsUtils";

vi.mock("@/api/endpoints", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/api/endpoints")>();
  return {
    ...actual,
    listSessionBlocks: vi.fn(),
    unfreezeSessionBlock: vi.fn(),
    unfreezeSessionBlocksBatch: vi.fn(),
    listTrustedKeys: vi.fn(),
    updateTrustedKeyNote: vi.fn(),
    updateKeySampleRate: vi.fn(),
    updateTrustedKeysSamplingBatch: vi.fn(),
    deleteTrustedKey: vi.fn(),
  };
});

const samplePolicy: PolicyResponse = {
  enabled: true,
  scenes: [],
  preview_chars: 200,
  retention_days: 30,
  trusted_key_idle_days: 30,
  questions: [],
};

const sampleRuntime: RuntimeStatus = {
  classifier: "ok",
  active_session_blocks: 2,
};

const sampleBlocks: SessionBlocksResponse = {
  total: 2,
  items: [
    {
      id: "sb-1",
      scope: "explicit",
      key_preview: "conv_abc123",
      session_id: "sess-real-01",
      credential_id: "cred-100",
      scene_id: "scene-1",
      scene_name: "越狱防护",
      reason: "多轮诱导绕过限制",
      blocked_at: "2026-12-20T08:00:00Z",
      expires_at: new Date(Date.now() + 600_000).toISOString(),
      ttl_remaining_seconds: 600,
      key_count: 2,
    },
    {
      id: "sb-2",
      scope: "history",
      key_preview: "hist_def456",
      credential_id: "cred-200",
      scene_id: "scene-2",
      scene_name: "违法内容拦截",
      reason: "连续违规提问",
      blocked_at: "2026-12-20T08:10:00Z",
      expires_at: new Date(Date.now() + 300_000).toISOString(),
      ttl_remaining_seconds: 300,
      key_count: 1,
    },
  ],
};

const sampleKeys: TrustedKeysPage = {
  total: 2,
  items: [
    {
      id: "cred-100",
      masked_key: "sk-prod...1001",
      upstream: "https://api.openai.com",
      first_seen_at: "2026-12-01T00:00:00Z",
      last_seen_at: new Date(Date.now() - 2 * 86_400_000).toISOString(),
      sample_rate: 100,
      note: "生产网关主 Key",
    },
    {
      id: "cred-200",
      masked_key: "sk-eval...2002",
      upstream: "https://api.anthropic.com",
      first_seen_at: "2026-12-05T00:00:00Z",
      last_seen_at: new Date(Date.now() - 28 * 86_400_000).toISOString(),
      sample_rate: 25,
      note: "",
    },
  ],
};

function renderControls(
  initialUrl = "/controls",
  reloadRuntime = vi.fn().mockResolvedValue(undefined),
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const ctx: ConsoleContextValue = {
    policy: samplePolicy,
    runtime: sampleRuntime,
    savePolicy: vi.fn(),
    reloadPolicy: vi.fn().mockResolvedValue(undefined),
    reloadRuntime,
  };

  function Wrapper({ children }: { children: ReactNode }) {
    return (
      <ThemeProvider defaultTheme="dark">
        <QueryClientProvider client={client}>
          <TooltipProvider>
            <ConsoleContext.Provider value={ctx}>
              <MemoryRouter initialEntries={[initialUrl]}>
                <Routes>
                  <Route path="/controls" element={children} />
                  <Route path="/events" element={<div>EVENTS_VIEW</div>} />
                </Routes>
              </MemoryRouter>
            </ConsoleContext.Provider>
          </TooltipProvider>
        </QueryClientProvider>
      </ThemeProvider>
    );
  }

  return {
    reloadRuntime,
    ...render(<ControlsPage />, { wrapper: Wrapper }),
  };
}

beforeEach(() => {
  vi.mocked(endpoints.listSessionBlocks).mockResolvedValue(sampleBlocks);
  vi.mocked(endpoints.unfreezeSessionBlock).mockResolvedValue({
    unfrozen: true,
    id: "sb-1",
    deleted_keys: ["k1", "k2"],
  });
  vi.mocked(endpoints.unfreezeSessionBlocksBatch).mockResolvedValue({
    unfrozen: 2,
  });
  vi.mocked(endpoints.listTrustedKeys).mockResolvedValue(sampleKeys);
  vi.mocked(endpoints.updateTrustedKeyNote).mockResolvedValue({
    note: "新备注内容",
  });
  vi.mocked(endpoints.updateKeySampleRate).mockResolvedValue({
    sample_rate: 0,
  });
  vi.mocked(endpoints.updateTrustedKeysSamplingBatch).mockResolvedValue({
    updated: 2,
  });
  vi.mocked(endpoints.deleteTrustedKey).mockResolvedValue({
    deleted: true,
    id: "cred-100",
  });
});

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

describe("ControlsPage", () => {
  it("renders scope filter pill counts, supports single unfreeze and batch unfreeze with ConfirmDialog", async () => {
    const { reloadRuntime } = renderControls("/controls?tab=sessions");

    await waitFor(() => {
      expect(screen.getByText("sess-real-01")).toBeTruthy();
      expect(screen.getByText("hist_def456")).toBeTruthy();
      expect(screen.getByText("cred-200")).toBeTruthy();
    });

    // Counts folded directly into scope filter pills (KPI strip removed)
    expect(screen.queryByText("当前冻结总数")).toBeNull();
    expect(screen.getByRole("button", { name: /全部\s*2/ })).toBeTruthy();
    expect(screen.getByRole("button", { name: /显式会话\s*1/ })).toBeTruthy();
    expect(screen.getByRole("button", { name: /历史指纹\s*1/ })).toBeTruthy();
    // Internal 关联键 column removed; 剩余 TTL renamed to 剩余时长
    expect(screen.queryByText("关联键")).toBeNull();
    expect(screen.getByText("剩余时长")).toBeTruthy();

    // Single unfreeze
    const unfreezeButtons = screen.getAllByRole("button", {
      name: /一键解冻/,
    });
    fireEvent.click(unfreezeButtons[0]);
    await waitFor(() => {
      expect(endpoints.unfreezeSessionBlock).toHaveBeenCalledWith("sb-1");
      expect(reloadRuntime).toHaveBeenCalled();
    });

    // Multi-select + batch unfreeze ConfirmDialog
    fireEvent.click(screen.getByRole("checkbox", { name: "全选当前冻结会话" }));
    fireEvent.click(screen.getByRole("button", { name: /批量解冻 \(2\)/ }));
    expect(screen.getByText("确认批量解冻 2 个会话？")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "确认批量解冻" }));
    await waitFor(() => {
      expect(endpoints.unfreezeSessionBlocksBatch).toHaveBeenCalledWith([
        "sb-1",
        "sb-2",
      ]);
    });
  });

  it("renders TrustedKeysPanel filters, inline note editor, high-risk 0% exempt confirm, batch sampling, and revoke dialog", async () => {
    renderControls("/controls?tab=keys");

    await waitFor(() => {
      expect(screen.getByText("sk-prod...1001")).toBeTruthy();
      expect(screen.getByText("sk-eval...2002")).toBeTruthy();
    });

    // Filter pill click passes sample_filter=exempt
    fireEvent.click(screen.getByRole("button", { name: "免审 (0%)" }));
    await waitFor(() => {
      expect(endpoints.listTrustedKeys).toHaveBeenCalledWith(
        expect.objectContaining({ sample_filter: "exempt" }),
        expect.objectContaining({ signal: expect.any(AbortSignal) }),
      );
    });

    // Inline note edit
    fireEvent.click(screen.getByText("生产网关主 Key"));
    const noteInput = screen.getByLabelText("编辑凭证 sk-prod...1001 备注");
    fireEvent.change(noteInput, { target: { value: "新备注内容" } });
    fireEvent.click(screen.getByRole("button", { name: "保存备注" }));
    await waitFor(() => {
      expect(endpoints.updateTrustedKeyNote).toHaveBeenCalledWith(
        "cred-100",
        "新备注内容",
      );
    });

    // High-risk ConfirmDialog when setting 0% exempt via Popover
    fireEvent.click(
      screen.getByRole("button", { name: "调整凭证 sk-prod...1001 抽样率" }),
    );
    fireEvent.click(await screen.findByRole("button", { name: "0%" }));
    expect(
      screen.getByText(/高危操作：将凭证 sk-prod...1001 设为免审 \(0%\)/),
    ).toBeTruthy();
    expect(endpoints.updateKeySampleRate).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "确认设为 0% 免审" }));
    await waitFor(() => {
      expect(endpoints.updateKeySampleRate).toHaveBeenCalledWith("cred-100", 0);
    });

    // "查看记录" Link points to /events?credential_id=cred-100
    const recordLinks = screen.getAllByRole("link", { name: /查看记录/ });
    expect(recordLinks[0].getAttribute("href")).toBe(
      "/events?credential_id=cred-100",
    );

    // Reset trusted key rules with ConfirmDialog
    fireEvent.click(
      screen.getByRole("button", { name: "重置凭证 sk-prod...1001" }),
    );
    expect(screen.getByText("重置该凭证的抽样规则？")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "确认重置" }));
    await waitFor(() => {
      expect(endpoints.deleteTrustedKey).toHaveBeenCalledWith("cred-100");
    });

    // Batch selection bar + high-risk batch 0% exempt ConfirmDialog
    fireEvent.click(screen.getByRole("checkbox", { name: "全选当前页凭证" }));
    expect(screen.getByRole("region", { name: "批量抽样率调整栏" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "0% 免审" }));
    expect(screen.getByText(/高危操作：将 2 个凭证设为免审 \(0%\)/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "确认设为 0% 免审" }));
    await waitFor(() => {
      expect(endpoints.updateTrustedKeysSamplingBatch).toHaveBeenCalledWith(
        ["cred-100", "cred-200"],
        0,
      );
    });
  });

  it("computes trusted key expiry ETA accurately", () => {
    const now = Date.parse("2026-12-20T00:00:00Z");
    const soon = computeTrustedKeyExpiryEta("2026-11-22T00:00:00Z", 30, now);
    expect(soon.tone).toBe("warn");
    expect(soon.daysLeft).toBe(2);

    const expired = computeTrustedKeyExpiryEta("2026-10-01T00:00:00Z", 30, now);
    expect(expired.tone).toBe("danger");
    expect(expired.daysLeft).toBe(0);
  });

  it("syncs ?q= URL param + inline clear on SessionBlocksPanel and builds accurate 查看记录 fallback links", async () => {
    // Pure fallback precedence checks: session_id > credential_id > scene_id > kind=hit
    expect(
      buildSessionBlockEventsLink({
        ...sampleBlocks.items[0],
        session_id: "sess-a",
        credential_id: "cred-a",
        scene_id: "scene-a",
      }),
    ).toBe("/events?session_id=sess-a");
    expect(
      buildSessionBlockEventsLink({
        ...sampleBlocks.items[1],
        session_id: undefined,
        credential_id: "cred-b",
        scene_id: "scene-b",
      }),
    ).toBe("/events?credential_id=cred-b");
    expect(
      buildSessionBlockEventsLink({
        ...sampleBlocks.items[1],
        session_id: undefined,
        credential_id: undefined,
        scene_id: "scene-c",
      }),
    ).toBe("/events?kind=hit&scene=scene-c");
    expect(
      buildSessionBlockEventsLink({
        ...sampleBlocks.items[1],
        session_id: undefined,
        credential_id: undefined,
        scene_id: undefined,
      }),
    ).toBe("/events?kind=hit");

    // Deep-link ?q=sess-real-01 pre-filters to sb-1 and shows inline clear button
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText },
      configurable: true,
    });

    renderControls("/controls?tab=sessions&q=sess-real-01");

    await waitFor(() => {
      expect(screen.getByText("sess-real-01")).toBeTruthy();
    });
    expect(screen.queryByText("hist_def456")).toBeNull();
    expect(screen.getByText("sess-real-01").getAttribute("title")).toBe(
      "sess-real-01",
    );
    const searchInput = screen.getByLabelText("搜索冻结会话") as HTMLInputElement;
    expect(searchInput.value).toBe("sess-real-01");

    // Copy button on explicit session block copies full session_id (not truncated key_preview)
    fireEvent.click(screen.getByRole("button", { name: "复制会话标识" }));
    await waitFor(() => {
      expect(writeText).toHaveBeenCalledWith("sess-real-01");
    });

    // Row 查看记录 link points to /events?session_id=sess-real-01
    const recordLink = screen.getByRole("link", { name: /查看记录/ });
    expect(recordLink.getAttribute("href")).toBe(
      "/events?session_id=sess-real-01",
    );

    // Inline × clear button clears search & shows both rows (sb-2 displays credential_id sub-line & copies credential_id)
    fireEvent.click(screen.getByRole("button", { name: "清空冻结会话搜索" }));
    expect(searchInput.value).toBe("");
    await waitFor(() => {
      expect(screen.getByText("hist_def456")).toBeTruthy();
      expect(screen.getByText("cred-200")).toBeTruthy();
    });
    const copyButtons = screen.getAllByRole("button", { name: "复制会话标识" });
    fireEvent.click(copyButtons[1]);
    await waitFor(() => {
      expect(writeText).toHaveBeenCalledWith("cred-200");
    });
    const allRecordLinks = screen.getAllByRole("link", { name: /查看记录/ });
    expect(allRecordLinks[1].getAttribute("href")).toBe(
      "/events?credential_id=cred-200",
    );
  });

  it("syncs ?credential_id / ?key_prefix / ?note on TrustedKeysPanel with dismissible banner and inline clear buttons", async () => {
    renderControls(
      "/controls?tab=keys&credential_id=cred-100&key_prefix=sk-prod&note=%E4%B8%BB",
    );

    await waitFor(() => {
      expect(endpoints.listTrustedKeys).toHaveBeenCalledWith(
        expect.objectContaining({
          credential_id: "cred-100",
          key_prefix: "sk-prod",
          note: "主",
        }),
        expect.objectContaining({ signal: expect.any(AbortSignal) }),
      );
    });

    // Exact credential banner is visible with dismiss action
    expect(screen.getByText("已精准定位凭证")).toBeTruthy();
    expect(screen.getByText("cred-100")).toBeTruthy();

    // Prefix & note inputs initialized from URL params with inline × clear buttons
    const prefixInput = screen.getByLabelText("按凭证前缀搜索") as HTMLInputElement;
    const noteInput = screen.getByLabelText("按备注搜索") as HTMLInputElement;
    expect(prefixInput.value).toBe("sk-prod");
    expect(noteInput.value).toBe("主");

    fireEvent.click(screen.getByRole("button", { name: "清空凭证前缀搜索" }));
    expect(prefixInput.value).toBe("");
    fireEvent.click(screen.getByRole("button", { name: "清空备注搜索" }));
    expect(noteInput.value).toBe("");

    // Dismissing exact credential banner clears credential_id from query
    fireEvent.click(screen.getByRole("button", { name: "清除精准定位凭证" }));
    await waitFor(() => {
      expect(screen.queryByText("已精准定位凭证")).toBeNull();
      const lastCall = vi
        .mocked(endpoints.listTrustedKeys)
        .mock.calls.at(-1)?.[0];
      expect(lastCall?.credential_id).toBeUndefined();
    });
  });
});
