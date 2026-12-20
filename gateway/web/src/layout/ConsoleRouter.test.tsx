import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter, useLocation } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AUTH_EXPIRED_EVENT, saveReturnPath } from "@/api/client";
import { ConsoleRouter, type ConsolePages } from "./ConsoleRouter";

function makeSpy(name: string) {
  return function RouteSpy() {
    const loc = useLocation();
    return (
      <div data-testid="active-page">
        {name}:{loc.pathname}
        {loc.search}
      </div>
    );
  };
}

const stubPages: ConsolePages = {
  DashboardPage: makeSpy("dashboard"),
  RecordsPage: makeSpy("records"),
  ControlsPage: makeSpy("controls"),
  ScenesPage: makeSpy("scenes"),
  ReviewAPIPage: makeSpy("review-api"),
  SettingsPage: makeSpy("settings"),
};

beforeEach(() => {
  window.sessionStorage.clear();
});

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

describe("ConsoleRouter", () => {
  it("redirects /access to /settings?section=upstream", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string | URL) => {
        const url = String(input);
        if (url === "/admin/session") {
          return Promise.resolve(jsonResponse({ authenticated: true }));
        }
        if (url === "/admin/policy") {
          return Promise.resolve(
            jsonResponse({
              enabled: true,
              scenes: [],
              preview_chars: 120,
              retention_days: 30,
              questions: [],
            }),
          );
        }
        if (url === "/admin/runtime") {
          return Promise.resolve(jsonResponse({ classifier: "ok" }));
        }
        return Promise.resolve(jsonResponse({}));
      }),
    );

    render(
      <MemoryRouter initialEntries={["/access"]}>
        <ConsoleRouter pages={stubPages} />
      </MemoryRouter>,
    );

    expect((await screen.findByTestId("active-page")).textContent).toBe(
      "settings:/settings?section=upstream",
    );
  });

  it("preserves deep-link return URL across 401 expiry and re-login", async () => {
    let authed = true;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string | URL) => {
        const url = String(input);
        if (url === "/admin/session") {
          return Promise.resolve(jsonResponse({ authenticated: authed }));
        }
        if (url === "/admin/login") {
          authed = true;
          return Promise.resolve(jsonResponse({ authenticated: true }));
        }
        if (url === "/admin/policy") {
          return Promise.resolve(
            jsonResponse({
              enabled: true,
              scenes: [],
              preview_chars: 120,
              retention_days: 30,
              questions: [],
            }),
          );
        }
        if (url === "/admin/runtime") {
          return Promise.resolve(jsonResponse({ classifier: "ok" }));
        }
        return Promise.resolve(jsonResponse({}));
      }),
    );

    render(
      <MemoryRouter initialEntries={["/events?kind=hit&scene=s1"]}>
        <ConsoleRouter pages={stubPages} />
      </MemoryRouter>,
    );

    expect((await screen.findByTestId("active-page")).textContent).toBe(
      "records:/events?kind=hit&scene=s1",
    );

    authed = false;
    saveReturnPath("/events?kind=hit&scene=s1");
    window.dispatchEvent(new Event(AUTH_EXPIRED_EVENT));

    const pwInput = await screen.findByLabelText("管理员密码");
    fireEvent.change(pwInput, { target: { value: "secret" } });
    fireEvent.click(screen.getByRole("button", { name: "登录控制台" }));

    expect((await screen.findByTestId("active-page")).textContent).toBe(
      "records:/events?kind=hit&scene=s1",
    );
  });
});
