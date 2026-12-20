import { useEffect, useState, type FormEvent } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  BellRing,
  CheckCircle2,
  ChevronDown,
  Eye,
  EyeOff,
  Loader2,
  RefreshCw,
  RotateCcw,
  Save,
  Send,
  Webhook,
  XCircle,
} from "lucide-react";
import {
  getAlertConfig,
  listAlertEvents,
  queryKeys,
  testAlertWebhook,
  updateAlertConfig,
} from "@/api/endpoints";
import type { AlertConfig, AlertTestResult } from "@/api/types";
import {
  CopyButton,
  DataTableShell,
  ErrorState,
  FormNavigationGuard,
  StatusBadge,
  type StatusTone,
} from "@/components/shared";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { formatDuration, formatTime } from "@/lib/format";
import { notifyError, notifySuccess } from "@/lib/notifications";
import { cn } from "@/lib/utils";

type AlertDraft = {
  enabled: boolean;
  webhook_url: string;
  secret: string;
  on_classifier_error: boolean;
  on_spool_fallback: boolean;
  on_block_spike: boolean;
  block_spike_threshold: string;
  cooldown_seconds: string;
};

const DEFAULT_DRAFT: AlertDraft = {
  enabled: false,
  webhook_url: "",
  secret: "",
  on_classifier_error: true,
  on_spool_fallback: true,
  on_block_spike: false,
  block_spike_threshold: "50",
  cooldown_seconds: "300",
};

function draftFromConfig(cfg: AlertConfig): AlertDraft {
  return {
    enabled: Boolean(cfg.enabled),
    webhook_url: cfg.webhook_url ?? "",
    secret: "",
    on_classifier_error: Boolean(cfg.on_classifier_error),
    on_spool_fallback: Boolean(cfg.on_spool_fallback),
    on_block_spike: Boolean(cfg.on_block_spike),
    block_spike_threshold: String(cfg.block_spike_threshold || 50),
    cooldown_seconds: String(cfg.cooldown_seconds || 300),
  };
}

function alertKindLabel(kind: string): string {
  switch (kind) {
    case "classifier_error":
      return "分类器故障";
    case "spool_fallback":
      return "数据库异常暂存";
    case "block_spike":
      return "拦截飙升";
    case "test":
      return "测试告警";
    default:
      return kind || "系统告警";
  }
}

function severityMeta(severity: string): { label: string; tone: StatusTone } {
  switch (severity) {
    case "critical":
      return { label: "严重", tone: "danger" };
    case "warning":
      return { label: "警告", tone: "warn" };
    case "info":
      return { label: "提示", tone: "info" };
    default:
      return { label: severity || "提示", tone: "muted" };
  }
}

function validateWebhookUrl(raw: string): string {
  try {
    const u = new URL(raw.trim());
    if (
      (u.protocol !== "http:" && u.protocol !== "https:") ||
      !u.hostname ||
      u.username ||
      u.password
    ) {
      return "请填写有效的 HTTP(S) Webhook 地址，不能包含认证凭证";
    }
  } catch {
    return "请填写有效的 HTTP(S) Webhook 地址，不能包含认证凭证";
  }
  return "";
}

export function AlertsSection() {
  const queryClient = useQueryClient();

  const alertConfigQuery = useQuery({
    queryKey: queryKeys.alertConfig,
    queryFn: ({ signal }) => getAlertConfig({ signal }),
  });

  const alertEventsQuery = useQuery({
    queryKey: queryKeys.alertEvents,
    queryFn: ({ signal }) => listAlertEvents({ signal }),
  });

  const [draft, setDraft] = useState<AlertDraft>(DEFAULT_DRAFT);
  const [dirty, setDirty] = useState(false);
  const [showSecret, setShowSecret] = useState(false);
  const [saving, setSaving] = useState(false);
  const [formError, setFormError] = useState("");

  const [testing, setTesting] = useState(false);
  const [testResult, setTestResult] = useState<AlertTestResult | null>(null);
  const [testError, setTestError] = useState("");

  // Strict dirty guard: background refetch NEVER wipes unsaved edits.
  useEffect(() => {
    if (!dirty && alertConfigQuery.data) {
      setDraft(draftFromConfig(alertConfigQuery.data));
      setFormError("");
    }
  }, [dirty, alertConfigQuery.data]);

  function updateField<K extends keyof AlertDraft>(
    key: K,
    value: AlertDraft[K],
  ) {
    setDraft((prev) => ({ ...prev, [key]: value }));
    setDirty(true);
    if (formError) setFormError("");
  }

  function handleReset() {
    if (alertConfigQuery.data) {
      setDraft(draftFromConfig(alertConfigQuery.data));
    } else {
      setDraft(DEFAULT_DRAFT);
    }
    setDirty(false);
    setFormError("");
  }

  async function handleSave(event?: FormEvent) {
    event?.preventDefault();
    const webhookUrl = draft.webhook_url.trim();
    const threshold = Number(draft.block_spike_threshold);
    const cooldown = Number(draft.cooldown_seconds);

    if (draft.enabled && !webhookUrl) {
      setFormError("启用告警通知前必须填写 Webhook 地址");
      return;
    }
    if (webhookUrl) {
      const urlErr = validateWebhookUrl(webhookUrl);
      if (urlErr) {
        setFormError(urlErr);
        return;
      }
    }
    if (!Number.isInteger(threshold) || threshold < 1 || threshold > 1_000_000) {
      setFormError("拦截飙升阈值须在 1–1,000,000 之间");
      return;
    }
    if (!Number.isInteger(cooldown) || cooldown < 10 || cooldown > 86400) {
      setFormError("冷却时间须在 10–86,400 秒之间");
      return;
    }

    setSaving(true);
    setFormError("");
    try {
      const payload: AlertConfig = {
        enabled: draft.enabled,
        webhook_url: webhookUrl,
        ...(draft.secret.trim() ? { secret: draft.secret.trim() } : {}),
        on_classifier_error: draft.on_classifier_error,
        on_spool_fallback: draft.on_spool_fallback,
        on_block_spike: draft.on_block_spike,
        block_spike_threshold: threshold,
        cooldown_seconds: cooldown,
      };
      const saved = await updateAlertConfig(payload);
      queryClient.setQueryData(queryKeys.alertConfig, saved);
      setDraft(draftFromConfig(saved));
      setDirty(false);
      notifySuccess("Webhook 告警配置已保存");
    } catch (error) {
      notifyError(error);
      if (error instanceof Error) setFormError(error.message);
    } finally {
      setSaving(false);
    }
  }

  async function handleTestWebhook() {
    setTesting(true);
    setTestError("");
    setTestResult(null);
    try {
      const result = await testAlertWebhook({
        webhook_url: draft.webhook_url.trim(),
        secret: draft.secret.trim(),
      });
      setTestResult(result);
      if (result.ok) {
        notifySuccess("测试告警已送达");
      } else {
        notifyError(new Error(result.error || "测试告警发送失败"));
      }
      void queryClient.invalidateQueries({ queryKey: queryKeys.alertEvents });
    } catch (error) {
      const msg = error instanceof Error ? error.message : "测试告警请求失败";
      setTestError(msg);
      notifyError(error);
    } finally {
      setTesting(false);
    }
  }

  const origin =
    typeof window !== "undefined" ? window.location.origin : "http://127.0.0.1:8080";
  const host =
    typeof window !== "undefined" && window.location.host
      ? window.location.host
      : "127.0.0.1:8080";
  const scheme =
    typeof window !== "undefined" && window.location.protocol === "https:"
      ? "https"
      : "http";

  const metricsUrl = `${origin}/metrics`;
  const scrapeYaml = [
    "scrape_configs:",
    "  - job_name: 'sael-gateway'",
    "    metrics_path: '/metrics'",
    `    scheme: '${scheme}'`,
    "    scrape_interval: 15s",
    "    static_configs:",
    `      - targets: ['${host}']`,
  ].join("\n");

  const savedWebhookUrl = alertConfigQuery.data?.webhook_url ?? "";
  const webhookUrlChanged =
    Boolean(savedWebhookUrl.trim()) &&
    draft.webhook_url.trim().replace(/\/+$/, "") !==
      savedWebhookUrl.trim().replace(/\/+$/, "");
  const alertEvents = alertEventsQuery.data?.items ?? [];

  return (
    <div className="space-y-6">
      {/* Webhook Alert Configuration Form */}
      <section className="sael-card rounded-2xl p-5 sm:p-6">
        <div className="flex flex-wrap items-start justify-between gap-3 sm:flex-nowrap">
          <div className="flex min-w-0 flex-1 items-start gap-3">
            <span className="inline-flex size-10 shrink-0 items-center justify-center rounded-xl bg-blue-500/12 text-blue-600 ring-1 ring-blue-500/25 dark:text-blue-300">
              <Webhook className="size-5" />
            </span>
            <div className="min-w-0 flex-1">
              <h2 className="text-base font-semibold text-foreground">
                Webhook 告警推送
              </h2>
              <p className="mt-0.5 text-xs leading-relaxed text-muted-foreground">
                当分类器故障、数据库异常暂存或拦截飙升时异步推送告警，支持 HMAC-SHA256 签名。
              </p>
            </div>
          </div>

          <div className="flex shrink-0 items-center gap-3">
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={testing || alertConfigQuery.isLoading}
              onClick={() => void handleTestWebhook()}
            >
              {testing ? (
                <Loader2 className="size-3.5 animate-spin" />
              ) : (
                <Send className="size-3.5 text-teal-500" />
              )}
              <span>{testing ? "发送中…" : "发送测试告警"}</span>
            </Button>
            <Switch
              aria-label="启用 Webhook 告警通知"
              checked={draft.enabled}
              disabled={alertConfigQuery.isLoading || saving}
              onCheckedChange={(checked) => updateField("enabled", checked)}
            />
          </div>
        </div>

        {/* Test Webhook Result Banner */}
        {testError && (
          <div
            role="alert"
            className="mt-4 flex items-start gap-2.5 rounded-xl border border-rose-500/30 bg-rose-500/[0.06] px-4 py-3 text-xs text-rose-700 dark:text-rose-300"
          >
            <XCircle className="mt-0.5 size-4 shrink-0" />
            <span>测试告警发送失败：{testError}</span>
          </div>
        )}

        {testResult && (
          <div
            role="status"
            className={cn(
              "mt-4 flex flex-wrap items-center justify-between gap-3 rounded-xl border px-4 py-3 text-xs",
              testResult.ok
                ? "border-emerald-500/30 bg-emerald-500/[0.06] text-emerald-800 dark:text-emerald-200"
                : "border-rose-500/30 bg-rose-500/[0.06] text-rose-800 dark:text-rose-200",
            )}
          >
            <div className="flex flex-wrap items-center gap-2">
              {testResult.ok ? (
                <CheckCircle2 className="size-4 shrink-0 text-emerald-500" />
              ) : (
                <XCircle className="size-4 shrink-0 text-rose-500" />
              )}
              <span className="font-semibold">
                {testResult.ok ? "测试告警已送达" : "测试告警发送失败"}
              </span>
              {testResult.status_code !== undefined &&
                testResult.status_code > 0 && (
                  <span className="rounded bg-card px-1.5 py-0.5 font-mono text-[11px] font-semibold tabular-nums text-foreground ring-1 ring-border">
                    HTTP {testResult.status_code}
                  </span>
                )}
              <span className="font-mono tabular-nums opacity-90">
                耗时 {formatDuration(testResult.latency_ms)}
              </span>
            </div>
            {testResult.error && (
              <span className="font-mono text-[11px] text-rose-600 dark:text-rose-300">
                {testResult.error}
              </span>
            )}
          </div>
        )}

        {alertConfigQuery.isError ? (
          <div className="mt-4">
            <ErrorState
              error={alertConfigQuery.error}
              title="告警配置加载失败"
              onRetry={() => void alertConfigQuery.refetch()}
              compact
            />
          </div>
        ) : (
          <form onSubmit={(e) => void handleSave(e)} className="mt-5 space-y-5">
            <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
              <div className="space-y-1.5">
                <label
                  htmlFor="alert-webhook-url"
                  className="text-xs font-medium text-foreground"
                >
                  Webhook URL
                </label>
                <Input
                  id="alert-webhook-url"
                  type="url"
                  placeholder="https://hooks.example.com/sael-alerts"
                  value={draft.webhook_url}
                  disabled={alertConfigQuery.isLoading || saving}
                  onChange={(e) => updateField("webhook_url", e.target.value)}
                  className="font-mono text-sm"
                />
              </div>

              <div className="space-y-1.5">
                <div className="flex items-center justify-between gap-2">
                  <label
                    htmlFor="alert-webhook-secret"
                    className="text-xs font-medium text-foreground"
                  >
                    HMAC 签名密钥（可选）
                  </label>
                  {alertConfigQuery.data?.has_secret && !webhookUrlChanged && (
                    <span className="text-[11px] text-emerald-600 dark:text-emerald-400">
                      已配置签名密钥（留空保持不变）
                    </span>
                  )}
                </div>
                <div className="relative">
                  <Input
                    id="alert-webhook-secret"
                    type={showSecret ? "text" : "password"}
                    autoComplete="new-password"
                    placeholder={
                      alertConfigQuery.data?.has_secret && !webhookUrlChanged
                        ? "留空则沿用已保存的签名密钥"
                        : "输入用于校验 X-Sael-Signature 的密钥"
                    }
                    value={draft.secret}
                    disabled={alertConfigQuery.isLoading || saving}
                    onChange={(e) => updateField("secret", e.target.value)}
                    className="pr-10 font-mono text-sm"
                  />
                  <button
                    type="button"
                    tabIndex={-1}
                    aria-label={showSecret ? "隐藏签名密钥" : "显示签名密钥"}
                    onClick={() => setShowSecret((prev) => !prev)}
                    className="absolute top-1/2 right-2 -translate-y-1/2 rounded-lg p-1.5 text-muted-foreground hover:text-foreground"
                  >
                    {showSecret ? (
                      <EyeOff className="size-4" />
                    ) : (
                      <Eye className="size-4" />
                    )}
                  </button>
                </div>
                {webhookUrlChanged && alertConfigQuery.data?.has_secret && (
                  <p className="text-[11px] text-amber-600 dark:text-amber-400">
                    修改 Webhook 地址后原有签名密钥不会自动继承，如需继续签名请重新填写。
                  </p>
                )}
              </div>
            </div>

            {/* Trigger Rules */}
            <div className="space-y-2.5">
              <div className="text-xs font-semibold text-foreground">
                触发条件开关
              </div>
              <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
                <label className="sael-well flex cursor-pointer items-center justify-between gap-3 rounded-xl px-3.5 py-3">
                  <div>
                    <div className="text-xs font-semibold text-foreground">
                      分类器故障
                    </div>
                    <div className="mt-0.5 text-[11px] text-muted-foreground">
                      Jev 超时、不可达或响应异常
                    </div>
                  </div>
                  <Switch
                    aria-label="分类器故障告警"
                    checked={draft.on_classifier_error}
                    disabled={alertConfigQuery.isLoading || saving}
                    onCheckedChange={(checked) =>
                      updateField("on_classifier_error", checked)
                    }
                  />
                </label>

                <label className="sael-well flex cursor-pointer items-center justify-between gap-3 rounded-xl px-3.5 py-3">
                  <div>
                    <div className="text-xs font-semibold text-foreground">
                      数据库异常暂存
                    </div>
                    <div className="mt-0.5 text-[11px] text-muted-foreground">
                      数据库异常时启用本地暂存，避免记录丢失
                    </div>
                  </div>
                  <Switch
                    aria-label="数据库异常暂存告警"
                    checked={draft.on_spool_fallback}
                    disabled={alertConfigQuery.isLoading || saving}
                    onCheckedChange={(checked) =>
                      updateField("on_spool_fallback", checked)
                    }
                  />
                </label>

                <label className="sael-well flex cursor-pointer items-center justify-between gap-3 rounded-xl px-3.5 py-3">
                  <div>
                    <div className="text-xs font-semibold text-foreground">
                      拦截飙升
                    </div>
                    <div className="mt-0.5 text-[11px] text-muted-foreground">
                      单分钟拦截数超过阈值
                    </div>
                  </div>
                  <Switch
                    aria-label="拦截飙升告警"
                    checked={draft.on_block_spike}
                    disabled={alertConfigQuery.isLoading || saving}
                    onCheckedChange={(checked) =>
                      updateField("on_block_spike", checked)
                    }
                  />
                </label>
              </div>
            </div>

            {/* Threshold & Cooldown */}
            <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
              <div className="space-y-1.5">
                <label
                  htmlFor="alert-block-spike-threshold"
                  className="text-xs font-medium text-foreground"
                >
                  拦截飙升阈值（次/分钟）
                </label>
                <Input
                  id="alert-block-spike-threshold"
                  type="number"
                  min={1}
                  max={1000000}
                  step={1}
                  value={draft.block_spike_threshold}
                  disabled={alertConfigQuery.isLoading || saving}
                  onChange={(e) =>
                    updateField("block_spike_threshold", e.target.value)
                  }
                  className="font-mono tabular-nums"
                />
                <p className="text-[11px] text-muted-foreground">
                  范围 1–1,000,000；开启“拦截飙升”开关时生效。
                </p>
              </div>

              <div className="space-y-1.5">
                <label
                  htmlFor="alert-cooldown-seconds"
                  className="text-xs font-medium text-foreground"
                >
                  告警冷却时间（秒）
                </label>
                <Input
                  id="alert-cooldown-seconds"
                  type="number"
                  min={10}
                  max={86400}
                  step={10}
                  value={draft.cooldown_seconds}
                  disabled={alertConfigQuery.isLoading || saving}
                  onChange={(e) =>
                    updateField("cooldown_seconds", e.target.value)
                  }
                  className="font-mono tabular-nums"
                />
                <p className="text-[11px] text-muted-foreground">
                  范围 10–86,400 秒（默认 300 秒），抑制同类告警短时间重复轰炸。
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

            <div className="flex flex-wrap items-center justify-end gap-2">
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
                type="submit"
                disabled={!dirty || saving || alertConfigQuery.isLoading}
              >
                {saving ? (
                  <Loader2 className="size-4 animate-spin" />
                ) : (
                  <Save className="size-4" />
                )}
                <span>{saving ? "保存中…" : "保存告警配置"}</span>
              </Button>
            </div>
          </form>
        )}
      </section>

      {/* Recent Alert Delivery Events */}
      <DataTableShell
        isLoading={alertEventsQuery.isLoading}
        isFetching={alertEventsQuery.isFetching}
        isEmpty={!alertEventsQuery.isLoading && alertEvents.length === 0}
        error={alertEventsQuery.error}
        onRetry={() => void alertEventsQuery.refetch()}
        emptyTitle="暂无告警发送记录"
        emptyDescription="配置 Webhook 并点击上方“发送测试告警”，或待异常事件触发后将在此展示明细。"
        skeletonRows={4}
        skeletonCols={5}
        toolbar={
          <>
            <div className="flex items-center gap-2">
              <BellRing className="size-4 text-teal-500" />
              <h3 className="text-sm font-semibold text-foreground">
                最近告警记录
              </h3>
              <StatusBadge tone="muted" dot={false} size="xs" className="tabular-nums">
                {alertEvents.length} 条
              </StatusBadge>
            </div>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={alertEventsQuery.isFetching}
              onClick={() => void alertEventsQuery.refetch()}
            >
              <RefreshCw
                className={cn(
                  "size-3.5",
                  alertEventsQuery.isFetching && "animate-spin",
                )}
              />
              <span>刷新</span>
            </Button>
          </>
        }
      >
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead className="px-4">时间</TableHead>
              <TableHead>类型</TableHead>
              <TableHead>级别</TableHead>
              <TableHead>标题与消息</TableHead>
              <TableHead className="px-4 text-right">发送结果</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {alertEvents.map((ev) => {
              const sev = severityMeta(ev.severity);
              return (
                <TableRow key={ev.id}>
                  <TableCell className="px-4 font-mono text-xs tabular-nums text-muted-foreground">
                    {formatTime(ev.time, { seconds: true })}
                  </TableCell>
                  <TableCell className="text-xs font-medium text-foreground">
                    {alertKindLabel(ev.kind)}
                  </TableCell>
                  <TableCell>
                    <StatusBadge tone={sev.tone} size="xs">
                      {sev.label}
                    </StatusBadge>
                  </TableCell>
                  <TableCell className="max-w-md whitespace-normal">
                    <div className="text-xs font-medium text-foreground">
                      {ev.title}
                    </div>
                    {ev.message && (
                      <div className="mt-0.5 text-[11px] text-muted-foreground">
                        {ev.message}
                      </div>
                    )}
                    {!ev.delivered && ev.error && (
                      <div className="mt-0.5 font-mono text-[11px] text-rose-600 dark:text-rose-400">
                        {ev.error}
                      </div>
                    )}
                  </TableCell>
                  <TableCell className="px-4 text-right">
                    <StatusBadge
                      tone={ev.delivered ? "ok" : "danger"}
                      size="xs"
                    >
                      {ev.delivered ? "已送达" : "发送失败"}
                    </StatusBadge>
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      </DataTableShell>

      {/* Demoted Compact Prometheus Metrics URL Bar */}
      <section className="sael-card space-y-3 rounded-2xl px-5 py-4">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2.5 text-xs">
            <span className="shrink-0 font-medium text-muted-foreground">
              指标采集地址
            </span>
            <code className="min-w-0 truncate rounded-md bg-well px-2.5 py-1 font-mono text-xs text-foreground">
              {metricsUrl}
            </code>
          </div>
          <CopyButton
            value={metricsUrl}
            text="复制"
            label="复制指标采集地址"
            variant="outline"
            size="sm"
          />
        </div>

        <details className="group overflow-hidden rounded-xl border border-border bg-well/40">
          <summary className="flex cursor-pointer list-none items-center justify-between gap-2 px-3.5 py-2 text-xs font-medium text-muted-foreground select-none hover:bg-well/70 hover:text-foreground">
            <span>Prometheus 采集配置示例</span>
            <ChevronDown
              aria-hidden
              className="size-3.5 transition-transform duration-200 group-open:rotate-180"
            />
          </summary>
          <div className="border-t border-border">
            <div className="flex items-center justify-end px-3 pt-2">
              <CopyButton
                value={scrapeYaml}
                text="复制 YAML"
                label="复制 Prometheus 配置片段"
                variant="ghost"
                size="xs"
              />
            </div>
            <pre className="overflow-x-auto px-3.5 pt-1 pb-3 font-mono text-xs leading-relaxed text-foreground">
              <code>{scrapeYaml}</code>
            </pre>
          </div>
        </details>
      </section>

      <FormNavigationGuard
        dirty={dirty}
        saving={saving}
        message="Webhook 告警配置有未保存的更改"
        saveLabel="保存更改"
        onSave={() => void handleSave()}
        onReset={handleReset}
      />
    </div>
  );
}
