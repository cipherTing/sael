import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  APIError,
  AUTH_EXPIRED_EVENT,
  consumeReturnPath,
  fetchStream,
  parseErrorEnvelope,
  request,
  saveReturnPath,
} from "./client";

beforeEach(() => {
  window.sessionStorage.clear();
  window.history.replaceState(null, "", "/");
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("parseErrorEnvelope", () => {
  it("extracts message from nested { error: { message } } without leaking raw JSON", () => {
    const res = parseErrorEnvelope(
      JSON.stringify({ error: { code: "bad_input", message: "输入内容不能为空" } }),
      400,
    );
    expect(res.message).toBe("输入内容不能为空");
    expect(res.code).toBe("bad_input");
    expect(res.message).not.toContain("{");
  });

  it("extracts top-level message from { error: string, message: string }", () => {
    const res = parseErrorEnvelope(
      JSON.stringify({ error: "invalid_key", message: "名称须为 1–80 字" }),
      400,
    );
    expect(res.message).toBe("名称须为 1–80 字");
    expect(res.code).toBe("invalid_key");
  });

  it("maps 409 conflict envelope cleanly and preserves latest policy payload", () => {
    const latest = { enabled: true, scenes: [], preview_chars: 120, retention_days: 30 };
    const res = parseErrorEnvelope(
      JSON.stringify({ error: "conflict", message: "策略版本冲突", latest }),
      409,
    );
    expect(res.message).toBe("策略版本冲突");
    expect(res.code).toBe("conflict");
    expect(res.data).toMatchObject({ latest });
  });

  it("falls back to friendly zh-CN text for plain 409 body", () => {
    const res = parseErrorEnvelope("policy changed", 409);
    expect(res.message).toMatch(/策略已发生变化/);
  });
});

describe("request and fetchStream", () => {
  it("sends same-origin credentials and passes AbortSignal", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response('{"ok":true}', {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );
    vi.stubGlobal("fetch", fetchMock);
    const controller = new AbortController();
    await request("/admin/session", { signal: controller.signal });
    expect(fetchMock).toHaveBeenCalledWith(
      "/admin/session",
      expect.objectContaining({
        credentials: "same-origin",
        signal: controller.signal,
      }),
    );
  });

  it("parses Retry-After seconds on 429", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        new Response("too many", {
          status: 429,
          headers: { "Retry-After": "42" },
        }),
      ),
    );
    await expect(request("/admin/login", { method: "POST" })).rejects.toMatchObject({
      status: 429,
      retryAfterSeconds: 42,
    });
  });

  it("preserves deep-link return path and dispatches auth-expired event on 401", async () => {
    window.history.replaceState(null, "", "/events?kind=hit&scene=s1");
    const listener = vi.fn();
    window.addEventListener(AUTH_EXPIRED_EVENT, listener);
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(new Response("unauthorized", { status: 401 })),
    );

    await expect(request("/admin/events")).rejects.toBeInstanceOf(APIError);
    expect(listener).toHaveBeenCalledTimes(1);
    expect(consumeReturnPath()).toBe("/events?kind=hit&scene=s1");
    expect(consumeReturnPath()).toBeNull();
    window.removeEventListener(AUTH_EXPIRED_EVENT, listener);
  });

  it("ignores open-redirect paths in saveReturnPath", () => {
    saveReturnPath("//evil.example/steal");
    expect(consumeReturnPath()).toBeNull();
  });

  it("returns raw stream response in fetchStream", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response("col1,col2\n1,2\n", {
        status: 200,
        headers: { "Content-Type": "text/csv" },
      }),
    );
    vi.stubGlobal("fetch", fetchMock);
    const res = await fetchStream("/admin/events/export?format=csv");
    expect(await res.text()).toContain("col1,col2");
  });
});
