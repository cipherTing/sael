import { useEffect, useState, type FormEvent } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  AlertTriangle,
  Clock,
  Gauge,
  HardDrive,
  Layers,
  Loader2,
  RefreshCw,
  RotateCcw,
  Save,
  Trash2,
} from "lucide-react";
import { APIError } from "@/api/client";
import {
  getReviewCacheStatus,
  purgeReviewCache,
  queryKeys,
  updateReviewCacheConfig,
} from "@/api/endpoints";
import {
  ConfirmDialog,
  ErrorState,
  FormNavigationGuard,
  KpiCard,
} from "@/components/shared";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { formatBytes, formatCount, formatPercent } from "@/lib/format";
import { notifyError, notifySuccess } from "@/lib/notifications";
import { cn } from "@/lib/utils";

const BYTES_PER_MB = 1024 * 1024;
const MAX_MB = 1024 * 1024; // 1 TB
const MEMORY_PRESETS = [
  { mb: 64, label: "64 MB" },
  { mb: 256, label: "256 MB" },
  { mb: 512, label: "512 MB" },
  { mb: 1024, label: "1 GB" },
] as const;
const TTL_PRESETS_DAYS = [1, 7, 30, 90] as const;

export function CacheSection() {
  const queryClient = useQueryClient();

  const cacheQuery = useQuery({
    queryKey: queryKeys.reviewCache,
    queryFn: ({ signal }) => getReviewCacheStatus({ signal }),
  });

  const [ttlDays, setTtlDays] = useState("7");
  const [maxMemoryMb, setMaxMemoryMb] = useState("256");
  const [dirty, setDirty] = useState(false);
  const [saving, setSaving] = useState(false);
  const [validationError, setValidationError] = useState("");
  const [purgeOpen, setPurgeOpen] = useState(false);

  // Strict dirty guard: background refetch must NEVER overwrite unsaved form edits.
  useEffect(() => {
    if (!dirty && cacheQuery.data) {
      setTtlDays(String(cacheQuery.data.ttl_days));
      const mb = Math.max(
        1,
        Math.round(cacheQuery.data.max_bytes / BYTES_PER_MB),
      );
      setMaxMemoryMb(String(mb));
      setValidationError("");
    }
  }, [dirty, cacheQuery.data]);

  function handleReset() {
    if (cacheQuery.data) {
      setTtlDays(String(cacheQuery.data.ttl_days));
      setMaxMemoryMb(
        String(
          Math.max(1, Math.round(cacheQuery.data.max_bytes / BYTES_PER_MB)),
        ),
      );
    }
    setDirty(false);
    setValidationError("");
  }

  async function handleSave(event?: FormEvent) {
    event?.preventDefault();
    const parsedTtl = Number(ttlDays);
    const parsedMb = Number(maxMemoryMb);

    if (!Number.isInteger(parsedTtl) || parsedTtl < 1 || parsedTtl > 3650) {
      setValidationError("缓存有效期须为 1–3,650 之间的整数（天）");
      return;
    }

    if (!Number.isFinite(parsedMb) || parsedMb < 1 || parsedMb > MAX_MB) {
      setValidationError("最大容量须在 1 MB 至 1 TB（1,048,576 MB）之间");
      return;
    }

    const maxBytes = Math.round(parsedMb * BYTES_PER_MB);
    if (maxBytes < BYTES_PER_MB || maxBytes > MAX_MB * BYTES_PER_MB) {
      setValidationError("最大容量超出允许范围（1 MB–1 TB）");
      return;
    }

    setSaving(true);
    setValidationError("");
    try {
      // Strictly send ONLY { ttl_days, max_bytes } — backend uses DisallowUnknownFields().
      const updated = await updateReviewCacheConfig({
        ttl_days: parsedTtl,
        max_bytes: maxBytes,
      });
      queryClient.setQueryData(queryKeys.reviewCache, updated);
      setTtlDays(String(updated.ttl_days));
      setMaxMemoryMb(
        String(Math.max(1, Math.round(updated.max_bytes / BYTES_PER_MB))),
      );
      setDirty(false);
      notifySuccess("审核缓存配置已保存");
      void queryClient.invalidateQueries({ queryKey: queryKeys.runtime });
    } catch (error) {
      notifyError(error);
      if (error instanceof Error) setValidationError(error.message);
    } finally {
      setSaving(false);
    }
  }

  async function handlePurge() {
    try {
      const result = await purgeReviewCache();
      notifySuccess(`已清空 ${formatCount(result.purged)} 条缓存`);
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: queryKeys.reviewCache }),
        queryClient.invalidateQueries({ queryKey: queryKeys.runtime }),
      ]);
    } catch (error) {
      notifyError(error);
      throw error;
    }
  }

  if (cacheQuery.isError) {
    const is503 =
      cacheQuery.error instanceof APIError && cacheQuery.error.status === 503;
    return (
      <section className="sael-card rounded-2xl p-6">
        <ErrorState
          error={cacheQuery.error}
          title={is503 ? "审核缓存未配置或暂不可用" : "审核缓存状态加载失败"}
          description={
            is503
              ? cacheQuery.error.message ||
                "网关当前未启用独立审核缓存 Redis，或缓存实例连接失败，请检查部署配置后重试。"
              : undefined
          }
          onRetry={() => void cacheQuery.refetch()}
        />
      </section>
    );
  }

  const status = cacheQuery.data;
  const hitRatePct =
    status && status.lookups > 0
      ? (status.hits / status.lookups) * 100
      : null;
  const effectiveMax = status
    ? status.effective_max_bytes || status.max_bytes
    : 0;
  const memUsagePct =
    status && effectiveMax > 0
      ? Math.min(100, (status.used_bytes / effectiveMax) * 100)
      : 0;

  const memBarTone =
    memUsagePct >= 90
      ? "from-rose-500 to-pink-500"
      : memUsagePct >= 75
        ? "from-amber-500 to-orange-500"
        : "from-teal-500 to-blue-500";

  return (
    <div className="space-y-6">
      {status && !status.available && (
        <div
          role="alert"
          className="flex items-center gap-2.5 rounded-2xl border border-amber-500/35 bg-amber-500/[0.08] px-4 py-3 text-xs text-amber-900 dark:text-amber-200"
        >
          <AlertTriangle className="size-4 shrink-0 text-amber-600 dark:text-amber-400" />
          <span>审核缓存当前不可用，判定请求已自动降级为实时调用。</span>
        </div>
      )}

      {/* KPI Overview Grid */}
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
        <KpiCard
          label="缓存命中率"
          loading={cacheQuery.isLoading}
          tone="teal"
          icon={<Gauge className="size-4" />}
          value={hitRatePct !== null ? formatPercent(hitRatePct, 1) : "—"}
          subvalue={
            status
              ? `命中 ${formatCount(status.hits)} / 查询 ${formatCount(status.lookups)}`
              : undefined
          }
        />

        <KpiCard
          label="缓存条目数"
          loading={cacheQuery.isLoading}
          tone="blue"
          icon={<Layers className="size-4" />}
          value={status ? formatCount(status.entries) : "—"}
          subvalue="当前已缓存的判定结果"
        />

        <KpiCard
          label="内存使用"
          loading={cacheQuery.isLoading}
          tone={memUsagePct >= 90 ? "rose" : memUsagePct >= 75 ? "amber" : "default"}
          icon={<HardDrive className="size-4" />}
          value={status ? formatBytes(status.used_bytes) : "—"}
          subvalue={
            status
              ? `配额 ${formatBytes(effectiveMax)} (${formatPercent(memUsagePct, 1)})`
              : undefined
          }
          footer={
            status ? (
              <div className="mt-1 h-1.5 w-full overflow-hidden rounded-full bg-slate-200 dark:bg-slate-800">
                <div
                  className={cn(
                    "h-full rounded-full bg-gradient-to-r transition-all duration-300",
                    memBarTone,
                  )}
                  style={{ width: `${memUsagePct}%` }}
                />
              </div>
            ) : undefined
          }
        />
      </div>

      {/* Cache Configuration Form */}
      <section className="sael-card rounded-2xl p-5 sm:p-6">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div>
            <h2 className="text-base font-semibold text-foreground">
              缓存容量与有效期
            </h2>
            <p className="mt-0.5 text-xs leading-relaxed text-muted-foreground">
              仅缓存条件判定结果，身份认证与拦截动作保持实时计算。
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={cacheQuery.isFetching}
              onClick={() => void cacheQuery.refetch()}
            >
              <RefreshCw
                className={cn(
                  "size-3.5",
                  cacheQuery.isFetching && "animate-spin",
                )}
              />
              <span>刷新指标</span>
            </Button>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={cacheQuery.isLoading}
              onClick={() => setPurgeOpen(true)}
              className="text-rose-600 hover:border-rose-500/40 hover:bg-rose-500/10 hover:text-rose-700 dark:text-rose-400 dark:hover:text-rose-300"
            >
              <Trash2 className="size-3.5" />
              <span>清空缓存</span>
            </Button>
          </div>
        </div>

        <form onSubmit={(e) => void handleSave(e)} className="mt-5 space-y-5">
          <div className="grid grid-cols-1 gap-5 md:grid-cols-2">
            <div className="space-y-2">
              <label
                htmlFor="cache-ttl-days"
                className="flex items-center gap-1.5 text-xs font-medium text-foreground"
              >
                <Clock className="size-3.5 text-muted-foreground" />
                <span>缓存有效期（天）</span>
              </label>
              <Input
                id="cache-ttl-days"
                type="number"
                min={1}
                max={3650}
                step={1}
                value={ttlDays}
                disabled={cacheQuery.isLoading || saving}
                onChange={(e) => {
                  setTtlDays(e.target.value);
                  setDirty(true);
                  if (validationError) setValidationError("");
                }}
                className="font-mono tabular-nums"
              />
              <div className="flex flex-wrap items-center gap-1.5">
                {TTL_PRESETS_DAYS.map((days) => {
                  const active = Number(ttlDays) === days;
                  return (
                    <button
                      key={days}
                      type="button"
                      onClick={() => {
                        setTtlDays(String(days));
                        setDirty(true);
                        if (validationError) setValidationError("");
                      }}
                      className={cn(
                        "cursor-pointer rounded-lg border px-2.5 py-1 text-xs font-medium tabular-nums transition-colors",
                        active
                          ? "border-teal-500/40 bg-teal-500/12 text-teal-700 dark:text-teal-300"
                          : "border-border bg-well text-muted-foreground hover:text-foreground",
                      )}
                    >
                      {days} 天
                    </button>
                  );
                })}
              </div>
              <p className="text-[11px] text-muted-foreground">
                合法范围 1–3,650 天；修改后将应用于新写入的缓存条目。
              </p>
            </div>

            <div className="space-y-2">
              <label
                htmlFor="cache-max-memory-mb"
                className="flex items-center gap-1.5 text-xs font-medium text-foreground"
              >
                <HardDrive className="size-3.5 text-muted-foreground" />
                <span>最大内存容量（MB）</span>
              </label>
              <Input
                id="cache-max-memory-mb"
                type="number"
                min={1}
                max={MAX_MB}
                step={1}
                value={maxMemoryMb}
                disabled={cacheQuery.isLoading || saving}
                onChange={(e) => {
                  setMaxMemoryMb(e.target.value);
                  setDirty(true);
                  if (validationError) setValidationError("");
                }}
                className="font-mono tabular-nums"
              />
              <div className="flex flex-wrap items-center gap-1.5">
                {MEMORY_PRESETS.map((preset) => {
                  const active = Number(maxMemoryMb) === preset.mb;
                  return (
                    <button
                      key={preset.mb}
                      type="button"
                      onClick={() => {
                        setMaxMemoryMb(String(preset.mb));
                        setDirty(true);
                        if (validationError) setValidationError("");
                      }}
                      className={cn(
                        "cursor-pointer rounded-lg border px-2.5 py-1 text-xs font-medium tabular-nums transition-colors",
                        active
                          ? "border-teal-500/40 bg-teal-500/12 text-teal-700 dark:text-teal-300"
                          : "border-border bg-well text-muted-foreground hover:text-foreground",
                      )}
                    >
                      {preset.label}
                    </button>
                  );
                })}
              </div>
              <p className="text-[11px] text-muted-foreground">
                范围 1 MB–1 TB。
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
            <Button
              type="submit"
              disabled={!dirty || saving || cacheQuery.isLoading}
            >
              {saving ? (
                <Loader2 className="size-4 animate-spin" />
              ) : (
                <Save className="size-4" />
              )}
              <span>{saving ? "保存中…" : "保存缓存配置"}</span>
            </Button>
          </div>
        </form>
      </section>

      <ConfirmDialog
        open={purgeOpen}
        onOpenChange={setPurgeOpen}
        tone="danger"
        title="确认清空全部审核缓存？"
        description={
          <span>
            此操作将立即删除当前缓存中的全部{" "}
            <strong className="font-semibold text-foreground">
              {status ? formatCount(status.entries) : "—"}
            </strong>{" "}
            条缓存，后续请求将重新调用分类器实时评估，且操作不可撤销。
          </span>
        }
        confirmLabel="确认清空缓存"
        onConfirm={handlePurge}
      />

      <FormNavigationGuard
        dirty={dirty}
        saving={saving}
        message="审核缓存配置有未保存的更改"
        saveLabel="保存更改"
        onSave={() => void handleSave()}
        onReset={handleReset}
      />
    </div>
  );
}
