import { useEffect, useRef, useState, type FormEvent } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Activity,
  AlertTriangle,
  CheckCircle2,
  Cpu,
  Eye,
  EyeOff,
  Loader2,
  RefreshCw,
  RotateCcw,
  Save,
  ShieldAlert,
  XCircle,
} from "lucide-react";
import {
  getJevConfig,
  queryKeys,
  testJevConnection,
  updateJevConfig,
} from "@/api/endpoints";
import type { JevInput } from "@/api/types";
import {
  ErrorState,
  FormNavigationGuard,
  StatusBadge,
  type StatusTone,
} from "@/components/shared";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { useConsole } from "@/layout/ConsoleContext";
import { errorNames } from "@/lib/analytics";
import { formatDuration, formatTime } from "@/lib/format";
import { notifyError, notifySuccess } from "@/lib/notifications";
import { cn } from "@/lib/utils";

type ClassifierDraft = {
  base_url: string;
  api_key: string;
  model: string;
  timeout_ms: string;
  max_input_chars: string;
};

const EMPTY_DRAFT: ClassifierDraft = {
  base_url: "",
  api_key: "",
  model: "",
  timeout_ms: "5000",
  max_input_chars: "28000",
};

function classifierStatusMeta(status?: string): {
  label: string;
  tone: StatusTone;
  pulse: boolean;
} {
  switch (status) {
    case "ok":
      return { label: "运行正常", tone: "ok", pulse: true };
    case "error":
      return { label: "调用异常", tone: "danger", pulse: true };
    case "degraded":
      return { label: "性能降级", tone: "warn", pulse: false };
    case "unconfigured":
      return { label: "未配置", tone: "warn", pulse: false };
    default:
      return { label: "待检测", tone: "muted", pulse: false };
  }
}

function classifierModeLabel(mode?: "in_process" | "cli"): string {
  if (mode === "in_process") return "进程内 SDK";
  if (mode === "cli") return "CLI";
  return "未上报";
}

function normalizeUrlForCompare(raw: string): string {
  return raw.trim().replace(/\/+$/, "");
}

function isAbortError(error: unknown): boolean {
  if (!error || typeof error !== "object") return false;
  return "name" in error && (error as { name?: unknown }).name === "AbortError";
}

type ProbeStatus =
  | { ok: true; latencyMs: number }
  | { ok: false; message: string };

export function ClassifierSection() {
  const queryClient = useQueryClient();
  const { runtime, reloadRuntime } = useConsole();

  const jevQuery = useQuery({
    queryKey: queryKeys.jev,
    queryFn: ({ signal }) => getJevConfig({ signal }),
  });

  const [draft, setDraft] = useState<ClassifierDraft>(EMPTY_DRAFT);
  const [dirty, setDirty] = useState(false);
  const [showApiKey, setShowApiKey] = useState(false);
  const [saving, setSaving] = useState(false);
  const [formError, setFormError] = useState("");
  const [refreshingRuntime, setRefreshingRuntime] = useState(false);

  // Lightweight inline connection probe state
  const [testing, setTesting] = useState(false);
  const [probeStatus, setProbeStatus] = useState<ProbeStatus | null>(null);
  const abortRef = useRef<AbortController | null>(null);

  // Abort any in-flight classifier test on unmount.
  useEffect(() => {
    return () => {
      abortRef.current?.abort();
    };
  }, []);

  // Strict dirty guard: background refetch NEVER overwrites unsaved edits.
  useEffect(() => {
    if (!dirty && jevQuery.data) {
      setDraft({
        base_url: jevQuery.data.base_url ?? "",
        api_key: "",
        model: jevQuery.data.model ?? "",
        timeout_ms: String(jevQuery.data.timeout_ms ?? 5000),
        max_input_chars: String(jevQuery.data.max_input_chars ?? 28000),
      });
      setFormError("");
    }
  }, [dirty, jevQuery.data]);

  const savedBaseUrl = jevQuery.data?.base_url ?? "";
  const baseUrlChanged =
    Boolean(savedBaseUrl.trim()) &&
    normalizeUrlForCompare(draft.base_url) !==
      normalizeUrlForCompare(savedBaseUrl);

  function updateField<K extends keyof ClassifierDraft>(
    key: K,
    value: ClassifierDraft[K],
  ) {
    setDraft((prev) => ({ ...prev, [key]: value }));
    setDirty(true);
    if (formError) setFormError("");
    if (probeStatus) setProbeStatus(null);
  }

  function handleReset() {
    if (jevQuery.data) {
      setDraft({
        base_url: jevQuery.data.base_url ?? "",
        api_key: "",
        model: jevQuery.data.model ?? "",
        timeout_ms: String(jevQuery.data.timeout_ms ?? 5000),
        max_input_chars: String(jevQuery.data.max_input_chars ?? 28000),
      });
    } else {
      setDraft(EMPTY_DRAFT);
    }
    setDirty(false);
    setFormError("");
  }

  function buildValidatedPayload(): { input?: JevInput; error?: string } {
    const base_url = draft.base_url.trim();
    const model = draft.model.trim();
    const api_key = draft.api_key.trim();
    const timeout_ms = Number(draft.timeout_ms);
    const max_input_chars = Number(draft.max_input_chars);

    if (!base_url) return { error: "请填写分类器接口地址" };
    try {
      const u = new URL(base_url);
      if (
        (u.protocol !== "http:" && u.protocol !== "https:") ||
        !u.hostname ||
        u.username ||
        u.password ||
        u.search ||
        u.hash
      ) {
        return {
          error:
            "请填写有效的 Jev HTTP(S) 接口地址，不能包含凭证、查询参数或片段",
        };
      }
    } catch {
      return { error: "请填写有效的 Jev HTTP(S) 接口地址" };
    }

    if (!model) return { error: "请填写分类器模型名称" };

    if (baseUrlChanged && !api_key) {
      return { error: "修改分类器地址时必须显式提供 API Key" };
    }

    if (!jevQuery.data?.api_key_set && !api_key) {
      return { error: "首次配置分类器时必须填写 API Key" };
    }

    if (
      !Number.isInteger(timeout_ms) ||
      timeout_ms < 1 ||
      timeout_ms > 120000
    ) {
      return { error: "分类器超时须在 1–120000 毫秒之间" };
    }

    if (!Number.isInteger(max_input_chars) || max_input_chars <= 0) {
      return { error: "单次送审上限必须是正整数" };
    }

    return {
      input: {
        base_url,
        model,
        api_key,
        timeout_ms,
        max_input_chars,
      },
    };
  }

  async function handleSave(event?: FormEvent) {
    event?.preventDefault();
    const { input, error } = buildValidatedPayload();
    if (error || !input) {
      setFormError(error || "配置无效");
      return;
    }

    setSaving(true);
    setFormError("");
    try {
      const saved = await updateJevConfig(input);
      queryClient.setQueryData(queryKeys.jev, saved);
      setDraft({
        base_url: saved.base_url,
        api_key: "",
        model: saved.model,
        timeout_ms: String(saved.timeout_ms ?? input.timeout_ms),
        max_input_chars: String(saved.max_input_chars ?? input.max_input_chars),
      });
      setDirty(false);
      notifySuccess("分类器配置已保存");
      void queryClient.invalidateQueries({ queryKey: queryKeys.runtime });
    } catch (err) {
      notifyError(err);
      if (err instanceof Error) setFormError(err.message);
    } finally {
      setSaving(false);
    }
  }

  async function handleProbeConnection() {
    let connectionArg: JevInput | undefined;
    if (dirty || draft.api_key.trim()) {
      const { input, error } = buildValidatedPayload();
      if (error || !input) {
        setProbeStatus({ ok: false, message: error || "请先完善连接配置" });
        return;
      }
      connectionArg = input;
    }

    abortRef.current?.abort();
    const controller = new AbortController();
    abortRef.current = controller;

    setTesting(true);
    setProbeStatus(null);

    try {
      const result = await testJevConnection("hello", connectionArg, {
        signal: controller.signal,
      });
      if (controller.signal.aborted) return;
      setProbeStatus({ ok: true, latencyMs: result.classifier_ms });
      void reloadRuntime();
    } catch (err) {
      if (controller.signal.aborted || isAbortError(err)) return;
      const message = err instanceof Error ? err.message : "连接测试失败";
      setProbeStatus({ ok: false, message });
      notifyError(err);
    } finally {
      if (abortRef.current === controller) {
        abortRef.current = null;
        setTesting(false);
      }
    }
  }

  async function handleRefreshRuntime() {
    setRefreshingRuntime(true);
    try {
      await reloadRuntime();
    } finally {
      setRefreshingRuntime(false);
    }
  }

  const clsStatus =
    runtime?.classifier ?? runtime?.dependencies?.classifier?.status;
  const statusMeta = classifierStatusMeta(clsStatus);
  const lastCheckedAt =
    runtime?.last_checked_at ??
    runtime?.dependencies?.classifier?.last_checked_at;
  const lastCheckedText = lastCheckedAt
    ? formatTime(lastCheckedAt, { seconds: true })
    : "";
  const lastErrorKind =
    runtime?.last_error_kind ??
    runtime?.dependencies?.classifier?.last_error_kind;
  const lastErrorAt =
    runtime?.last_error_at ?? runtime?.dependencies?.classifier?.last_error_at;
  const errorKindDisplay = lastErrorKind
    ? errorNames[lastErrorKind] || lastErrorKind
    : "";

  return (
    <div className="space-y-6">
      {/* Jev Connection Configuration Form */}
      <section className="sael-card rounded-2xl p-5 sm:p-6">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="flex items-start gap-3">
            <span className="inline-flex size-10 shrink-0 items-center justify-center rounded-xl bg-teal-500/12 text-teal-600 ring-1 ring-teal-500/25 dark:text-teal-300">
              <Cpu className="size-5" />
            </span>
            <div>
              <div className="flex flex-wrap items-center gap-2">
                <h2 className="text-base font-semibold text-foreground">
                  分类器连接参数
                </h2>
                <StatusBadge
                  tone={statusMeta.tone}
                  pulse={statusMeta.pulse}
                  size="xs"
                >
                  {statusMeta.label}
                </StatusBadge>
              </div>
              <p className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-muted-foreground">
                <span>{classifierModeLabel(runtime?.classifier_mode)}</span>
                {lastCheckedText && lastCheckedText !== "—" && (
                  <>
                    <span aria-hidden>·</span>
                    <span className="tabular-nums">
                      最近检测 {lastCheckedText}
                    </span>
                  </>
                )}
                {jevQuery.data?.updated_at &&
                  formatTime(jevQuery.data.updated_at) !== "—" && (
                    <>
                      <span aria-hidden>·</span>
                      <span className="tabular-nums">
                        更新于 {formatTime(jevQuery.data.updated_at)}
                      </span>
                    </>
                  )}
              </p>
            </div>
          </div>

          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={refreshingRuntime}
            onClick={() => void handleRefreshRuntime()}
          >
            <RefreshCw
              className={cn("size-3.5", refreshingRuntime && "animate-spin")}
            />
            <span>刷新状态</span>
          </Button>
        </div>

        {/* Single-line error strip — shown ONLY when lastErrorKind exists */}
        {lastErrorKind && (
          <div
            role="alert"
            className="mt-4 flex flex-wrap items-center justify-between gap-2 rounded-xl border border-rose-500/30 bg-rose-500/[0.06] px-3.5 py-2.5 text-xs text-rose-700 dark:text-rose-300"
          >
            <div className="flex items-center gap-2">
              <AlertTriangle className="size-3.5 shrink-0" />
              <span title={lastErrorKind}>
                最近异常：<strong className="font-semibold">{errorKindDisplay}</strong>
              </span>
            </div>
            {lastErrorAt && formatTime(lastErrorAt, { seconds: true }) !== "—" && (
              <span className="tabular-nums opacity-85">
                {formatTime(lastErrorAt, { seconds: true })}
              </span>
            )}
          </div>
        )}

        {jevQuery.isError ? (
          <div className="mt-4">
            <ErrorState
              error={jevQuery.error}
              title="分类器配置加载失败"
              onRetry={() => void jevQuery.refetch()}
              compact
            />
          </div>
        ) : (
          <form onSubmit={(e) => void handleSave(e)} className="mt-5 space-y-4">
            <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
              <div className="space-y-1.5 md:col-span-2">
                <label
                  htmlFor="jev-base-url"
                  className="text-xs font-medium text-foreground"
                >
                  分类器接口地址
                </label>
                <Input
                  id="jev-base-url"
                  type="url"
                  placeholder="https://api.jev.example/v1"
                  value={draft.base_url}
                  disabled={jevQuery.isLoading || saving}
                  onChange={(e) => updateField("base_url", e.target.value)}
                  className="font-mono text-sm"
                />
              </div>

              {baseUrlChanged && (
                <div
                  role="note"
                  className="flex items-start gap-2.5 rounded-xl border border-amber-500/35 bg-amber-500/[0.08] px-4 py-3 text-xs leading-relaxed text-amber-800 md:col-span-2 dark:text-amber-200"
                >
                  <ShieldAlert className="mt-0.5 size-4 shrink-0 text-amber-600 dark:text-amber-400" />
                  <div>
                    <p className="font-semibold">
                      安全提示：修改分类器地址时必须显式提供新的 API Key
                    </p>
                    <p className="mt-0.5 opacity-90">
                      为防止已保存的生产密钥被发送至新地址，当前草稿执行连通测试或保存配置前，请在下方重新输入目标地址对应的
                      API Key。
                    </p>
                  </div>
                </div>
              )}

              <div className="space-y-1.5">
                <div className="flex items-center justify-between gap-2">
                  <label
                    htmlFor="jev-api-key"
                    className="text-xs font-medium text-foreground"
                  >
                    API Key
                  </label>
                  {jevQuery.data?.api_key_set && !baseUrlChanged && (
                    <span className="text-[11px] text-emerald-600 dark:text-emerald-400">
                      已保存密钥（留空保持不变）
                    </span>
                  )}
                </div>
                <div className="relative">
                  <Input
                    id="jev-api-key"
                    type={showApiKey ? "text" : "password"}
                    autoComplete="new-password"
                    placeholder={
                      baseUrlChanged
                        ? "请显式输入新地址对应的 API Key"
                        : jevQuery.data?.api_key_set
                          ? "留空则沿用已保存密钥"
                          : "输入分类器 API Key"
                    }
                    value={draft.api_key}
                    disabled={jevQuery.isLoading || saving}
                    aria-invalid={baseUrlChanged && !draft.api_key.trim()}
                    onChange={(e) => updateField("api_key", e.target.value)}
                    className="pr-10 font-mono text-sm"
                  />
                  <button
                    type="button"
                    tabIndex={-1}
                    aria-label={showApiKey ? "隐藏 API Key" : "显示 API Key"}
                    onClick={() => setShowApiKey((prev) => !prev)}
                    className="absolute top-1/2 right-2 -translate-y-1/2 rounded-lg p-1.5 text-muted-foreground hover:text-foreground"
                  >
                    {showApiKey ? (
                      <EyeOff className="size-4" />
                    ) : (
                      <Eye className="size-4" />
                    )}
                  </button>
                </div>
              </div>

              <div className="space-y-1.5">
                <label
                  htmlFor="jev-model"
                  className="text-xs font-medium text-foreground"
                >
                  分类器模型
                </label>
                <Input
                  id="jev-model"
                  placeholder="jev-guard-v1"
                  value={draft.model}
                  disabled={jevQuery.isLoading || saving}
                  onChange={(e) => updateField("model", e.target.value)}
                  className="font-mono text-sm"
                />
              </div>

              <div className="space-y-1.5">
                <label
                  htmlFor="jev-timeout-ms"
                  className="text-xs font-medium text-foreground"
                >
                  请求超时（毫秒）
                </label>
                <Input
                  id="jev-timeout-ms"
                  type="number"
                  min={1}
                  max={120000}
                  step={100}
                  value={draft.timeout_ms}
                  disabled={jevQuery.isLoading || saving}
                  onChange={(e) => updateField("timeout_ms", e.target.value)}
                  className="font-mono tabular-nums"
                />
                <p className="text-[11px] text-muted-foreground">
                  范围 1–120,000 ms，建议 3,000–10,000 ms。
                </p>
              </div>

              <div className="space-y-1.5">
                <label
                  htmlFor="jev-max-input-chars"
                  className="text-xs font-medium text-foreground"
                >
                  单次送审上限（字）
                </label>
                <Input
                  id="jev-max-input-chars"
                  type="number"
                  min={1}
                  step={1000}
                  value={draft.max_input_chars}
                  disabled={jevQuery.isLoading || saving}
                  onChange={(e) =>
                    updateField("max_input_chars", e.target.value)
                  }
                  className="font-mono tabular-nums"
                />
                <p className="text-[11px] text-muted-foreground">
                  超出上限将自动保留首尾内容送审，不丢弃请求。
                </p>
              </div>
            </div>

            {formError && (
              <p
                role="alert"
                className="rounded-xl border border-rose-500/30 bg-rose-500/[0.06] px-3.5 py-2.5 text-xs text-rose-700 dark:text-rose-300"
              >
                {formError}
              </p>
            )}

            <div className="flex flex-wrap items-center justify-between gap-3 pt-1">
              <div className="flex min-w-0 flex-wrap items-center gap-2 text-xs">
                {probeStatus?.ok && (
                  <span
                    role="status"
                    className="inline-flex items-center gap-1.5"
                  >
                    <StatusBadge tone="ok" dot={false} size="xs">
                      <CheckCircle2 className="size-3" />
                      连接正常
                    </StatusBadge>
                    <span className="font-mono font-semibold tabular-nums text-foreground">
                      {formatDuration(probeStatus.latencyMs)}
                    </span>
                  </span>
                )}
                {probeStatus && !probeStatus.ok && (
                  <span
                    role="alert"
                    className="inline-flex flex-wrap items-center gap-1.5 text-rose-600 dark:text-rose-400"
                  >
                    <StatusBadge tone="danger" dot={false} size="xs">
                      <XCircle className="size-3" />
                      连接失败
                    </StatusBadge>
                    <span className="truncate">{probeStatus.message}</span>
                  </span>
                )}
              </div>

              <div className="flex flex-wrap items-center gap-2">
                {dirty && (
                  <Button
                    type="button"
                    variant="outline"
                    disabled={saving}
                    onClick={handleReset}
                  >
                    <RotateCcw className="size-3.5" />
                    重置
                  </Button>
                )}
                <Button
                  type="button"
                  variant="outline"
                  disabled={testing || jevQuery.isLoading}
                  onClick={() => void handleProbeConnection()}
                >
                  {testing ? (
                    <Loader2 className="size-4 animate-spin" />
                  ) : (
                    <Activity className="size-4 text-teal-500" />
                  )}
                  <span>{testing ? "测试中…" : "测试连接"}</span>
                </Button>
                <Button
                  type="submit"
                  disabled={!dirty || saving || jevQuery.isLoading}
                >
                  {saving ? (
                    <Loader2 className="size-4 animate-spin" />
                  ) : (
                    <Save className="size-4" />
                  )}
                  <span>{saving ? "保存中…" : "保存配置"}</span>
                </Button>
              </div>
            </div>
          </form>
        )}
      </section>

      <FormNavigationGuard
        dirty={dirty}
        saving={saving}
        message="分类器连接配置有未保存的更改"
        saveLabel="保存更改"
        onSave={() => void handleSave()}
        onReset={handleReset}
      />
    </div>
  );
}
