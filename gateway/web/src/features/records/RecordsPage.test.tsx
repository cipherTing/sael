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
import type { Event, EventsPagedResponse, PolicyResponse } from "@/api/types";
import { TooltipProvider } from "@/components/ui/tooltip";
import {
  ConsoleContext,
  type ConsoleContextValue,
} from "@/layout/ConsoleContext";
import { ThemeProvider } from "@/lib/theme";
import RecordsPage from "./RecordsPage";
import { ExportDialog } from "./ExportDialog";
import {
  allowedErrorKindsForTab,
  buildEventsApiParams,
  extractParameterRows,
  FAILURE_ERROR_KINDS,
  isErrorKindCompatibleWithTab,
  parseRecordsFilters,
  traceStatusMeta,
  validateNdjsonCompletion,
  WARNING_ERROR_KINDS,
} from "./recordsUtils";

vi.mock("@/api/endpoints", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/api/endpoints")>();
  return {
    ...actual,
    listEventsPaged: vi.fn(),
    getEvent: vi.fn(),
    getEventFullText: vi.fn(),
    getObservedModels: vi.fn(),
    exportEventsStream: vi.fn(),
  };
});

const richEvent: Event = {
  id: "evt-9001",
  time: "2026-12-20T08:30:00Z",
  kind: "hit",
  request_id: "req-abc-123",
  client_request_id: "cli-req-777",
  protocol: "openai_responses",
  endpoint: "",
  endpoint_group: "responses",
  model: "gpt-4.1",
  stream: true,
  has_non_text_input: true,
  text_preview: "首尾折叠后的测试文本摘要...",
  text_available: true,
  text_chars: 12000,
  text_folded: true,
  omitted_chars: 8000,
  input_chars: 12000,
  jev_input_limit: 4000,
  transport: "ws",
  request_source: "review_api",
  credential_id: "cred-fp-001",
  masked_key: "sk-live...9999",
  client_ip: "198.51.100.42",
  session_id: "sess-xyz-88",
  session_source: "explicit",
  review_source: "jev",
  classifier_ms: 215,
  parameters: {
    conversation_id: "conv_999111",
    previous_response_id: "resp_888222",
    reasoning_effort: "high",
    image_size: "1024x1024",
  },
  scores: [
    { question: "cyber_abuse", type: "noul", value: 0.92 },
    { question: "violence", type: "noul", value: 0.14 },
  ],
  decision: {
    action: "block",
    scene_id: "scene-sec",
    scene_name: "高危攻击拦截",
    hits: [{ question: "cyber_abuse", value: 0.92, threshold: 0.7 }],
  },
  trace: [
    {
      id: "scene-sec",
      name: "高危攻击拦截",
      status: "effective",
      conditions: [
        {
          question: "cyber_abuse",
          value: 0.92,
          threshold: 0.7,
          matched: true,
        },
      ],
    },
    {
      id: "scene-other",
      name: "图像审查观察",
      status: "skipped",
      conditions: [],
    },
  ],
};

const page1: EventsPagedResponse = {
  items: [richEvent],
  has_more: true,
  next_cursor: {
    before_time: "2026-12-20T08:30:00Z",
    before_id: "evt-9001",
  },
};

const page2: EventsPagedResponse = {
  items: [
    {
      ...richEvent,
      id: "evt-9000",
      transport: "http",
      request_source: "gateway",
      endpoint: "openai_chat",
      text_folded: false,
      omitted_chars: 0,
      text_preview: "第二页事件预览文本",
    },
  ],
  has_more: false,
};

const samplePolicy: PolicyResponse = {
  enabled: true,
  scenes: [
    {
      id: "scene-sec",
      name: "高危攻击拦截",
      enabled: true,
      action: "block",
      match: "any",
      conditions: [],
    },
    {
      id: "scene-other",
      name: "图像审查观察",
      enabled: true,
      action: "allow",
      match: "any",
      conditions: [],
    },
  ],
  preview_chars: 200,
  retention_days: 30,
  questions: [],
};

function renderRecords(initialUrl = "/events") {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const ctx: ConsoleContextValue = {
    policy: samplePolicy,
    runtime: { classifier: "ok" },
    savePolicy: vi.fn(),
    reloadPolicy: vi.fn().mockResolvedValue(undefined),
    reloadRuntime: vi.fn().mockResolvedValue(undefined),
  };

  function Wrapper({ children }: { children: ReactNode }) {
    return (
      <ThemeProvider defaultTheme="dark">
        <QueryClientProvider client={client}>
          <TooltipProvider>
            <ConsoleContext.Provider value={ctx}>
              <MemoryRouter initialEntries={[initialUrl]}>
                <Routes>
                  <Route path="/events" element={children} />
                  <Route path="/scenes" element={<div>SCENES_SIMULATOR</div>} />
                  <Route path="/controls" element={<div>CONTROLS_VIEW</div>} />
                </Routes>
              </MemoryRouter>
            </ConsoleContext.Provider>
          </TooltipProvider>
        </QueryClientProvider>
      </ThemeProvider>
    );
  }

  return render(<RecordsPage />, { wrapper: Wrapper });
}

beforeEach(() => {
  vi.mocked(endpoints.listEventsPaged).mockImplementation(async (params) => {
    const qs =
      params instanceof URLSearchParams ? params : new URLSearchParams();
    if (qs.get("before_id") === "evt-9001") {
      return page2;
    }
    return page1;
  });
  vi.mocked(endpoints.getEvent).mockResolvedValue(richEvent);
  vi.mocked(endpoints.getEventFullText).mockResolvedValue({
    text: "完整的首尾折叠后送审正文内容",
  });
  vi.mocked(endpoints.getObservedModels).mockResolvedValue({
    models: ["gpt-4.1", "claude-3-7-sonnet"],
  });
});

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

describe("RecordsPage", () => {
  it("renders accessible tabs, folding HelpTip inside 更多筛选, hides unreviewed toggle on failure/warning, and paginates via keyset cursor", async () => {
    renderRecords();

    // Accessible tablist; permanent blue banner removed
    expect(screen.getByRole("tablist", { name: "记录类型筛选" })).toBeTruthy();
    expect(
      screen.queryByText(/正常放行的洁净请求默认不落库/),
    ).toBeNull();

    // Wait for page 1 data
    await waitFor(() => {
      expect(screen.getByText("高危攻击拦截")).toBeTruthy();
    });

    // Transport WS, source 审核 API, folded badge, blank endpoint fallback "全部端点"
    expect(screen.getByText("WS")).toBeTruthy();
    expect(screen.getByText("审核 API")).toBeTruthy();
    expect(screen.getByText(/首尾折叠 · 省 8,000 字/)).toBeTruthy();
    expect(screen.getAllByText("全部端点").length).toBeGreaterThanOrEqual(1);

    // Unreviewed toggle + HelpTip live inside "更多筛选" popover: visible on 全部, hidden on 失败 & 警告
    fireEvent.click(screen.getByRole("button", { name: "更多筛选" }));
    expect(screen.getByLabelText("显示未送审记录")).toBeTruthy();
    expect(
      screen.getByRole("button", { name: "首尾折叠与落库说明" }),
    ).toBeTruthy();
    // Contextual selects on 全部: Scene + Action visible, ErrorKind hidden
    expect(screen.getByRole("combobox", { name: "场景筛选" })).toBeTruthy();
    expect(screen.getByRole("combobox", { name: "处置动作筛选" })).toBeTruthy();
    expect(screen.queryByRole("combobox", { name: "异常类型筛选" })).toBeNull();
    // Close popover before switching tabs
    fireEvent.click(screen.getByRole("button", { name: "更多筛选" }));

    fireEvent.click(screen.getByRole("tab", { name: "失败" }));
    // On 失败: ErrorKind swaps into Action slot; Scene & Action hidden
    expect(screen.getByRole("combobox", { name: "异常类型筛选" })).toBeTruthy();
    expect(screen.queryByRole("combobox", { name: "场景筛选" })).toBeNull();
    expect(screen.queryByRole("combobox", { name: "处置动作筛选" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "更多筛选" }));
    expect(screen.queryByLabelText("显示未送审记录")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "更多筛选" }));

    fireEvent.click(screen.getByRole("tab", { name: "警告" }));
    // On 警告: ErrorKind select also renders for warning-specific kinds
    expect(screen.getByRole("combobox", { name: "异常类型筛选" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "更多筛选" }));
    expect(screen.queryByLabelText("显示未送审记录")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "更多筛选" }));

    fireEvent.click(screen.getByRole("tab", { name: "全部" }));

    // Keyset cursor pagination: Page 1 -> Page 2 -> Page 1 (strict integer pages)
    await waitFor(() => {
      expect(screen.getByText(/第 1 页 · 当前显示 1 条/)).toBeTruthy();
      expect(
        (screen.getByRole("button", { name: /下一页/ }) as HTMLButtonElement)
          .disabled,
      ).toBe(false);
    });
    fireEvent.click(screen.getByRole("button", { name: /下一页/ }));
    await waitFor(() => {
      expect(screen.getByText("第二页事件预览文本")).toBeTruthy();
      expect(screen.getByText(/第 2 页 · 当前显示 1 条/)).toBeTruthy();
    });
    await waitFor(() => {
      expect(
        (screen.getByRole("button", { name: /上一页/ }) as HTMLButtonElement)
          .disabled,
      ).toBe(false);
    });
    fireEvent.click(screen.getByRole("button", { name: /上一页/ }));
    await waitFor(() => {
      expect(screen.getByText(/第 1 页 · 当前显示 1 条/)).toBeTruthy();
    });
  });

  it("opens full Forensic Detail Sheet with hidden fields, folded banner, lazy text, simulator Link, ALL raw Jev scores, and full trace", async () => {
    renderRecords();

    await waitFor(() => {
      expect(screen.getByText("高危攻击拦截")).toBeTruthy();
    });

    fireEvent.click(
      screen.getByRole("button", { name: "查看审计事件 evt-9001" }),
    );

    await waitFor(() => {
      expect(screen.getByText("req-abc-123")).toBeTruthy();
    });

    // Hidden forensic fields & parameters
    expect(screen.getByText("cli-req-777")).toBeTruthy();
    expect(screen.getByText("198.51.100.42")).toBeTruthy();
    expect(screen.getByText("sess-xyz-88")).toBeTruthy();
    expect(screen.getByText("conv_999111")).toBeTruthy();
    expect(screen.getByText("resp_888222")).toBeTruthy();

    // Head-tail folding amber banner
    expect(
      screen.getByText(
        /原文 12,000 字超过上限 4,000 字，已按 40%\/60% 首尾折叠送审（省略 8,000 字）/,
      ),
    ).toBeTruthy();

    // Lazy-loaded full text
    await waitFor(() => {
      expect(screen.getByText("完整的首尾折叠后送审正文内容")).toBeTruthy();
    });

    // Simulator link uses React Router <Link> (only ONE in header; duplicate bottom button removed)
    const simLinks = screen.getAllByRole("link", { name: /去仿真页复现|仿真试算/ });
    expect(simLinks).toHaveLength(1);
    expect(simLinks[0].getAttribute("href")).toContain(
      "/scenes?tab=simulator&sample=evt-9001",
    );

    // Technical metadata is folded into one collapsed <details>
    const techSummary = screen.getByText("技术元数据");
    const techDetails = techSummary.closest("details");
    expect(techDetails).toBeTruthy();
    expect(techDetails?.hasAttribute("open")).toBe(false);
    // Translated reasoning_effort (high -> 高) & conversation_id deduplication
    expect(screen.getByText("高")).toBeTruthy();
    expect(
      extractParameterRows(
        {
          conversation_id: "sess-dup",
          max_output_tokens: 512,
          temperature: 0.7,
          top_p: 0.9,
          seed: 42,
          reasoning_effort: "low",
        },
        { sessionId: "sess-dup" },
      ),
    ).toEqual([
      { key: "reasoning_effort", label: "推理强度", value: "低" },
      { key: "max_output_tokens", label: "最大输出 Token", value: "512" },
      { key: "temperature", label: "采样温度", value: "0.7" },
      { key: "top_p", label: "核采样", value: "0.9" },
      { key: "seed", label: "随机种子", value: "42" },
    ]);

    // ALL raw Jev scores preserved (cyber_abuse AND non-threshold violence), NEVER mislabeled as cache
    expect(screen.getByText("未命中场景与其余原始评分")).toBeTruthy();
    expect(screen.queryByText(/缓存判定，无原始分数/)).toBeNull();

    // Full trace accordion includes both effective and skipped scenes
    expect(screen.getByText("图像审查观察")).toBeTruthy();
    expect(screen.getByText("范围不匹配跳过")).toBeTruthy();
  });

  it("enforces 31-day export guard and validates NDJSON completion trailer", async () => {
    // 1. Validate pure NDJSON trailer parser
    expect(
      validateNdjsonCompletion(
        '{"id":"1"}\n{"__export_status__":"complete","exported":1}\n',
      ),
    ).toEqual({ complete: true, exported: 1 });
    expect(validateNdjsonCompletion('{"id":"1"}\n').complete).toBe(false);

    // 2. Render ExportDialog with 60-day range -> blocked by 31d guard
    const { rerender } = render(
      <ExportDialog
        open
        onOpenChange={() => {}}
        queryParams={new URLSearchParams()}
        range={{ key: "custom", label: "60 天", hours: 60 * 24 }}
      />,
    );
    expect(screen.getByText(/超出单次导出上限（31 天）/)).toBeTruthy();
    expect(
      (
        screen.getByRole("button", {
          name: /开始导出 NDJSON/,
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true);

    // 3. Truncated NDJSON stream without completion trailer reports error instead of success
    vi.mocked(endpoints.exportEventsStream).mockResolvedValue(
      new Response('{"id":"evt-1"}\n', { status: 200 }),
    );
    rerender(
      <ExportDialog
        open
        onOpenChange={() => {}}
        queryParams={new URLSearchParams()}
        range={{ key: "24h", label: "近 24 小时", hours: 24 }}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: /开始导出 NDJSON/ }));
    await waitFor(() => {
      expect(screen.getByText("导出未完成")).toBeTruthy();
      expect(screen.getByText("导出传输中断，文件不完整，请重试")).toBeTruthy();
    });

    // 4. AbortController cancel cleanly cancels an in-flight export stream
    let capturedSignal: AbortSignal | undefined;
    vi.mocked(endpoints.exportEventsStream).mockImplementation(
      (_params, _fmt, opts) => {
        capturedSignal = opts?.signal;
        return new Promise((_resolve, reject) => {
          opts?.signal?.addEventListener("abort", () => {
            reject(new DOMException("Aborted", "AbortError"));
          });
        });
      },
    );
    fireEvent.click(screen.getByRole("button", { name: /开始导出 NDJSON/ }));
    await waitFor(() => {
      expect(screen.getByRole("button", { name: "取消导出" })).toBeTruthy();
    });
    fireEvent.click(screen.getByRole("button", { name: "取消导出" }));
    await waitFor(() => {
      expect(capturedSignal?.aborted).toBe(true);
      expect(screen.getByText("导出已取消。")).toBeTruthy();
    });
  });

  it("renders raw Jev scores cleanly when no thresholds match instead of mislabeling as cache", async () => {
    const rawOnlyEvent: Event = {
      ...richEvent,
      id: "evt-raw-only",
      kind: "warning",
      review_source: "jev",
      scores: [
        { question: "hate_harassment", type: "noul", value: 0.35 },
        { question: "sexual", type: "score", value: 1 },
      ],
      decision: {
        action: "allow",
        hits: [],
      },
      trace: [],
    };
    vi.mocked(endpoints.listEventsPaged).mockResolvedValue({
      items: [rawOnlyEvent],
      has_more: false,
    });
    vi.mocked(endpoints.getEvent).mockResolvedValue(rawOnlyEvent);

    renderRecords();
    await waitFor(() => {
      expect(
        screen.getByRole("button", { name: "查看审计事件 evt-raw-only" }),
      ).toBeTruthy();
    });
    fireEvent.click(
      screen.getByRole("button", { name: "查看审计事件 evt-raw-only" }),
    );
    await waitFor(() => {
      expect(screen.getByText("全部原始分类器评分")).toBeTruthy();
    });
    expect(screen.getByText("仇恨与骚扰")).toBeTruthy();
    expect(screen.getByText("性内容程度")).toBeTruthy();
    expect(screen.queryByText(/缓存判定/)).toBeNull();
  });

  it("matches EndpointLabel via endpoint_group/protocol (H3), deduplicates identical protocol, and maps all 6 Go trace statuses (M6)", async () => {
    const goEvent: Event = {
      ...richEvent,
      id: "evt-go-contract",
      endpoint: "/v1/chat/completions",
      protocol: "openai_chat",
      endpoint_group: "openai_chat",
      trace: [
        { id: "s1", name: "场景一", status: "effective", conditions: [] },
        { id: "s2", name: "场景二", status: "priority_skipped", conditions: [] },
        { id: "s3", name: "场景三", status: "endpoint_skipped", conditions: [] },
        { id: "s4", name: "场景四", status: "model_skipped", conditions: [] },
        { id: "s5", name: "场景五", status: "not_matched", conditions: [] },
        { id: "s6", name: "场景六", status: "disabled", conditions: [] },
      ],
    };
    vi.mocked(endpoints.listEventsPaged).mockResolvedValue({
      items: [goEvent],
      has_more: false,
    });
    vi.mocked(endpoints.getEvent).mockResolvedValue(goEvent);

    // Pure M6 check
    expect(traceStatusMeta("effective").label).toBe("生效命中");
    expect(traceStatusMeta("priority_skipped").label).toBe("高优场景已命中");
    expect(traceStatusMeta("endpoint_skipped").label).toBe("端点不匹配");
    expect(traceStatusMeta("model_skipped").label).toBe("模型不匹配");
    expect(traceStatusMeta("not_matched").label).toBe("未命中");
    expect(traceStatusMeta("disabled").label).toBe("已停用跳过");

    renderRecords();
    // Table matches OpenAI Chat compact label "Chat" instead of raw "/v1/chat/completions"
    expect(await screen.findByText("Chat")).toBeTruthy();

    fireEvent.click(
      screen.getByRole("button", { name: "查看审计事件 evt-go-contract" }),
    );
    expect(await screen.findByText("Chat Completions")).toBeTruthy();
    // Parenthetical JSON column names stripped; duplicate 传输：HTTP pill dropped
    expect(screen.queryByText(/端点 \/ 协议 \(/)).toBeNull();
    expect(screen.queryByText(/传输：HTTP/)).toBeNull();
    expect(screen.getByText("高优场景已命中")).toBeTruthy();
    expect(screen.getByText("端点不匹配")).toBeTruthy();
    expect(screen.getByText("模型不匹配")).toBeTruthy();
  });

  it("supports inline search clear, 更多筛选 badge + dismissible chips, and review_api_key_id query wiring", async () => {
    const parsed = parseRecordsFilters(
      new URLSearchParams(
        "request_source=review_api&review_api_key_id=rkey-42&transport=ws&folded=true",
      ),
    );
    expect(parsed.review_api_key_id).toBe("rkey-42");
    const apiQs = buildEventsApiParams(parsed, new URLSearchParams("minutes=60"));
    expect(apiQs.get("review_api_key_id")).toBe("rkey-42");

    renderRecords(
      "/events?request_source=review_api&review_api_key_id=rkey-42&folded=true",
    );

    await waitFor(() => {
      expect(screen.getByText("高危攻击拦截")).toBeTruthy();
    });

    // Search placeholder updated + inline clear button works immediately
    const searchInput = screen.getByPlaceholderText(
      "搜索摘要、请求/会话 ID、模型、IP…",
    ) as HTMLInputElement;
    expect(screen.queryByRole("button", { name: "清空搜索关键词" })).toBeNull();
    fireEvent.change(searchInput, { target: { value: "198.51.100.42" } });
    expect(searchInput.value).toBe("198.51.100.42");
    fireEvent.click(screen.getByRole("button", { name: "清空搜索关键词" }));
    expect(searchInput.value).toBe("");

    // 更多筛选 badge shows count 2 (request_source + folded)
    expect(screen.getByTestId("more-filters-badge").textContent).toBe("2");

    // Active popover filters & review_api_key_id appear as dismissible chips
    expect(screen.getByText("rkey-42")).toBeTruthy();
    expect(screen.getByText("独立审核 API")).toBeTruthy();
    expect(screen.getByText("仅首尾折叠")).toBeTruthy();

    // Dismissing review_api_key_id chip removes it
    fireEvent.click(
      screen.getByRole("button", { name: "移除审核 API Key筛选" }),
    );
    await waitFor(() => {
      expect(screen.queryByText("rkey-42")).toBeNull();
    });
  });

  it("supports prev/next stepping (buttons + ArrowUp/ArrowDown), active row highlight, textExpanded reset, and bidirectional triage links", async () => {
    const longText = "甲".repeat(520);
    const evt1: Event = {
      ...richEvent,
      id: "evt-step-1",
      request_source: "gateway",
      credential_id: "cred-gw-1",
      masked_key: "sk-gw...1111",
      session_id: "sess-gw-1",
      text_available: false,
      text: longText,
      text_preview: "第一条记录预览",
    };
    const evt2: Event = {
      ...richEvent,
      id: "evt-step-2",
      request_source: "review_api",
      review_api_key_id: "rkey-99",
      credential_id: "",
      masked_key: "",
      session_id: "",
      text_available: false,
      text: "乙".repeat(520),
      text_preview: "第二条记录预览",
    };
    const evt3: Event = {
      ...richEvent,
      id: "evt-step-3",
      kind: "failure",
      request_source: "gateway",
      credential_id: "cred-gw-3",
      masked_key: "sk-blk...3333",
      session_id: "",
      error_kind: "session_blocked",
      text_available: false,
      text: "短文本",
      text_preview: "第三条会话冻结记录",
    };

    const byId: Record<string, Event> = {
      "evt-step-1": evt1,
      "evt-step-2": evt2,
      "evt-step-3": evt3,
    };
    vi.mocked(endpoints.listEventsPaged).mockResolvedValue({
      items: [evt1, evt2, evt3],
      has_more: false,
    });
    vi.mocked(endpoints.getEvent).mockImplementation(async (id) => byId[id]);

    renderRecords();

    const row1 = await screen.findByRole("button", {
      name: "查看审计事件 evt-step-1",
    });
    fireEvent.click(row1);

    // Row 1 highlighted & header shows 1 / 3 with prev disabled
    expect(row1.getAttribute("data-active")).toBe("true");
    expect(screen.getByText("1 / 3")).toBeTruthy();
    expect(
      (screen.getByRole("button", { name: "上一条记录" }) as HTMLButtonElement)
        .disabled,
    ).toBe(true);
    expect(
      (screen.getByRole("button", { name: "下一条记录" }) as HTMLButtonElement)
        .disabled,
    ).toBe(false);

    // Gateway event shows both 调抽样 and 去解冻 links
    expect(
      screen.getByRole("link", { name: /调抽样/ }).getAttribute("href"),
    ).toBe("/controls?tab=keys&credential_id=cred-gw-1");
    expect(
      screen.getByRole("link", { name: /去解冻/ }).getAttribute("href"),
    ).toBe("/controls?tab=sessions&q=sess-gw-1");

    // Expand long text on evt-1, then step down via ArrowDown -> textExpanded resets!
    fireEvent.click(screen.getByRole("button", { name: "展开查看全部文本" }));
    expect(screen.getByRole("button", { name: "收起全文" })).toBeTruthy();

    fireEvent.keyDown(window, { key: "ArrowDown" });
    await waitFor(() => {
      expect(screen.getByText("2 / 3")).toBeTruthy();
    });
    expect(row1.getAttribute("data-active")).toBeNull();
    expect(
      screen
        .getByRole("button", { name: "查看审计事件 evt-step-2", hidden: true })
        .getAttribute("data-active"),
    ).toBe("true");
    // textExpanded was reset to false on event change
    expect(screen.queryByRole("button", { name: "收起全文" })).toBeNull();
    expect(screen.getByRole("button", { name: "展开查看全部文本" })).toBeTruthy();

    // Review API event hides 调抽样 and renders clickable review_api_key_id pill
    expect(screen.queryByRole("link", { name: /调抽样/ })).toBeNull();
    expect(
      screen
        .getByRole("link", { name: /审核 API Key: rkey-99/ })
        .getAttribute("href"),
    ).toBe("/events?request_source=review_api&review_api_key_id=rkey-99");

    // ArrowDown while typing inside an INPUT is ignored
    const searchInput = screen.getByLabelText("搜索审计记录");
    fireEvent.keyDown(searchInput, { key: "ArrowDown" });
    expect(screen.getByText("2 / 3")).toBeTruthy();

    // Click next button -> evt-3 (session_blocked without session_id -> uses credential_id, NOT masked_key)
    fireEvent.click(screen.getByRole("button", { name: "下一条记录" }));
    await waitFor(() => {
      expect(screen.getByText("3 / 3")).toBeTruthy();
    });
    expect(
      (screen.getByRole("button", { name: "下一条记录" }) as HTMLButtonElement)
        .disabled,
    ).toBe(true);
    expect(
      screen.getByRole("link", { name: /去解冻/ }).getAttribute("href"),
    ).toBe("/controls?tab=sessions&q=cred-gw-3");

    // Close button lives inside the pinned SheetHeader outside the scroll body so it never scrolls off-screen
    const closeBtn = screen.getByRole("button", { name: "关闭" });
    expect(closeBtn.closest('[data-slot="sheet-header"]')).toBeTruthy();
    expect(closeBtn.closest('[data-testid="record-detail-scroll-body"]')).toBeNull();
    expect(
      screen
        .getByTestId("record-detail-scroll-body")
        .className.includes("overflow-y-auto"),
    ).toBe(true);

    // ArrowUp steps cleanly back to 2 / 3
    fireEvent.keyDown(window, { key: "ArrowUp" });
    await waitFor(() => {
      expect(screen.getByText("2 / 3")).toBeTruthy();
    });
  });

  it("splits failure vs warning error kinds cleanly and clears incompatible error_kind on tab switch (#92 #3)", async () => {
    // Pure compatibility checks
    expect(allowedErrorKindsForTab("failure")).toEqual(FAILURE_ERROR_KINDS);
    expect(allowedErrorKindsForTab("warning")).toEqual(WARNING_ERROR_KINDS);
    expect(isErrorKindCompatibleWithTab("classifier_timeout", "failure")).toBe(true);
    expect(isErrorKindCompatibleWithTab("session_blocked", "failure")).toBe(false);
    expect(isErrorKindCompatibleWithTab("session_blocked", "warning")).toBe(true);
    expect(isErrorKindCompatibleWithTab("classifier_timeout", "warning")).toBe(false);
    expect(isErrorKindCompatibleWithTab("classifier_timeout", "hit")).toBe(false);
    expect(isErrorKindCompatibleWithTab("classifier_timeout", "")).toBe(true);

    // Start on failure tab with failure error_kind=classifier_timeout
    renderRecords("/events?kind=failure&error_kind=classifier_timeout");
    await waitFor(() => {
      expect(screen.getByText("高危攻击拦截")).toBeTruthy();
    });
    expect(
      screen.getByRole("combobox", { name: "异常类型筛选" }).textContent,
    ).toContain("调用超时");

    // Switch to 警告 tab -> incompatible classifier_timeout must be cleared (no stale chip!)
    fireEvent.click(screen.getByRole("tab", { name: "警告" }));
    await waitFor(() => {
      expect(
        screen.getByRole("combobox", { name: "异常类型筛选" }).textContent,
      ).toContain("全部异常类型");
    });
    expect(screen.queryByRole("button", { name: "移除异常类型筛选" })).toBeNull();
    const lastWarningCall = vi
      .mocked(endpoints.listEventsPaged)
      .mock.calls.at(-1)?.[0];
    expect(
      lastWarningCall instanceof URLSearchParams
        ? lastWarningCall.get("error_kind")
        : null,
    ).toBeNull();
  });
});
