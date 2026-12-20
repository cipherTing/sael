export class APIError extends Error {
  constructor(
    public status: number,
    message: string,
    public retryAfterSeconds?: number,
    public code?: string,
    public data?: unknown,
  ) {
    super(message);
    this.name = "APIError";
  }
}

export const AUTH_EXPIRED_EVENT = "sael:auth-expired";
const RETURN_PATH_KEY = "sael:auth-return-path";

export function saveReturnPath(path?: string) {
  if (typeof window === "undefined") return;
  const target =
    path ??
    `${window.location.pathname}${window.location.search}${window.location.hash}`;
  if (!target.startsWith("/") || target.startsWith("//")) return;
  try {
    window.sessionStorage.setItem(RETURN_PATH_KEY, target);
  } catch {
    // Ignore storage restriction errors.
  }
}

export function getReturnPath(): string | null {
  if (typeof window === "undefined") return null;
  try {
    const val = window.sessionStorage.getItem(RETURN_PATH_KEY);
    if (val && val.startsWith("/") && !val.startsWith("//")) return val;
  } catch {
    // Ignore storage restriction errors.
  }
  return null;
}

export function consumeReturnPath(): string | null {
  const val = getReturnPath();
  if (typeof window !== "undefined") {
    try {
      window.sessionStorage.removeItem(RETURN_PATH_KEY);
    } catch {
      // Ignore storage restriction errors.
    }
  }
  return val;
}

type ParsedErrorEnvelope = {
  message: string;
  code?: string;
  data?: unknown;
};

const CONFLICT_FALLBACK = "策略已发生变化，请核对本地改动或载入线上策略";

export function parseErrorEnvelope(
  rawText: string,
  status: number,
): ParsedErrorEnvelope {
  const trimmed = rawText.trim();
  if (trimmed) {
    try {
      const parsed: unknown = JSON.parse(trimmed);
      if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
        const obj = parsed as Record<string, unknown>;
        const errField = obj.error;
        const nestedMessage =
          errField &&
          typeof errField === "object" &&
          "message" in errField &&
          typeof (errField as { message?: unknown }).message === "string"
            ? (errField as { message: string }).message.trim()
            : "";
        const topMessage =
          typeof obj.message === "string" ? obj.message.trim() : "";
        const errString =
          typeof errField === "string" ? errField.trim() : "";
        const code =
          typeof obj.code === "string"
            ? obj.code
            : errField &&
                typeof errField === "object" &&
                "code" in errField &&
                typeof (errField as { code?: unknown }).code === "string"
              ? (errField as { code: string }).code
              : errString || undefined;

        const message =
          topMessage ||
          nestedMessage ||
          (status === 409 ? CONFLICT_FALLBACK : errString) ||
          `请求失败 (${status})`;

        return { message, code, data: parsed };
      }
    } catch {
      // Plain-text error response from Go http.Error.
    }
  }
  if (status === 409) {
    return { message: CONFLICT_FALLBACK, code: "conflict" };
  }
  return { message: trimmed || `请求失败 (${status})` };
}

function parseRetryAfter(header: string | null): number {
  if (!header) return 60;
  if (/^\d+$/.test(header.trim())) {
    return Math.max(1, Number(header.trim()));
  }
  const ts = Date.parse(header);
  if (Number.isFinite(ts)) {
    return Math.max(1, Math.ceil((ts - Date.now()) / 1000));
  }
  return 60;
}

async function handleErrorResponse(
  path: string,
  response: Response,
): Promise<never> {
  if (response.status === 429) {
    const seconds = parseRetryAfter(response.headers.get("Retry-After"));
    throw new APIError(
      429,
      "请求过于频繁，请稍后重试",
      seconds,
      "rate_limited",
    );
  }

  if (response.status === 401) {
    const normalizedPath = path.split("?", 1)[0];
    if (
      normalizedPath !== "/admin/login" &&
      normalizedPath !== "/admin/session" &&
      typeof window !== "undefined"
    ) {
      saveReturnPath();
      window.dispatchEvent(new Event(AUTH_EXPIRED_EVENT));
    }
    throw new APIError(401, "需要重新登录运维平台", undefined, "unauthorized");
  }

  const rawText = await response.text();
  const parsed = parseErrorEnvelope(rawText, response.status);
  throw new APIError(
    response.status,
    parsed.message,
    undefined,
    parsed.code,
    parsed.data,
  );
}

export async function request<T>(
  path: string,
  init: RequestInit = {},
): Promise<T> {
  const response = await fetch(path, {
    ...init,
    credentials: "same-origin",
    headers: {
      ...(init.body && !(init.body instanceof FormData)
        ? { "Content-Type": "application/json" }
        : {}),
      ...init.headers,
    },
  });

  if (!response.ok) {
    return handleErrorResponse(path, response);
  }

  if (response.status === 204) {
    return undefined as T;
  }

  const contentType = response.headers.get("Content-Type") || "";
  if (contentType.includes("application/json")) {
    return (await response.json()) as T;
  }
  const text = await response.text();
  if (!text.trim()) return undefined as T;
  try {
    return JSON.parse(text) as T;
  } catch {
    return text as unknown as T;
  }
}

/**
 * Initiates a streaming HTTP request (e.g. CSV/NDJSON audit export or Prometheus metrics)
 * with same-origin credentials, AbortSignal support, and clean error envelope parsing.
 */
export async function fetchStream(
  path: string,
  init: RequestInit = {},
): Promise<Response> {
  const response = await fetch(path, {
    ...init,
    credentials: "same-origin",
    headers: {
      ...init.headers,
    },
  });

  if (!response.ok) {
    return handleErrorResponse(path, response);
  }

  return response;
}
