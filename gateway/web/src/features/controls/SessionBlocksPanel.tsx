import { useEffect, useMemo, useState } from "react";
import { Link, useSearchParams } from "react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ArrowUpRight,
  Clock,
  Flame,
  Loader2,
  Search,
  ShieldCheck,
  X,
} from "lucide-react";
import {
  listSessionBlocks,
  queryKeys,
  unfreezeSessionBlock,
  unfreezeSessionBlocksBatch,
} from "@/api/endpoints";
import type { SessionBlock } from "@/api/types";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import {
  ConfirmDialog,
  CopyButton,
  DataTableShell,
  HelpTip,
  StatusBadge,
} from "@/components/shared";
import { useConsole } from "@/layout/ConsoleContext";
import { formatCount, formatTime, formatTTL } from "@/lib/format";
import { notifyError, notifySuccess } from "@/lib/notifications";
import { cn } from "@/lib/utils";
import {
  buildSessionBlockEventsLink,
  classifySessionScope,
  computeRemainingTTL,
  sessionScopeLabel,
} from "./controlsUtils";

type ScopeFilter = "all" | "explicit" | "history";

type SessionBlocksPanelProps = {
  onTotalChange?: (total: number) => void;
};

export function SessionBlocksPanel({ onTotalChange }: SessionBlocksPanelProps) {
  const queryClient = useQueryClient();
  const { reloadRuntime } = useConsole();
  const [searchParams, setSearchParams] = useSearchParams();

  const urlQuery = searchParams.get("q") || "";
  const [search, setSearch] = useState(urlQuery);
  const [scopeFilter, setScopeFilter] = useState<ScopeFilter>("all");
  const [selectedIds, setSelectedIds] = useState<string[]>([]);
  const [batchConfirmOpen, setBatchConfirmOpen] = useState(false);
  const [unfreezingId, setUnfreezingId] = useState<string | null>(null);
  const [nowMs, setNowMs] = useState(() => Date.now());

  useEffect(() => {
    setSearch(urlQuery);
  }, [urlQuery]);

  function updateSearch(nextVal: string) {
    setSearch(nextVal);
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        if (nextVal.trim()) {
          next.set("q", nextVal);
        } else {
          next.delete("q");
        }
        return next;
      },
      { replace: true },
    );
  }

  const blocksQuery = useQuery({
    queryKey: queryKeys.sessionBlocks,
    queryFn: ({ signal }) => listSessionBlocks({ signal }),
  });

  const blocks = blocksQuery.data?.items ?? [];
  const totalCount = blocksQuery.data?.total ?? blocks.length;
  const fetchedAtMs = blocksQuery.dataUpdatedAt || Date.now();

  useEffect(() => {
    onTotalChange?.(totalCount);
  }, [totalCount, onTotalChange]);

  // Live 1s countdown ticker only while frozen sessions exist.
  useEffect(() => {
    if (blocks.length === 0) return;
    setNowMs(Date.now());
    const timer = window.setInterval(() => {
      setNowMs(Date.now());
    }, 1000);
    return () => window.clearInterval(timer);
  }, [blocks.length]);

  // Keep selection clean when blocks disappear.
  useEffect(() => {
    const valid = new Set(blocks.map((b) => b.id));
    setSelectedIds((prev) => {
      const next = prev.filter((id) => valid.has(id));
      return next.length === prev.length ? prev : next;
    });
  }, [blocks]);

  const counts = useMemo(() => {
    let explicit = 0;
    let history = 0;
    for (const block of blocks) {
      if (classifySessionScope(block.scope) === "explicit") explicit += 1;
      else history += 1;
    }
    return { total: totalCount, explicit, history };
  }, [blocks, totalCount]);

  const filteredBlocks = useMemo(() => {
    const q = search.trim().toLowerCase();
    return blocks.filter((b) => {
      if (scopeFilter !== "all" && classifySessionScope(b.scope) !== scopeFilter) {
        return false;
      }
      if (!q) return true;
      return (
        b.key_preview.toLowerCase().includes(q) ||
        b.id.toLowerCase().includes(q) ||
        (b.session_id || "").toLowerCase().includes(q) ||
        (b.credential_id || "").toLowerCase().includes(q) ||
        (b.scene_name || "").toLowerCase().includes(q) ||
        (b.scene_id || "").toLowerCase().includes(q) ||
        (b.reason || "").toLowerCase().includes(q) ||
        b.scope.toLowerCase().includes(q)
      );
    });
  }, [blocks, scopeFilter, search]);

  async function syncAfterUnfreeze() {
    await Promise.allSettled([
      queryClient.invalidateQueries({ queryKey: queryKeys.sessionBlocks }),
      queryClient.invalidateQueries({ queryKey: queryKeys.runtime }),
      reloadRuntime(),
    ]);
  }

  const singleUnfreezeMutation = useMutation({
    mutationFn: (id: string) => unfreezeSessionBlock(id),
    onMutate: (id) => {
      setUnfreezingId(id);
    },
    onSuccess: async (res) => {
      notifySuccess("已解冻该会话");
      setSelectedIds((prev) => prev.filter((id) => id !== res.id));
      await syncAfterUnfreeze();
    },
    onError: (err) => {
      notifyError(err);
    },
    onSettled: () => {
      setUnfreezingId(null);
    },
  });

  const batchUnfreezeMutation = useMutation({
    mutationFn: (ids: string[]) => unfreezeSessionBlocksBatch(ids),
    onSuccess: async (res) => {
      notifySuccess(`已解冻 ${formatCount(res.unfrozen)} 个会话`);
      setSelectedIds([]);
      await syncAfterUnfreeze();
    },
    onError: (err) => {
      notifyError(err);
    },
  });

  const visibleIds = filteredBlocks.map((b) => b.id);
  const allVisibleSelected =
    visibleIds.length > 0 && visibleIds.every((id) => selectedIds.includes(id));

  function toggleSelectAll(checked: boolean) {
    if (checked) {
      setSelectedIds((prev) => [...new Set([...prev, ...visibleIds])]);
    } else {
      const visibleSet = new Set(visibleIds);
      setSelectedIds((prev) => prev.filter((id) => !visibleSet.has(id)));
    }
  }

  function toggleRow(id: string, checked: boolean) {
    setSelectedIds((prev) =>
      checked ? [...new Set([...prev, id])] : prev.filter((x) => x !== id),
    );
  }

  return (
    <div className="space-y-4">
      {/* Table with Search, Scope Pills & Batch Unfreeze */}
      <DataTableShell
        isLoading={blocksQuery.isPending && !blocksQuery.data}
        isFetching={blocksQuery.isFetching}
        isEmpty={filteredBlocks.length === 0}
        error={blocksQuery.isError ? blocksQuery.error : undefined}
        onRetry={() => void blocksQuery.refetch()}
        emptyTitle={
          blocks.length === 0
            ? "当前没有被冻结的会话"
            : "没有匹配当前搜索条件的冻结会话"
        }
        emptyDescription={
          blocks.length === 0
            ? "所有客户端会话均正常通行；当场景开启会话冻结并触发拦截时，受限会话将实时显示于此。"
            : "请尝试清空关键词或切换冻结范围筛选。"
        }
        emptyAction={
          blocks.length > 0 ? (
            <Button
              type="button"
              size="sm"
              variant="outline"
              onClick={() => {
                updateSearch("");
                setScopeFilter("all");
              }}
            >
              清空筛选
            </Button>
          ) : undefined
        }
        skeletonRows={5}
        skeletonCols={6}
        toolbar={
          <>
            <div className="flex flex-wrap items-center gap-2.5">
              <div className="relative w-72">
                <Search className="pointer-events-none absolute top-1/2 left-3 size-3.5 -translate-y-1/2 text-muted-foreground" />
                <Input
                  aria-label="搜索冻结会话"
                  placeholder="搜索会话 ID、场景或原因…"
                  value={search}
                  onChange={(e) => updateSearch(e.target.value)}
                  className="h-8.5 rounded-xl pr-7 pl-8.5 text-xs"
                />
                {search && (
                  <button
                    type="button"
                    aria-label="清空冻结会话搜索"
                    onClick={() => updateSearch("")}
                    className="absolute top-1/2 right-2 -translate-y-1/2 cursor-pointer rounded-md p-0.5 text-muted-foreground transition-colors hover:bg-accent hover:text-foreground"
                  >
                    <X className="size-3.5" />
                  </button>
                )}
              </div>

              <div className="inline-flex items-center gap-1.5">
                <div
                  role="group"
                  aria-label="冻结范围筛选"
                  className="inline-flex rounded-xl border border-border bg-well p-0.5"
                >
                  {(
                    [
                      { value: "all", label: "全部", count: counts.total },
                      {
                        value: "explicit",
                        label: "显式会话",
                        count: counts.explicit,
                      },
                      {
                        value: "history",
                        label: "历史指纹",
                        count: counts.history,
                      },
                    ] as const
                  ).map((opt) => (
                    <button
                      key={opt.value}
                      type="button"
                      aria-pressed={scopeFilter === opt.value}
                      onClick={() => setScopeFilter(opt.value)}
                      className={cn(
                        "inline-flex cursor-pointer items-center gap-1 rounded-lg px-2.5 py-1 text-xs font-medium transition-colors",
                        scopeFilter === opt.value
                          ? "bg-card text-foreground shadow-xs"
                          : "text-muted-foreground hover:text-foreground",
                      )}
                    >
                      <span>{opt.label}</span>
                      <span className="tabular-nums opacity-75">
                        {formatCount(opt.count)}
                      </span>
                    </button>
                  ))}
                </div>
                <HelpTip label="冻结范围说明" side="top">
                  显式会话：按客户端会话标识精准追踪；历史指纹：按上下文消息前缀指纹追踪。
                </HelpTip>
              </div>
            </div>

            {selectedIds.length > 0 && (
              <div className="flex items-center gap-2">
                <span className="text-xs font-medium tabular-nums text-muted-foreground">
                  已选 {selectedIds.length} 项
                </span>
                <Button
                  type="button"
                  size="sm"
                  variant="destructive"
                  disabled={batchUnfreezeMutation.isPending}
                  onClick={() => setBatchConfirmOpen(true)}
                >
                  <Flame className="size-3.5" />
                  批量解冻 ({selectedIds.length})
                </Button>
              </div>
            )}
          </>
        }
        footer={
          <span>
            共 {formatCount(filteredBlocks.length)} 条冻结记录
            {blocks.length !== filteredBlocks.length
              ? `（总计 ${formatCount(blocks.length)} 条）`
              : ""}
          </span>
        }
      >
        <Table>
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead className="w-10 pl-4">
                <Checkbox
                  aria-label="全选当前冻结会话"
                  checked={allVisibleSelected}
                  onCheckedChange={(checked) =>
                    toggleSelectAll(Boolean(checked))
                  }
                />
              </TableHead>
              <TableHead className="w-[110px]">范围</TableHead>
              <TableHead className="w-[220px]">会话 / 凭证标识</TableHead>
              <TableHead>触发场景与原因</TableHead>
              <TableHead className="w-[150px]">冻结时间</TableHead>
              <TableHead className="w-[120px]">剩余时长</TableHead>
              <TableHead className="w-[195px] pr-4 text-right">操作</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {filteredBlocks.map((block: SessionBlock) => {
              const scopeKind = classifySessionScope(block.scope);
              const remaining = computeRemainingTTL(block, fetchedAtMs, nowMs);
              const isSelected = selectedIds.includes(block.id);
              const isRowBusy = unfreezingId === block.id;
              const displayIdentifier =
                block.session_id || block.key_preview || block.id;
              const copyIdentifier =
                block.session_id || block.credential_id || block.id;

              return (
                <TableRow
                  key={block.id}
                  data-state={isSelected ? "selected" : undefined}
                >
                  <TableCell className="pl-4">
                    <Checkbox
                      aria-label={`选择冻结会话 ${displayIdentifier}`}
                      checked={isSelected}
                      onCheckedChange={(checked) =>
                        toggleRow(block.id, Boolean(checked))
                      }
                    />
                  </TableCell>
                  <TableCell>
                    <StatusBadge
                      tone={scopeKind === "explicit" ? "blue" : "warn"}
                      size="xs"
                      dot={false}
                    >
                      {sessionScopeLabel(block.scope)}
                    </StatusBadge>
                  </TableCell>
                  <TableCell>
                    <div className="space-y-0.5">
                      <div className="flex items-center gap-1.5">
                        <code
                          title={displayIdentifier}
                          className="max-w-[185px] truncate font-mono text-xs font-medium text-foreground"
                        >
                          {displayIdentifier}
                        </code>
                        <CopyButton
                          value={copyIdentifier}
                          label="复制会话标识"
                          size="icon-xs"
                        />
                      </div>
                      {!block.session_id && block.credential_id && (
                        <code
                          title={`凭证 ID: ${block.credential_id}`}
                          className="block max-w-[205px] truncate font-mono text-[11px] text-muted-foreground"
                        >
                          {block.credential_id}
                        </code>
                      )}
                    </div>
                  </TableCell>
                  <TableCell className="max-w-[260px] whitespace-normal">
                    <div className="space-y-0.5 text-xs">
                      <div className="font-medium text-foreground">
                        {block.scene_name || block.scene_id || "安全风控冻结"}
                      </div>
                      {block.reason &&
                        !/^(reject|block)$/i.test(block.reason.trim()) && (
                          <div className="line-clamp-1 text-muted-foreground">
                            {block.reason}
                          </div>
                        )}
                    </div>
                  </TableCell>
                  <TableCell className="font-mono text-xs tabular-nums text-muted-foreground">
                    {formatTime(block.blocked_at, { seconds: true })}
                  </TableCell>
                  <TableCell>
                    <StatusBadge
                      tone={
                        remaining <= 0
                          ? "muted"
                          : remaining <= 60
                            ? "warn"
                            : "danger"
                      }
                      size="xs"
                      dot={false}
                      className="tabular-nums"
                    >
                      <Clock className="size-3" />
                      {formatTTL(remaining)}
                    </StatusBadge>
                  </TableCell>
                  <TableCell className="pr-4 text-right">
                    <div className="inline-flex items-center justify-end gap-1.5">
                      <Button
                        size="xs"
                        variant="ghost"
                        asChild
                        className="text-primary hover:bg-primary/10"
                      >
                        <Link to={buildSessionBlockEventsLink(block)}>
                          查看记录
                          <ArrowUpRight className="size-3" />
                        </Link>
                      </Button>
                      <Button
                        type="button"
                        size="xs"
                        variant="outline"
                        disabled={isRowBusy}
                        onClick={() => singleUnfreezeMutation.mutate(block.id)}
                        className="border-emerald-500/35 text-emerald-700 hover:bg-emerald-500/10 dark:text-emerald-300"
                      >
                        {isRowBusy ? (
                          <Loader2 className="size-3 animate-spin" />
                        ) : (
                          <ShieldCheck className="size-3" />
                        )}
                        一键解冻
                      </Button>
                    </div>
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      </DataTableShell>

      <ConfirmDialog
        open={batchConfirmOpen}
        onOpenChange={setBatchConfirmOpen}
        tone="warn"
        title={`确认批量解冻 ${selectedIds.length} 个会话？`}
        description={
          selectedIds.length > 1
            ? "解冻后这些会话将立即恢复通行，后续请求重新按策略评估。"
            : "解冻后该会话将立即恢复通行，后续请求重新按策略评估。"
        }
        confirmLabel="确认批量解冻"
        loading={batchUnfreezeMutation.isPending}
        onConfirm={async () => {
          await batchUnfreezeMutation.mutateAsync(selectedIds);
        }}
      />
    </div>
  );
}
