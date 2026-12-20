import { useMemo, useState } from "react";
import { Link } from "react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ArrowUpRight,
  KeyRound,
  Loader2,
  Pencil,
  Plus,
  Search,
  Trash2,
  X,
} from "lucide-react";
import {
  createReviewAPIKey,
  listReviewAPIKeys,
  queryKeys,
  revokeReviewAPIKey,
  updateReviewAPIKey,
} from "@/api/endpoints";
import type { ReviewAPIKey } from "@/api/types";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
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
import { Textarea } from "@/components/ui/textarea";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { CopyButton } from "@/components/shared/CopyButton";
import { DataTableShell } from "@/components/shared/DataTableShell";
import { StatusBadge } from "@/components/shared/StatusBadge";
import {
  formatCount,
  formatRelative,
  formatTime,
  runeCount,
} from "@/lib/format";
import { notifyError, notifySuccess } from "@/lib/notifications";
import { cn } from "@/lib/utils";

export type ReviewAPIKeysTabProps = {
  onKeyCreated: (key: ReviewAPIKey) => void;
};

type KeyStatusFilter = "all" | "active" | "disabled" | "revoked";

function resolveKeyStatus(key: ReviewAPIKey): Exclude<KeyStatusFilter, "all"> {
  if (key.revoked_at) return "revoked";
  if (key.disabled) return "disabled";
  return "active";
}

function validateKeyFields(name: string, note: string): {
  nameError: string;
  noteError: string;
} {
  const trimmedName = name.trim();
  const trimmedNote = note.trim();
  let nameError = "";
  let noteError = "";
  if (!trimmedName) {
    nameError = "请输入密钥名称";
  } else if (runeCount(trimmedName) > 80) {
    nameError = "名称最多 80 字";
  }
  if (runeCount(trimmedNote) > 240) {
    noteError = "备注最多 240 字";
  }
  return { nameError, noteError };
}

const STATUS_FILTER_OPTIONS: { value: KeyStatusFilter; label: string }[] = [
  { value: "all", label: "全部" },
  { value: "active", label: "启用" },
  { value: "disabled", label: "已停用" },
  { value: "revoked", label: "已撤销" },
];

export function ReviewAPIKeysTab({ onKeyCreated }: ReviewAPIKeysTabProps) {
  const queryClient = useQueryClient();

  const [search, setSearch] = useState("");
  const [statusFilter, setStatusFilter] = useState<KeyStatusFilter>("all");

  // Create modal state
  const [createOpen, setCreateOpen] = useState(false);
  const [createName, setCreateName] = useState("");
  const [createNote, setCreateNote] = useState("");
  const [createSubmitted, setCreateSubmitted] = useState(false);

  // Edit modal state
  const [editingKey, setEditingKey] = useState<ReviewAPIKey | null>(null);
  const [editName, setEditName] = useState("");
  const [editNote, setEditNote] = useState("");
  const [editSubmitted, setEditSubmitted] = useState(false);

  // Per-row toggle loading state
  const [togglingId, setTogglingId] = useState<string | null>(null);

  // Revoke confirmation target
  const [revokeTarget, setRevokeTarget] = useState<ReviewAPIKey | null>(null);

  const keysQuery = useQuery({
    queryKey: queryKeys.reviewAPIKeys,
    queryFn: ({ signal }) => listReviewAPIKeys({ signal }),
  });

  const keys = keysQuery.data ?? [];

  const counts = useMemo(() => {
    const summary = { all: keys.length, active: 0, disabled: 0, revoked: 0 };
    for (const key of keys) {
      summary[resolveKeyStatus(key)] += 1;
    }
    return summary;
  }, [keys]);

  const filteredKeys = useMemo(() => {
    const keyword = search.trim().toLowerCase();
    return keys.filter((key) => {
      const status = resolveKeyStatus(key);
      if (statusFilter !== "all" && status !== statusFilter) return false;
      if (!keyword) return true;
      return (
        key.name.toLowerCase().includes(keyword) ||
        (key.note || "").toLowerCase().includes(keyword) ||
        key.masked.toLowerCase().includes(keyword)
      );
    });
  }, [keys, search, statusFilter]);

  const createMutation = useMutation({
    mutationFn: (payload: { name: string; note?: string }) =>
      createReviewAPIKey(payload),
    onSuccess: async (created) => {
      await queryClient.invalidateQueries({ queryKey: queryKeys.reviewAPIKeys });
      setCreateOpen(false);
      setCreateName("");
      setCreateNote("");
      setCreateSubmitted(false);
      onKeyCreated(created);
      notifySuccess(`已创建密钥「${created.name}」，请及时复制保存明文`);
    },
    onError: (error) => {
      notifyError(error);
    },
  });

  const editMutation = useMutation({
    mutationFn: ({
      id,
      name,
      note,
    }: {
      id: string;
      name: string;
      note: string;
    }) => updateReviewAPIKey(id, { name, note }),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: queryKeys.reviewAPIKeys });
      setEditingKey(null);
      setEditSubmitted(false);
      notifySuccess("密钥信息已更新");
    },
    onError: (error) => {
      notifyError(error);
    },
  });

  const toggleMutation = useMutation({
    mutationFn: ({ id, disabled }: { id: string; disabled: boolean }) =>
      updateReviewAPIKey(id, { disabled }),
    onMutate: ({ id }) => {
      setTogglingId(id);
    },
    onSuccess: async (_updated, variables) => {
      await queryClient.invalidateQueries({ queryKey: queryKeys.reviewAPIKeys });
      notifySuccess(variables.disabled ? "密钥已停用" : "密钥已启用");
    },
    onError: (error) => {
      notifyError(error);
    },
    onSettled: () => {
      setTogglingId(null);
    },
  });

  const revokeMutation = useMutation({
    mutationFn: (id: string) => revokeReviewAPIKey(id),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: queryKeys.reviewAPIKeys });
      notifySuccess("密钥已永久撤销");
    },
    onError: (error) => {
      notifyError(error);
    },
  });

  function openCreateDialog() {
    setCreateName("");
    setCreateNote("");
    setCreateSubmitted(false);
    setCreateOpen(true);
  }

  function handleCreateSubmit(event: React.FormEvent) {
    event.preventDefault();
    setCreateSubmitted(true);
    const { nameError, noteError } = validateKeyFields(createName, createNote);
    if (nameError || noteError) return;
    createMutation.mutate({
      name: createName.trim(),
      note: createNote.trim() || undefined,
    });
  }

  function openEditDialog(key: ReviewAPIKey) {
    setEditingKey(key);
    setEditName(key.name);
    setEditNote(key.note || "");
    setEditSubmitted(false);
  }

  function handleEditSubmit(event: React.FormEvent) {
    event.preventDefault();
    if (!editingKey) return;
    setEditSubmitted(true);
    const { nameError, noteError } = validateKeyFields(editName, editNote);
    if (nameError || noteError) return;
    editMutation.mutate({
      id: editingKey.id,
      name: editName.trim(),
      note: editNote.trim(),
    });
  }

  const createValidation = validateKeyFields(createName, createNote);
  const editValidation = validateKeyFields(editName, editNote);
  const hasFilters = Boolean(search.trim()) || statusFilter !== "all";

  return (
    <div className="space-y-4">
      <DataTableShell
        isLoading={keysQuery.isPending}
        isFetching={keysQuery.isFetching && !keysQuery.isPending}
        isEmpty={filteredKeys.length === 0}
        error={keysQuery.error}
        onRetry={() => void keysQuery.refetch()}
        skeletonRows={5}
        skeletonCols={7}
        emptyTitle={
          hasFilters ? "没有匹配的审核 API 密钥" : "尚未创建审核 API 密钥"
        }
        emptyDescription={
          hasFilters
            ? "尝试更换搜索关键词或重置状态筛选条件。"
            : "创建专用密钥后，外部业务即可携带 Bearer Token 调用 POST /v1/moderations。"
        }
        emptyAction={
          hasFilters ? (
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => {
                setSearch("");
                setStatusFilter("all");
              }}
            >
              清空筛选
            </Button>
          ) : (
            <Button type="button" size="sm" onClick={openCreateDialog}>
              <Plus className="size-4" />
              创建密钥
            </Button>
          )
        }
        toolbar={
          <>
            <div className="flex flex-1 flex-wrap items-center gap-2.5">
              <div className="relative min-w-[220px] flex-1 sm:max-w-xs">
                <Search className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted-foreground" />
                <Input
                  aria-label="搜索审核 API 密钥"
                  placeholder="搜索名称、备注或密钥前缀…"
                  value={search}
                  onChange={(e) => setSearch(e.target.value)}
                  className="pr-8 pl-9"
                />
                {search && (
                  <button
                    type="button"
                    aria-label="清空搜索"
                    onClick={() => setSearch("")}
                    className="absolute top-1/2 right-2.5 -translate-y-1/2 rounded-md p-0.5 text-muted-foreground hover:text-foreground"
                  >
                    <X className="size-3.5" />
                  </button>
                )}
              </div>

              <div
                role="group"
                aria-label="按状态筛选密钥"
                className="inline-flex flex-wrap items-center gap-1 rounded-xl border border-border bg-well p-1"
              >
                {STATUS_FILTER_OPTIONS.map((opt) => {
                  const active = statusFilter === opt.value;
                  return (
                    <button
                      key={opt.value}
                      type="button"
                      aria-pressed={active}
                      onClick={() => setStatusFilter(opt.value)}
                      className={cn(
                        "inline-flex cursor-pointer items-center gap-1.5 rounded-lg px-2.5 py-1 text-xs font-medium transition-colors",
                        active
                          ? "bg-card text-foreground shadow-xs ring-1 ring-border"
                          : "text-muted-foreground hover:text-foreground",
                      )}
                    >
                      <span>{opt.label}</span>
                      <span className="tabular-nums opacity-75">
                        {counts[opt.value]}
                      </span>
                    </button>
                  );
                })}
              </div>
            </div>

            <Button type="button" size="sm" onClick={openCreateDialog}>
              <Plus className="size-4" />
              创建密钥
            </Button>
          </>
        }
      >
        <Table>
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead className="pl-5">名称与备注</TableHead>
              <TableHead>密钥</TableHead>
              <TableHead>状态</TableHead>
              <TableHead className="text-right">调用次数</TableHead>
              <TableHead>最近使用</TableHead>
              <TableHead>创建时间</TableHead>
              <TableHead className="pr-5 text-right">操作</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {filteredKeys.map((key) => {
              const status = resolveKeyStatus(key);
              const isRevoked = status === "revoked";
              const isDisabled = status === "disabled";
              const rowBusy = togglingId === key.id;

              return (
                <TableRow key={key.id}>
                  <TableCell className="max-w-[260px] py-3.5 pl-5 whitespace-normal">
                    <div className="flex items-start gap-2.5">
                      <span
                        className={cn(
                          "mt-0.5 inline-flex size-7 shrink-0 items-center justify-center rounded-lg border border-border bg-well",
                          isRevoked
                            ? "text-muted-foreground/60"
                            : "text-primary",
                        )}
                      >
                        <KeyRound className="size-3.5" />
                      </span>
                      <div className="min-w-0">
                        <div
                          className={cn(
                            "truncate text-sm font-medium",
                            isRevoked
                              ? "text-muted-foreground line-through"
                              : "text-foreground",
                          )}
                          title={key.name}
                        >
                          {key.name}
                        </div>
                        <p
                          className="mt-0.5 truncate text-xs text-muted-foreground"
                          title={key.note || "无备注"}
                        >
                          {key.note || "无备注"}
                        </p>
                      </div>
                    </div>
                  </TableCell>

                  <TableCell className="py-3.5">
                    <div className="inline-flex items-center gap-1 rounded-lg border border-border bg-well/80 px-2 py-1">
                      <code className="font-mono text-xs text-foreground">
                        {key.masked}
                      </code>
                      <CopyButton
                        value={key.masked}
                        label={`复制脱敏密钥 ${key.name}`}
                        size="icon-xs"
                      />
                    </div>
                  </TableCell>

                  <TableCell className="py-3.5">
                    {status === "active" ? (
                      <StatusBadge tone="ok" size="xs">
                        启用
                      </StatusBadge>
                    ) : status === "disabled" ? (
                      <StatusBadge tone="warn" size="xs">
                        已停用
                      </StatusBadge>
                    ) : (
                      <StatusBadge
                        tone="muted"
                        size="xs"
                        className="opacity-85"
                      >
                        已撤销
                      </StatusBadge>
                    )}
                  </TableCell>

                  <TableCell className="py-3.5 text-right font-medium tabular-nums text-foreground">
                    {formatCount(key.request_count ?? 0)}
                  </TableCell>

                  <TableCell className="py-3.5">
                    {key.last_used_at ? (
                      <div className="space-y-0.5 tabular-nums">
                        <div className="text-xs font-medium text-foreground">
                          {formatRelative(key.last_used_at)}
                        </div>
                        <div className="text-[11px] text-muted-foreground">
                          {formatTime(key.last_used_at)}
                        </div>
                      </div>
                    ) : (key.request_count ?? 0) > 0 ? (
                      <span className="text-xs text-muted-foreground">—</span>
                    ) : (
                      <span className="text-xs text-muted-foreground">
                        尚未使用
                      </span>
                    )}
                  </TableCell>

                  <TableCell className="py-3.5 text-xs tabular-nums text-muted-foreground">
                    <div>{formatTime(key.created_at)}</div>
                    {key.revoked_at && (
                      <div className="mt-0.5 text-[11px] text-rose-600 dark:text-rose-400">
                        撤销于 {formatTime(key.revoked_at)}
                      </div>
                    )}
                  </TableCell>

                  <TableCell className="py-3.5 pr-5 text-right">
                    <div className="inline-flex items-center justify-end gap-1.5">
                      <Button
                        size="xs"
                        variant="ghost"
                        asChild
                        className="text-primary hover:bg-primary/10"
                      >
                        <Link
                          to={`/events?request_source=review_api&review_api_key_id=${encodeURIComponent(key.id)}`}
                          title={`查看密钥「${key.name}」的审核记录`}
                        >
                          查看记录
                          <ArrowUpRight className="size-3" />
                        </Link>
                      </Button>

                      <div className="inline-flex items-center gap-1.5">
                        <Switch
                          size="sm"
                          checked={!isDisabled && !isRevoked}
                          disabled={isRevoked || rowBusy}
                          aria-label={
                            isDisabled
                              ? `启用密钥 ${key.name}`
                              : `停用密钥 ${key.name}`
                          }
                          title={
                            isRevoked
                              ? "已撤销密钥不可启停"
                              : isDisabled
                                ? "启用该密钥"
                                : "临时停用该密钥"
                          }
                          onCheckedChange={(checked) =>
                            toggleMutation.mutate({
                              id: key.id,
                              disabled: !checked,
                            })
                          }
                        />
                      </div>

                      <Button
                        type="button"
                        variant="ghost"
                        size="icon-sm"
                        disabled={isRevoked}
                        aria-label={`编辑密钥 ${key.name}`}
                        title={isRevoked ? "已撤销密钥不可编辑" : "编辑名称与备注"}
                        onClick={() => openEditDialog(key)}
                        className="text-muted-foreground hover:text-foreground"
                      >
                        <Pencil className="size-3.5" />
                      </Button>

                      <Button
                        type="button"
                        variant="ghost"
                        size="icon-sm"
                        disabled={isRevoked}
                        aria-label={`撤销密钥 ${key.name}`}
                        title={isRevoked ? "密钥已撤销" : "永久撤销密钥"}
                        onClick={() => setRevokeTarget(key)}
                        className="text-muted-foreground hover:text-rose-600 dark:hover:text-rose-400"
                      >
                        <Trash2 className="size-3.5" />
                      </Button>
                    </div>
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      </DataTableShell>

      {/* Create Key Modal */}
      <Dialog
        open={createOpen}
        onOpenChange={(next) => {
          if (!createMutation.isPending) setCreateOpen(next);
        }}
      >
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>创建审核 API 密钥</DialogTitle>
            <DialogDescription>
              密钥仅用于调用{" "}
              <code className="rounded bg-well px-1 py-0.5 font-mono text-xs text-foreground">
                POST /v1/moderations
              </code>
              。创建成功后明文密钥仅展示一次，请妥善保存。
            </DialogDescription>
          </DialogHeader>

          <form onSubmit={handleCreateSubmit} className="space-y-4">
            <div className="space-y-1.5">
              <div className="flex items-center justify-between text-xs">
                <label
                  htmlFor="create-review-key-name"
                  className="font-medium text-foreground"
                >
                  密钥名称 <span className="text-rose-500">*</span>
                </label>
                <span className="tabular-nums text-muted-foreground">
                  {runeCount(createName.trim())}/80
                </span>
              </div>
              <Input
                id="create-review-key-name"
                autoFocus
                placeholder="例如：客服机器人生产环境"
                value={createName}
                disabled={createMutation.isPending}
                aria-invalid={Boolean(
                  createSubmitted && createValidation.nameError,
                )}
                onChange={(e) => setCreateName(e.target.value)}
              />
              {createSubmitted && createValidation.nameError && (
                <p className="text-xs text-rose-600 dark:text-rose-400">
                  {createValidation.nameError}
                </p>
              )}
            </div>

            <div className="space-y-1.5">
              <div className="flex items-center justify-between text-xs">
                <label
                  htmlFor="create-review-key-note"
                  className="font-medium text-foreground"
                >
                  备注（可选）
                </label>
                <span className="tabular-nums text-muted-foreground">
                  {runeCount(createNote.trim())}/240
                </span>
              </div>
              <Textarea
                id="create-review-key-note"
                rows={3}
                placeholder="说明使用方、责任人或业务场景，便于后续审计追踪"
                value={createNote}
                disabled={createMutation.isPending}
                aria-invalid={Boolean(
                  createSubmitted && createValidation.noteError,
                )}
                onChange={(e) => setCreateNote(e.target.value)}
              />
              {createSubmitted && createValidation.noteError && (
                <p className="text-xs text-rose-600 dark:text-rose-400">
                  {createValidation.noteError}
                </p>
              )}
            </div>

            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={createMutation.isPending}
                onClick={() => setCreateOpen(false)}
              >
                取消
              </Button>
              <Button type="submit" disabled={createMutation.isPending}>
                {createMutation.isPending && (
                  <Loader2 className="size-4 animate-spin" />
                )}
                确认创建
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>

      {/* Edit Key Modal */}
      <Dialog
        open={Boolean(editingKey)}
        onOpenChange={(next) => {
          if (!next && !editMutation.isPending) {
            setEditingKey(null);
            setEditSubmitted(false);
          }
        }}
      >
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>编辑密钥信息</DialogTitle>
            <DialogDescription>
              修改密钥名称或备注不会影响现有密钥凭证本身。
            </DialogDescription>
          </DialogHeader>

          <form onSubmit={handleEditSubmit} className="space-y-4">
            <div className="space-y-1.5">
              <div className="flex items-center justify-between text-xs">
                <label
                  htmlFor="edit-review-key-name"
                  className="font-medium text-foreground"
                >
                  密钥名称 <span className="text-rose-500">*</span>
                </label>
                <span className="tabular-nums text-muted-foreground">
                  {runeCount(editName.trim())}/80
                </span>
              </div>
              <Input
                id="edit-review-key-name"
                autoFocus
                value={editName}
                disabled={editMutation.isPending}
                aria-invalid={Boolean(
                  editSubmitted && editValidation.nameError,
                )}
                onChange={(e) => setEditName(e.target.value)}
              />
              {editSubmitted && editValidation.nameError && (
                <p className="text-xs text-rose-600 dark:text-rose-400">
                  {editValidation.nameError}
                </p>
              )}
            </div>

            <div className="space-y-1.5">
              <div className="flex items-center justify-between text-xs">
                <label
                  htmlFor="edit-review-key-note"
                  className="font-medium text-foreground"
                >
                  备注（可选）
                </label>
                <span className="tabular-nums text-muted-foreground">
                  {runeCount(editNote.trim())}/240
                </span>
              </div>
              <Textarea
                id="edit-review-key-note"
                rows={3}
                value={editNote}
                disabled={editMutation.isPending}
                aria-invalid={Boolean(
                  editSubmitted && editValidation.noteError,
                )}
                onChange={(e) => setEditNote(e.target.value)}
              />
              {editSubmitted && editValidation.noteError && (
                <p className="text-xs text-rose-600 dark:text-rose-400">
                  {editValidation.noteError}
                </p>
              )}
            </div>

            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={editMutation.isPending}
                onClick={() => setEditingKey(null)}
              >
                取消
              </Button>
              <Button type="submit" disabled={editMutation.isPending}>
                {editMutation.isPending && (
                  <Loader2 className="size-4 animate-spin" />
                )}
                保存修改
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>

      {/* Revoke Key Guarded ConfirmDialog */}
      <ConfirmDialog
        open={Boolean(revokeTarget)}
        onOpenChange={(next) => {
          if (!next) setRevokeTarget(null);
        }}
        tone="danger"
        title="永久撤销该审核 API 密钥？"
        description={
          revokeTarget ? (
            <div className="space-y-2">
              <p>
                即将永久撤销密钥{" "}
                <strong className="font-semibold text-foreground">
                  {revokeTarget.name}
                </strong>
                （
                <code className="rounded bg-well px-1.5 py-0.5 font-mono text-xs text-foreground">
                  {revokeTarget.masked}
                </code>
                ）。
              </p>
              <p>
                撤销后操作<strong>不可恢复</strong>
                ，所有使用该密钥的客户端请求将立即返回 401。如仅需临时中止调用，建议改用行内启停开关。
              </p>
            </div>
          ) : (
            ""
          )
        }
        confirmLabel="确认永久撤销"
        loading={revokeMutation.isPending}
        onConfirm={async () => {
          if (!revokeTarget) return;
          try {
            await revokeMutation.mutateAsync(revokeTarget.id);
          } catch {
            // Error toast already shown in mutation onError.
          }
        }}
      />
    </div>
  );
}
