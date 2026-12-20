import { useMemo, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ArrowRight,
  Clock,
  GitCommitHorizontal,
  History,
  RefreshCw,
  RotateCcw,
  User,
} from "lucide-react";
import {
  listPolicyChanges,
  queryKeys,
  rollbackPolicyChange,
} from "@/api/endpoints";
import type { Policy, PolicyChange } from "@/api/types";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { EmptyState } from "@/components/shared/EmptyState";
import { ErrorState } from "@/components/shared/ErrorState";
import { StatusBadge } from "@/components/shared/StatusBadge";
import { Button } from "@/components/ui/button";
import { formatRelative, formatTime } from "@/lib/format";
import { notifyError, notifySuccess } from "@/lib/notifications";
import { cn } from "@/lib/utils";
import { diffPolicySnapshots } from "./sceneHelpers";

export type PolicyHistoryTabProps = {
  onPolicyRolledBack: (restored: Policy) => Promise<void>;
};

export function PolicyHistoryTab({
  onPolicyRolledBack,
}: PolicyHistoryTabProps) {
  const queryClient = useQueryClient();
  const [selectedKey, setSelectedKey] = useState<string | null>(null);
  const [rollbackTarget, setRollbackTarget] = useState<PolicyChange | null>(
    null,
  );

  const historyQuery = useQuery({
    queryKey: queryKeys.policyChanges,
    queryFn: ({ signal }) => listPolicyChanges({ signal }),
    staleTime: 15_000,
  });

  const changes = historyQuery.data ?? [];

  const getChangeKey = (c: PolicyChange, idx: number) =>
    c.id !== undefined ? String(c.id) : `${c.time}-${idx}`;

  const selectedEntry = useMemo(() => {
    if (changes.length === 0) return null;
    if (selectedKey) {
      const found = changes.find((c, i) => getChangeKey(c, i) === selectedKey);
      if (found) return found;
    }
    return changes[0];
  }, [changes, selectedKey]);

  const structuredDiff = useMemo(
    () =>
      selectedEntry
        ? diffPolicySnapshots(selectedEntry.before, selectedEntry.after)
        : null,
    [selectedEntry],
  );

  async function confirmRollback() {
    if (!rollbackTarget || rollbackTarget.id === undefined) return;
    try {
      const restored = await rollbackPolicyChange(rollbackTarget.id);
      await onPolicyRolledBack(restored);
      await queryClient.invalidateQueries({
        queryKey: queryKeys.policyChanges,
      });
      notifySuccess("已撤销此次变更并回滚至变更前策略");
    } catch (err) {
      notifyError(err);
      throw err;
    }
  }

  if (historyQuery.isError) {
    return (
      <ErrorState
        error={historyQuery.error}
        title="策略变更历史加载失败"
        onRetry={() => void historyQuery.refetch()}
      />
    );
  }

  if (historyQuery.isPending) {
    return (
      <div className="space-y-3" role="status" aria-label="加载策略变更历史">
        <div className="sael-skeleton h-20 rounded-2xl" />
        <div className="sael-skeleton h-64 rounded-2xl" />
      </div>
    );
  }

  if (changes.length === 0) {
    return (
      <div className="sael-card rounded-2xl">
        <EmptyState
          icon={<History className="size-5" />}
          title="暂无策略变更记录"
          description="保存任意策略调整后，系统将自动归档前后快照并支持一键回滚。"
          action={
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => void historyQuery.refetch()}
            >
              <RefreshCw className="size-3.5" />
              刷新历史
            </Button>
          }
        />
      </div>
    );
  }

  return (
    <div className="grid grid-cols-1 gap-5 xl:grid-cols-12">
      {/* Left: Chronological Timeline */}
      <aside className="sael-card flex flex-col overflow-hidden rounded-2xl xl:col-span-5">
        <div className="flex items-center justify-between gap-2 border-b border-border px-4 py-3.5">
          <div className="flex items-center gap-2">
            <History className="size-4 text-primary" />
            <h2 className="text-sm font-semibold text-foreground">
              变更时间线
            </h2>
            <span className="rounded-full bg-well px-2 py-0.5 text-[11px] font-medium tabular-nums text-muted-foreground ring-1 ring-border">
              {changes.length}
            </span>
          </div>
          <Button
            type="button"
            variant="ghost"
            size="xs"
            disabled={historyQuery.isFetching}
            onClick={() => void historyQuery.refetch()}
          >
            <RefreshCw
              className={cn(
                "size-3.5",
                historyQuery.isFetching && "animate-spin",
              )}
            />
            刷新
          </Button>
        </div>

        <div className="max-h-[680px] divide-y divide-border overflow-y-auto">
          {changes.map((change, idx) => {
            const key = getChangeKey(change, idx);
            const active = selectedEntry === change;
            const summary = diffPolicySnapshots(change.before, change.after);
            return (
              <div
                key={key}
                data-testid={`policy-change-row-${key}`}
                onClick={() => setSelectedKey(key)}
                className={cn(
                  "cursor-pointer px-4 py-3.5 transition-colors hover:bg-well/60",
                  active &&
                    "bg-teal-500/[0.08] ring-1 ring-inset ring-teal-500/25",
                )}
              >
                <div className="flex items-start justify-between gap-2">
                  <div className="min-w-0 space-y-1">
                    <div className="flex flex-wrap items-center gap-1.5 text-xs">
                      <GitCommitHorizontal className="size-3.5 shrink-0 text-primary" />
                      <span className="font-semibold text-foreground">
                        {change.id !== undefined ? `版本 #${change.id}` : `变更 #${changes.length - idx}`}
                      </span>
                      <span className="inline-flex items-center gap-1 text-muted-foreground">
                        <User className="size-3" />
                        {change.actor || "admin"}
                      </span>
                    </div>
                    <div className="flex items-center gap-1.5 text-[11px] tabular-nums text-muted-foreground">
                      <Clock className="size-3" />
                      <span>{formatTime(change.time, { seconds: true })}</span>
                      <span>·</span>
                      <span>{formatRelative(change.time)}</span>
                    </div>
                  </div>
                </div>

                {/* Quick diff pills */}
                <div className="mt-2.5 flex flex-wrap gap-1.5">
                  {summary.addedCount > 0 && (
                    <StatusBadge tone="ok" dot={false} size="xs">
                      +{summary.addedCount} 新增场景
                    </StatusBadge>
                  )}
                  {summary.modifiedCount > 0 && (
                    <StatusBadge tone="warn" dot={false} size="xs">
                      ~{summary.modifiedCount} 修改场景
                    </StatusBadge>
                  )}
                  {summary.removedCount > 0 && (
                    <StatusBadge tone="danger" dot={false} size="xs">
                      -{summary.removedCount} 删除场景
                    </StatusBadge>
                  )}
                  {summary.reorderedCount > 0 && (
                    <StatusBadge tone="info" dot={false} size="xs">
                      ↕{summary.reorderedCount} 优先级调整
                    </StatusBadge>
                  )}
                  {summary.topLevel.map((item) => (
                    <StatusBadge
                      key={item.field}
                      tone="blue"
                      dot={false}
                      size="xs"
                    >
                      {item.label}
                    </StatusBadge>
                  ))}
                  {summary.scenes.length === 0 &&
                    summary.topLevel.length === 0 && (
                      <StatusBadge tone="muted" dot={false} size="xs">
                        快照归档（无结构差异）
                      </StatusBadge>
                    )}
                </div>
              </div>
            );
          })}
        </div>
      </aside>

      {/* Right: Structured Diff Viewer */}
      <section className="sael-card flex flex-col overflow-hidden rounded-2xl xl:col-span-7">
        {selectedEntry && structuredDiff && (
          <>
            <div className="flex flex-wrap items-center justify-between gap-3 border-b border-border px-5 py-3.5">
              <div className="space-y-0.5">
                <h3 className="text-sm font-semibold text-foreground">
                  变更详情对比
                  {selectedEntry.id !== undefined
                    ? `（版本 #${selectedEntry.id}）`
                    : ""}
                </h3>
                <p className="text-xs text-muted-foreground">
                  操作人：{selectedEntry.actor || "admin"} · 时间：
                  {formatTime(selectedEntry.time, { seconds: true })}
                </p>
              </div>

              {selectedEntry.id !== undefined && (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => setRollbackTarget(selectedEntry)}
                >
                  <RotateCcw className="size-3.5" />
                  回滚至此版前
                </Button>
              )}
            </div>

            <div className="flex-1 space-y-4 overflow-y-auto p-5">
              {structuredDiff.topLevel.length === 0 &&
              structuredDiff.scenes.length === 0 ? (
                <EmptyState
                  compact
                  title="本次归档无字段变更"
                  description="该版本未产生策略字段差异。"
                />
              ) : (
                    <>
                      {/* Top-level changes */}
                      {structuredDiff.topLevel.length > 0 && (
                        <div className="space-y-2">
                          <h4 className="text-xs font-semibold tracking-wider text-muted-foreground uppercase">
                            全局配置变更
                          </h4>
                          <div className="space-y-2">
                            {structuredDiff.topLevel.map((item) => (
                              <div
                                key={item.field}
                                className="sael-well flex flex-wrap items-center justify-between gap-2 rounded-xl px-3.5 py-2.5 text-xs"
                              >
                                <span className="font-medium text-foreground">
                                  {item.label}
                                </span>
                                <div className="flex flex-wrap items-center gap-2 font-mono">
                                  <span className="rounded bg-rose-500/12 px-2 py-0.5 text-rose-700 line-through dark:text-rose-300">
                                    {item.before}
                                  </span>
                                  <ArrowRight className="size-3 text-muted-foreground" />
                                  <span className="rounded bg-emerald-500/12 px-2 py-0.5 text-emerald-700 dark:text-emerald-300">
                                    {item.after}
                                  </span>
                                </div>
                              </div>
                            ))}
                          </div>
                        </div>
                      )}

                      {/* Scene-level changes */}
                      {structuredDiff.scenes.length > 0 && (
                        <div className="space-y-2.5">
                          <h4 className="text-xs font-semibold tracking-wider text-muted-foreground uppercase">
                            场景级变更明细
                          </h4>
                          {structuredDiff.scenes.map((sceneDiff) => (
                            <div
                              key={`${sceneDiff.kind}-${sceneDiff.id}`}
                              data-testid={`scene-diff-${sceneDiff.id}`}
                              className={cn(
                                "rounded-xl border p-3.5 text-xs",
                                sceneDiff.kind === "added"
                                  ? "border-emerald-500/35 bg-emerald-500/[0.06]"
                                  : sceneDiff.kind === "removed"
                                    ? "border-rose-500/35 bg-rose-500/[0.06]"
                                    : sceneDiff.kind === "modified"
                                      ? "border-amber-500/35 bg-amber-500/[0.06]"
                                      : "border-sky-500/30 bg-sky-500/[0.05]",
                              )}
                            >
                              <div className="flex flex-wrap items-center justify-between gap-2">
                                <span className="font-semibold text-foreground">
                                  {sceneDiff.name}
                                </span>
                                <StatusBadge
                                  tone={
                                    sceneDiff.kind === "added"
                                      ? "ok"
                                      : sceneDiff.kind === "removed"
                                        ? "danger"
                                        : sceneDiff.kind === "modified"
                                          ? "warn"
                                          : "info"
                                  }
                                  dot={false}
                                  size="xs"
                                >
                                  {sceneDiff.kind === "added"
                                    ? "新增场景"
                                    : sceneDiff.kind === "removed"
                                      ? "删除场景"
                                      : sceneDiff.kind === "modified"
                                        ? "修改场景"
                                        : "调整优先级"}
                                </StatusBadge>
                              </div>

                              {sceneDiff.fieldChanges.length > 0 && (
                                <ul className="mt-2 space-y-1 text-muted-foreground">
                                  {sceneDiff.fieldChanges.map((fc) => (
                                    <li key={fc}>• {fc}</li>
                                  ))}
                                </ul>
                              )}

                              {sceneDiff.conditionChanges.length > 0 && (
                                <div className="mt-2.5 flex flex-wrap gap-1.5">
                                  {sceneDiff.conditionChanges.map((cc) => (
                                    <span
                                      key={`${cc.kind}-${cc.question}`}
                                      className={cn(
                                        "inline-flex items-center gap-1 rounded-lg border px-2 py-0.5 text-[11px] tabular-nums",
                                        cc.kind === "added"
                                          ? "border-emerald-500/35 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300"
                                          : cc.kind === "removed"
                                            ? "border-rose-500/35 bg-rose-500/10 text-rose-700 dark:text-rose-300"
                                            : "border-amber-500/35 bg-amber-500/10 text-amber-700 dark:text-amber-300",
                                      )}
                                    >
                                      <span>
                                        {cc.kind === "added"
                                          ? "+"
                                          : cc.kind === "removed"
                                            ? "-"
                                            : "~"}
                                      </span>
                                      <span className="font-medium">
                                        {cc.label}
                                      </span>
                                      <span>{cc.detail}</span>
                                    </span>
                                  ))}
                                </div>
                              )}
                            </div>
                          ))}
                        </div>
                      )}
                    </>
                  )}
            </div>
          </>
        )}
      </section>

      {/* Rollback ConfirmDialog */}
      <ConfirmDialog
        open={Boolean(rollbackTarget)}
        onOpenChange={(open) => {
          if (!open) setRollbackTarget(null);
        }}
        tone="warn"
        title="确认回滚至此版前？"
        description={
          rollbackTarget ? (
            <div className="space-y-1.5">
              <p>
                即将撤销{" "}
                <strong className="text-foreground">
                  变更 #{rollbackTarget.id}
                </strong>
                （{formatTime(rollbackTarget.time, { seconds: true })}，操作人：
                {rollbackTarget.actor || "admin"}），将线上内容安全策略回滚至此次变更前的快照状态。
              </p>
              <p className="text-xs text-muted-foreground">
                回滚后将立即生效并记录一条新的变更审计日志，本地未保存草稿也会同步更新。
              </p>
            </div>
          ) : null
        }
        confirmLabel="确认回滚"
        onConfirm={confirmRollback}
      />
    </div>
  );
}
