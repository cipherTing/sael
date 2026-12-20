import { useEffect, useState, type FormEvent } from "react";
import {
  AlertTriangle,
  CalendarClock,
  FileText,
  KeyRound,
  Loader2,
  RefreshCw,
  RotateCcw,
  Save,
  Shield,
} from "lucide-react";
import { APIError } from "@/api/client";
import {
  ConfirmDialog,
  FormNavigationGuard,
  StatusBadge,
} from "@/components/shared";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { useConsole } from "@/layout/ConsoleContext";
import { formatTime } from "@/lib/format";
import { notifyError, notifySuccess } from "@/lib/notifications";
import { cn } from "@/lib/utils";

const RETENTION_PRESETS = [7, 30, 90, 365] as const;
const IDLE_DAYS_PRESETS = [7, 30, 90] as const;
const PREVIEW_PRESETS = [
  { value: 0, label: "0（不保存）" },
  { value: 120, label: "120 字" },
  { value: 300, label: "300 字" },
  { value: 1000, label: "1000 字" },
] as const;

type StorageDraft = {
  retention_days: string;
  preview_chars: string;
  trusted_key_idle_days: string;
};

function draftFromPolicy(policy: {
  retention_days: number | null;
  preview_chars: number | null;
  trusted_key_idle_days?: number;
}): StorageDraft {
  return {
    retention_days: String(policy.retention_days ?? 30),
    preview_chars: String(
      policy.preview_chars === null || policy.preview_chars === undefined
        ? 120
        : policy.preview_chars,
    ),
    trusted_key_idle_days: String(
      policy.trusted_key_idle_days && policy.trusted_key_idle_days > 0
        ? policy.trusted_key_idle_days
        : 30,
    ),
  };
}

export function StorageSection() {
  const { policy, savePolicy, reloadPolicy } = useConsole();

  const [draft, setDraft] = useState<StorageDraft>(() =>
    draftFromPolicy(policy),
  );
  const [dirty, setDirty] = useState(false);
  const [saving, setSaving] = useState(false);
  const [toggling, setToggling] = useState(false);
  const [disableDialogOpen, setDisableDialogOpen] = useState(false);
  const [validationError, setValidationError] = useState("");
  const [conflictMessage, setConflictMessage] = useState("");
  const [reloading, setReloading] = useState(false);

  // Strict dirty guard: external policy refetch must NEVER wipe unsaved edits.
  useEffect(() => {
    if (!dirty) {
      setDraft(draftFromPolicy(policy));
      setValidationError("");
    }
  }, [dirty, policy]);

  function updateField<K extends keyof StorageDraft>(
    key: K,
    value: StorageDraft[K],
  ) {
    setDraft((prev) => ({ ...prev, [key]: value }));
    setDirty(true);
    if (validationError) setValidationError("");
  }

  function handleReset() {
    setDraft(draftFromPolicy(policy));
    setDirty(false);
    setValidationError("");
    setConflictMessage("");
  }

  async function handleReloadLatest() {
    setReloading(true);
    try {
      await reloadPolicy();
      setDirty(false);
      setConflictMessage("");
      setValidationError("");
      notifySuccess("已重新载入线上最新策略配置");
    } catch (error) {
      notifyError(error);
    } finally {
      setReloading(false);
    }
  }

  async function applyGlobalEnabled(nextEnabled: boolean) {
    setToggling(true);
    setConflictMessage("");
    try {
      await savePolicy({
        enabled: nextEnabled,
        expected_updated_at: policy.updated_at,
      });
      notifySuccess(
        nextEnabled ? "已开启全局安全审核" : "已关闭全局安全审核",
      );
    } catch (error) {
      if (error instanceof APIError && error.status === 409) {
        setConflictMessage(
          error.message || "线上策略已被其他管理员修改，请先载入最新配置后重试。",
        );
      }
      notifyError(error);
      throw error;
    } finally {
      setToggling(false);
    }
  }

  function handleSwitchChange(checked: boolean) {
    if (!checked && policy.enabled) {
      setDisableDialogOpen(true);
      return;
    }
    void applyGlobalEnabled(true).catch(() => {});
  }

  async function handleSave(event?: FormEvent) {
    event?.preventDefault();
    const retentionDays = Number(draft.retention_days);
    const previewChars = Number(draft.preview_chars);
    const idleDays = Number(draft.trusted_key_idle_days);

    if (
      !Number.isInteger(retentionDays) ||
      retentionDays < 1 ||
      retentionDays > 3650
    ) {
      setValidationError("数据保留天数须为 1–3650 之间的整数");
      return;
    }
    if (
      !Number.isInteger(previewChars) ||
      previewChars < 0 ||
      previewChars > 10000
    ) {
      setValidationError("摘要保留字数须为 0–10,000 之间的整数（0 表示不保存）");
      return;
    }
    if (!Number.isInteger(idleDays) || idleDays < 1 || idleDays > 3650) {
      setValidationError("可信凭证闲置回收天数须为 1–3,650 之间的整数");
      return;
    }

    setSaving(true);
    setValidationError("");
    setConflictMessage("");
    try {
      await savePolicy({
        retention_days: retentionDays,
        preview_chars: previewChars,
        trusted_key_idle_days: idleDays,
        expected_updated_at: policy.updated_at,
      });
      setDirty(false);
      notifySuccess("数据保留与摘要配置已保存");
    } catch (error) {
      if (error instanceof APIError && error.status === 409) {
        setConflictMessage(
          error.message || "线上策略已更新，请载入最新配置后再提交更改。",
        );
      }
      notifyError(error);
    } finally {
      setSaving(false);
    }
  }

  const previewZero = Number(draft.preview_chars) === 0;

  return (
    <div className="space-y-6">
      {/* 409 Optimistic Concurrency Conflict Banner */}
      {conflictMessage && (
        <div
          role="alert"
          className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-amber-500/35 bg-amber-500/[0.08] px-4 py-3.5 text-xs text-amber-900 dark:text-amber-200"
        >
          <div className="flex items-start gap-2.5">
            <AlertTriangle className="mt-0.5 size-4 shrink-0 text-amber-600 dark:text-amber-400" />
            <div>
              <p className="font-semibold">检测到策略版本冲突</p>
              <p className="mt-0.5 opacity-90">{conflictMessage}</p>
            </div>
          </div>
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={reloading}
            onClick={() => void handleReloadLatest()}
          >
            {reloading ? (
              <Loader2 className="size-3.5 animate-spin" />
            ) : (
              <RefreshCw className="size-3.5" />
            )}
            <span>载入线上最新配置</span>
          </Button>
        </div>
      )}

      {/* Global Moderation Master Switch Card */}
      <section
        className={cn(
          "sael-card rounded-2xl p-5 sm:p-6",
          !policy.enabled && "border-amber-500/30",
        )}
      >
        <div className="flex flex-wrap items-center justify-between gap-4">
          <div className="flex items-start gap-3">
            <span
              className={cn(
                "inline-flex size-10 shrink-0 items-center justify-center rounded-xl ring-1",
                policy.enabled
                  ? "bg-emerald-500/12 text-emerald-600 ring-emerald-500/25 dark:text-emerald-300"
                  : "bg-amber-500/12 text-amber-600 ring-amber-500/25 dark:text-amber-300",
              )}
            >
              <Shield className="size-5" />
            </span>
            <div>
              <h2 className="text-base font-semibold text-foreground">
                全局安全审核总开关
              </h2>
              <p className="mt-1 max-w-2xl text-xs leading-relaxed text-muted-foreground">
                控制主代理网关是否对流经请求执行安全分类审核与场景策略判定。关闭后所有代理流量将直接透传上游（不影响独立审核
                API 开关）。
              </p>
            </div>
          </div>

          <div className="flex items-center gap-3">
            {toggling && (
              <Loader2 className="size-3.5 animate-spin text-muted-foreground" />
            )}
            <Switch
              aria-label="全局安全审核总开关"
              checked={policy.enabled}
              disabled={toggling}
              onCheckedChange={handleSwitchChange}
            />
          </div>
        </div>
      </section>

      {/* Data Retention, Preview Chars & Trusted Key Idle Form */}
      <section className="sael-card rounded-2xl p-5 sm:p-6">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h2 className="text-base font-semibold text-foreground">
              数据保留周期与摘要配置
            </h2>
            <p className="mt-0.5 text-xs text-muted-foreground">
              控制审计事件落库周期、文本摘要截取长度及可信凭证闲置自动回收天数。
            </p>
          </div>
          {policy.updated_at && (
            <span className="text-xs tabular-nums text-muted-foreground">
              策略版本：{formatTime(policy.updated_at, { seconds: true })}
            </span>
          )}
        </div>

        <form noValidate onSubmit={(e) => void handleSave(e)} className="mt-5 space-y-5">
          <div className="grid grid-cols-1 gap-5 lg:grid-cols-3">
            {/* retention_days */}
            <div className="sael-well flex flex-col justify-between space-y-3 rounded-2xl p-4">
              <div className="space-y-2">
                <label
                  htmlFor="storage-retention-days"
                  className="flex items-center gap-1.5 text-xs font-semibold text-foreground"
                >
                  <CalendarClock className="size-3.5 text-teal-500" />
                  <span>数据保留天数</span>
                </label>
                <Input
                  id="storage-retention-days"
                  type="number"
                  min={1}
                  max={3650}
                  step={1}
                  value={draft.retention_days}
                  disabled={saving}
                  onChange={(e) =>
                    updateField("retention_days", e.target.value)
                  }
                  className="font-mono tabular-nums"
                />
                <div className="flex flex-wrap gap-1.5">
                  {RETENTION_PRESETS.map((days) => {
                    const active = Number(draft.retention_days) === days;
                    return (
                      <button
                        key={days}
                        type="button"
                        onClick={() =>
                          updateField("retention_days", String(days))
                        }
                        className={cn(
                          "cursor-pointer rounded-lg border px-2 py-0.5 text-[11px] font-medium tabular-nums transition-colors",
                          active
                            ? "border-teal-500/40 bg-teal-500/12 text-teal-700 dark:text-teal-300"
                            : "border-border bg-card text-muted-foreground hover:text-foreground",
                        )}
                      >
                        {days} 天
                      </button>
                    );
                  })}
                </div>
              </div>
              <p className="text-[11px] leading-relaxed text-muted-foreground">
                默认 30 天（1–3,650 天）。每日定时清理过期审核记录、聚合统计、历史会话冻结以及操作审计与告警记录。
              </p>
            </div>

            {/* preview_chars */}
            <div className="sael-well flex flex-col justify-between space-y-3 rounded-2xl p-4">
              <div className="space-y-2">
                <div className="flex items-center justify-between gap-2">
                  <label
                    htmlFor="storage-preview-chars"
                    className="flex items-center gap-1.5 text-xs font-semibold text-foreground"
                  >
                    <FileText className="size-3.5 text-blue-500" />
                    <span>摘要保留字数</span>
                  </label>
                  {previewZero && (
                    <StatusBadge tone="muted" size="xs" dot={false}>
                      不保存摘要
                    </StatusBadge>
                  )}
                </div>
                <Input
                  id="storage-preview-chars"
                  type="number"
                  min={0}
                  max={10000}
                  step={1}
                  value={draft.preview_chars}
                  disabled={saving}
                  onChange={(e) => updateField("preview_chars", e.target.value)}
                  className="font-mono tabular-nums"
                />
                <div className="flex flex-wrap gap-1.5">
                  {PREVIEW_PRESETS.map((preset) => {
                    const active = Number(draft.preview_chars) === preset.value;
                    return (
                      <button
                        key={preset.value}
                        type="button"
                        onClick={() =>
                          updateField("preview_chars", String(preset.value))
                        }
                        className={cn(
                          "cursor-pointer rounded-lg border px-2 py-0.5 text-[11px] font-medium tabular-nums transition-colors",
                          active
                            ? "border-teal-500/40 bg-teal-500/12 text-teal-700 dark:text-teal-300"
                            : "border-border bg-card text-muted-foreground hover:text-foreground",
                        )}
                      >
                        {preset.label}
                      </button>
                    );
                  })}
                </div>
              </div>
              <p className="text-[11px] leading-relaxed text-muted-foreground">
                范围 0–10,000 字。设为{" "}
                <strong className="font-semibold text-foreground">0</strong>{" "}
                时完全不保存正文摘要，仅记录元数据与规则命中结果。
              </p>
            </div>

            {/* trusted_key_idle_days */}
            <div className="sael-well flex flex-col justify-between space-y-3 rounded-2xl p-4">
              <div className="space-y-2">
                <label
                  htmlFor="storage-trusted-key-idle-days"
                  className="flex items-center gap-1.5 text-xs font-semibold text-foreground"
                >
                  <KeyRound className="size-3.5 text-amber-500" />
                  <span>可信凭证闲置回收（天）</span>
                </label>
                <Input
                  id="storage-trusted-key-idle-days"
                  type="number"
                  min={1}
                  max={3650}
                  step={1}
                  value={draft.trusted_key_idle_days}
                  disabled={saving}
                  onChange={(e) =>
                    updateField("trusted_key_idle_days", e.target.value)
                  }
                  className="font-mono tabular-nums"
                />
                <div className="flex flex-wrap gap-1.5">
                  {IDLE_DAYS_PRESETS.map((days) => {
                    const active = Number(draft.trusted_key_idle_days) === days;
                    return (
                      <button
                        key={days}
                        type="button"
                        onClick={() =>
                          updateField("trusted_key_idle_days", String(days))
                        }
                        className={cn(
                          "cursor-pointer rounded-lg border px-2 py-0.5 text-[11px] font-medium tabular-nums transition-colors",
                          active
                            ? "border-teal-500/40 bg-teal-500/12 text-teal-700 dark:text-teal-300"
                            : "border-border bg-card text-muted-foreground hover:text-foreground",
                        )}
                      >
                        {days} 天
                      </button>
                    );
                  })}
                </div>
              </div>
              <p className="text-[11px] leading-relaxed text-muted-foreground">
                默认 30 天（1–3,650 天）。可信凭证连续无请求超过该天数后将自动回收其免审/抽样状态。
              </p>
            </div>
          </div>

          {validationError && (
            <p
              role="alert"
              className="rounded-xl border border-rose-500/30 bg-rose-500/[0.06] px-3.5 py-2.5 text-xs text-rose-700 dark:text-rose-300"
            >
              {validationError}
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
            <Button type="submit" disabled={!dirty || saving}>
              {saving ? (
                <Loader2 className="size-4 animate-spin" />
              ) : (
                <Save className="size-4" />
              )}
              <span>{saving ? "保存中…" : "保存存储与保留配置"}</span>
            </Button>
          </div>
        </form>
      </section>

      {/* Risk Confirmation Dialog when Disabling Global Moderation */}
      <ConfirmDialog
        open={disableDialogOpen}
        onOpenChange={setDisableDialogOpen}
        tone="danger"
        title="确认关闭全局安全审核？"
        description="关闭后，主网关将停止对所有上游代理流量执行安全分类与策略拦截，高风险请求将被直接放行。请确认您已充分评估生产风险。"
        requirePhrase="关闭全局审核"
        confirmLabel="确认关闭全局审核"
        onConfirm={() => applyGlobalEnabled(false)}
      />

      <FormNavigationGuard
        dirty={dirty}
        saving={saving}
        message="数据保留与摘要配置有未保存的更改"
        saveLabel="保存更改"
        onSave={() => void handleSave()}
        onReset={handleReset}
      />
    </div>
  );
}
