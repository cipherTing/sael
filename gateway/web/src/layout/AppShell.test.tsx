import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@/components/ui/tooltip";
import { ThemeProvider } from "@/lib/theme";
import type { PolicyResponse, RuntimeStatus } from "@/api/types";
import { AppShell } from "./AppShell";
import { LoginPage } from "./LoginPage";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const samplePolicy: PolicyResponse = {
  enabled: true,
  review_api_enabled: true,
  scenes: [],
  preview_chars: 120,
  retention_days: 30,
  questions: [],
};

const sampleRuntime: RuntimeStatus = {
  classifier: "ok",
  health_score: 96,
  active_session_blocks: 3,
  dependencies: {
    postgres: { status: "ok", latency_ms: 4 },
    redis: { status: "ok", latency_ms: 1 },
    review_cache: { status: "ok", hit_rate: 0.42 },
    classifier: { status: "ok", latency_ms: 180 },
    upstream: { status: "ok", latency_ms: 55 },
  },
};

describe("AppShell", () => {
  it("renders 2-group 6-item navigation and stays calm when review is ON and dependencies are healthy", () => {
    render(
      <ThemeProvider defaultTheme="dark">
        <TooltipProvider>
          <MemoryRouter initialEntries={["/events"]}>
            <AppShell
              policy={samplePolicy}
              runtime={sampleRuntime}
              onLogout={vi.fn()}
            >
              <div>page-content</div>
            </AppShell>
          </MemoryRouter>
        </TooltipProvider>
      </ThemeProvider>,
    );

    // 2 groups
    expect(screen.getAllByText("监控与处置").length).toBeGreaterThan(0);
    expect(screen.getByText("规则与平台")).toBeTruthy();

    // 6 items
    expect(screen.getByRole("link", { name: "监控总览" })).toBeTruthy();
    expect(screen.getByRole("link", { name: "审计记录" })).toBeTruthy();
    expect(screen.getByRole("link", { name: /实时风控/ })).toBeTruthy();
    expect(screen.getByRole("link", { name: "策略与仿真" })).toBeTruthy();
    expect(screen.getByRole("link", { name: "审核 API" })).toBeTruthy();
    expect(screen.getByRole("link", { name: "系统管理" })).toBeTruthy();

    // Topbar omits redundant green status pills, frozen pill, GitHub link, and duplicate logout
    expect(screen.queryByRole("link", { name: /审核已开启|审查已开启/ })).toBeNull();
    expect(screen.queryByRole("link", { name: /系统健康/ })).toBeNull();
    expect(screen.queryByText(/冻结中/)).toBeNull();
    expect(screen.queryByRole("link", { name: "GitHub 仓库" })).toBeNull();
    // Only Sidebar footer has 退出登录
    expect(screen.getAllByRole("button", { name: "退出登录" })).toHaveLength(1);

    // Sidebar badge still shows active frozen count
    expect(screen.getByRole("link", { name: /实时风控/ }).textContent).toContain(
      "3",
    );

    // Theme toggle works
    const toggle = screen.getByRole("button", { name: "切换浅色模式" });
    fireEvent.click(toggle);
    expect(document.documentElement.classList.contains("dark")).toBe(false);
    expect(screen.getByRole("button", { name: "切换深色模式" })).toBeTruthy();
  });

  it("shows exception-driven warning/danger pills in Topbar when review is OFF or health is degraded", () => {
    render(
      <ThemeProvider defaultTheme="dark">
        <TooltipProvider>
          <MemoryRouter>
            <AppShell
              policy={{ ...samplePolicy, enabled: false }}
              runtime={{
                ...sampleRuntime,
                dependencies: {
                  ...sampleRuntime.dependencies!,
                  classifier: { status: "error", latency_ms: 0 },
                },
              }}
              onLogout={vi.fn()}
            >
              <div>body</div>
            </AppShell>
          </MemoryRouter>
        </TooltipProvider>
      </ThemeProvider>,
    );

    const reviewLink = screen.getByRole("link", { name: "审核已关闭" });
    expect(reviewLink.getAttribute("href")).toBe("/settings?section=storage");
    expect(screen.getByRole("link", { name: /系统健康\s*4\/5/ })).toBeTruthy();
    expect(screen.queryByText(/冻结中/)).toBeNull();
  });
});

describe("LoginPage", () => {
  it("shows 429 retry countdown when rate-limited", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        new Response("rate limited", {
          status: 429,
          headers: { "Retry-After": "15" },
        }),
      ),
    );
    render(
      <ThemeProvider defaultTheme="dark">
        <LoginPage onLogin={vi.fn()} />
      </ThemeProvider>,
    );
    fireEvent.change(screen.getByLabelText("管理员密码"), {
      target: { value: "wrong-pass" },
    });
    fireEvent.click(screen.getByRole("button", { name: "登录控制台" }));
    expect(
      await screen.findByRole("button", { name: "15 秒后重试" }),
    ).toBeTruthy();
  });
});
