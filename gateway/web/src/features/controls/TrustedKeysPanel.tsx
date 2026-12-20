import { useEffect, useMemo, useState } from "react";
import { Link, useSearchParams } from "react-router";
import {
  keepPreviousData,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  ArrowUpRight,
  Check,
  ChevronDown,
  Loader2,
  Pencil,
  RotateCcw,
  Search,
  SlidersHorizontal,
  X,
} from "lucide-react";
import {
  deleteTrustedKey,
  listTrustedKeys,
  queryKeys,
  updateKeySampleRate,
  updateTrustedKeyNote,
  updateTrustedKeysSamplingBatch,
} from "@/api/endpoints";
import type { TrustedKey, TrustedKeysQuery } from "@/api/types";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@/components/ui/popover";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Slider } from "@/components/ui/slider";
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
  StatusBadge,
} from "@/components/shared";
import { useConsole } from "@/layout/ConsoleContext";
import { formatCount, formatRelative, runeCount } from "@/lib/format";
import { notifyError, notifySuccess } from "@/lib/notifications";
import { cn } from "@/lib/utils";
import { computeTrustedKeyExpiryEta, sampleRateMeta } from "./controlsUtils";

const PAGE_SIZE = 50;
const RATE_PRESETS = [0, 10, 25, 50, 100] as const;

const RATE_PILL_STYLES: Record<string, string> = {
  danger:
    "border-rose-500/30 bg-rose-500/12 text-rose-700 hover:bg-rose-500/18 dark:text-rose-300",
  blue: "border-blue-500/30 bg-blue-500/12 text-blue-700 hover:bg-blue-500/18 dark:text-blue-300",
  ok: "border-emerald-500/30 bg-emerald-500/12 text-emerald-700 hover:bg-emerald-500/18 dark:text-emerald-300",
  muted:
    "border-border bg-well text-muted-foreground hover:bg-accent hover:text-foreground",
};

type SampleFilter = NonNullable<TrustedKeysQuery["sample_filter"]>;
type SortMode = NonNullable<TrustedKeysQuery["sort"]>;

type PendingExemptConfirm =
  | { kind: "single"; key: TrustedKey }
  | { kind: "batch"; ids: string[] };

function InlineNoteCell({
  item,
  onSave,
}: {
  item: TrustedKey;
  onSave: (id: string, note: string) => Promise<void>;
}) {
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState(item.note || "");
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    if (!editing) setDraft(item.note || "");
  }, [item.note, editing]);

  async function commit() {
    const cleaned = draft.replace(/[\r\n]+/g, " ").trim();
    if (runeCount(cleaned) > 240) {
      notifyError(new Error("备注须为最多 240 字的单行文本"));
      return;
    }
    if (cleaned === (item.note || "")) {
      setEditing(false);
      return;
    }
    setSaving(true);
    try {
      await onSave(item.id, cleaned);
      setEditing(false);
    } finally {
      setSaving(false);
    }
  }

  if (editing) {
    return (
      <div className="flex items-center gap-1">
        <Input
          autoFocus
          aria-label={`编辑凭证 ${item.masked_key} 备注`}
          value={draft}
          disabled={saving}
          maxLength={240}
          placeholder="输入备注（最多 240 字）"
          onChange={(e) => setDraft(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter") {
              e.preventDefault();
              void commit();
            } else if (e.key === "Escape") {
              setDraft(item.note || "");
              setEditing(false);
            }
          }}
          className="h-7 w-44 rounded-lg text-xs"
        />
        <Button
          type="button"
          size="icon-xs"
          variant="default"
          aria-label="保存备注"
          disabled={saving}
          onClick={() => void commit()}
        >
          {saving ? (
            <Loader2 className="size-3 animate-spin" />
          ) : (
            <Check className="size-3" />
          )}
        </Button>
        <Button
          type="button"
          size="icon-xs"
          variant="ghost"
          aria-label="取消编辑备注"
          disabled={saving}
          onClick={() => {
            setDraft(item.note || "");
            setEditing(false);
          }}
        >
          <X className="size-3" />
        </Button>
      </div>
    );
  }

  return (
    <button
      type="button"
      onClick={() => setEditing(true)}
      className="group inline-flex max-w-[210px] cursor-pointer items-center gap-1.5 rounded-lg px-1.5 py-1 text-left text-xs transition-colors hover:bg-accent"
      title="点击编辑备注"
    >
      <span
        className={cn(
          "truncate",
          item.note ? "text-foreground" : "text-muted-foreground italic",
        )}
      >
        {item.note || "添加备注…"}
      </span>
      <Pencil className="size-3 shrink-0 text-muted-foreground opacity-60 transition-opacity group-hover:opacity-100" />
    </button>
  );
}

function SampleRateCell({
  item,
  busy,
  onRequestRate,
}: {
  item: TrustedKey;
  busy: boolean;
  onRequestRate: (key: TrustedKey, rate: number) => void;
}) {
  const [open, setOpen] = useState(false);
  const [sliderVal, setSliderVal] = useState(item.sample_rate);
  useEffect(() => {
    setSliderVal(item.sample_rate);
  }, [item.sample_rate]);

  const badge = sampleRateMeta(sliderVal);

  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (!next) setSliderVal(item.sample_rate);
      }}
    >
      <PopoverTrigger asChild>
        <button
          type="button"
          disabled={busy}
          aria-label={`调整凭证 ${item.masked_key} 抽样率`}
          className={cn(
            "inline-flex cursor-pointer items-center gap-1 rounded-full border px-2.5 py-0.5 text-[11px] font-medium whitespace-nowrap tabular-nums transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-60",
            RATE_PILL_STYLES[badge.tone] ?? RATE_PILL_STYLES.muted,
          )}
        >
          <span>{badge.label}</span>
          <ChevronDown className="size-3 opacity-70" />
        </button>
      </PopoverTrigger>
      <PopoverContent align="start" className="w-64 space-y-3 p-3.5">
        <div className="flex items-center justify-between gap-2 text-xs">
          <span className="font-semibold text-foreground">抽样率</span>
          <span className="font-mono font-semibold tabular-nums text-primary">
            {sliderVal}%
          </span>
        </div>

        <div className="flex items-center justify-between gap-1">
          {RATE_PRESETS.map((preset) => (
            <button
              key={preset}
              type="button"
              disabled={busy || item.sample_rate === preset}
              onClick={() => {
                if (preset === 0) {
                  setOpen(false);
                  onRequestRate(item, 0);
                } else {
                  setSliderVal(preset);
                  onRequestRate(item, preset);
                  setOpen(false);
                }
              }}
              className={cn(
                "flex-1 cursor-pointer rounded-md border px-1.5 py-1 text-[11px] font-semibold tabular-nums transition-colors disabled:cursor-default",
                item.sample_rate === preset
                  ? "border-primary/40 bg-primary/15 text-primary"
                  : "border-border bg-well text-muted-foreground hover:bg-accent hover:text-foreground",
              )}
            >
              {preset}%
            </button>
          ))}
        </div>

        <Slider
          min={0}
          max={100}
          step={5}
          disabled={busy}
          value={[sliderVal]}
          thumbLabel={`调整凭证 ${item.masked_key} 抽样率`}
          onValueChange={(vals) => {
            if (vals[0] !== undefined) setSliderVal(vals[0]);
          }}
          onValueCommit={(vals) => {
            const next = vals[0];
            if (next === undefined || next === item.sample_rate) return;
            if (next === 0) {
              // Revert preview until high-risk confirmation succeeds.
              setSliderVal(item.sample_rate);
              setOpen(false);
            }
            onRequestRate(item, next);
          }}
        />
      </PopoverContent>
    </Popover>
  );
}

type TrustedKeysPanelProps = {
  onTotalChange?: (total: number) => void;
};

export function TrustedKeysPanel({ onTotalChange }: TrustedKeysPanelProps) {
  const queryClient = useQueryClient();
  const { policy } = useConsole();
  const [searchParams, setSearchParams] = useSearchParams();

  const urlCredentialId = (searchParams.get("credential_id") || "").trim();
  const urlKeyPrefix = searchParams.get("key_prefix") || "";
  const urlNote = searchParams.get("note") || "";

  const [sampleFilter, setSampleFilter] = useState<SampleFilter>("all");
  const [sort, setSort] = useState<SortMode>("last_seen");
  const [prefixDraft, setPrefixDraft] = useState(urlKeyPrefix);
  const [noteDraft, setNoteDraft] = useState(urlNote);
  const [keyPrefix, setKeyPrefix] = useState(urlKeyPrefix.trim());
  const [noteFilter, setNoteFilter] = useState(urlNote.trim());
  const [offset, setOffset] = useState(0);

  const [selectedIds, setSelectedIds] = useState<string[]>([]);
  const [batchRate, setBatchRate] = useState<number>(50);
  const [pendingExempt, setPendingExempt] =
    useState<PendingExemptConfirm | null>(null);
  const [pendingRevoke, setPendingRevoke] = useState<TrustedKey | null>(null);
  const [busyKeyId, setBusyKeyId] = useState<string | null>(null);

  useEffect(() => {
    setPrefixDraft(urlKeyPrefix);
    setKeyPrefix(urlKeyPrefix.trim());
  }, [urlKeyPrefix]);

  useEffect(() => {
    setNoteDraft(urlNote);
    setNoteFilter(urlNote.trim());
  }, [urlNote]);

  useEffect(() => {
    setOffset(0);
  }, [urlCredentialId]);

  useEffect(() => {
    const trimmedPrefix = prefixDraft.trim();
    const trimmedNote = noteDraft.trim();
    if (trimmedPrefix === keyPrefix && trimmedNote === noteFilter) return;
    const timer = window.setTimeout(() => {
      setKeyPrefix(trimmedPrefix);
      setNoteFilter(trimmedNote);
      setOffset(0);
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          if (trimmedPrefix) next.set("key_prefix", trimmedPrefix);
          else next.delete("key_prefix");
          if (trimmedNote) next.set("note", trimmedNote);
          else next.delete("note");
          return next;
        },
        { replace: true },
      );
    }, 280);
    return () => window.clearTimeout(timer);
  }, [prefixDraft, noteDraft, keyPrefix, noteFilter, setSearchParams]);

  function clearUrlParam(param: "credential_id" | "key_prefix" | "note") {
    if (param === "key_prefix") {
      setPrefixDraft("");
      setKeyPrefix("");
    } else if (param === "note") {
      setNoteDraft("");
      setNoteFilter("");
    }
    setOffset(0);
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        next.delete(param);
        return next;
      },
      { replace: true },
    );
  }

  function resetAllFilters() {
    setSampleFilter("all");
    setPrefixDraft("");
    setNoteDraft("");
    setKeyPrefix("");
    setNoteFilter("");
    setOffset(0);
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        next.delete("credential_id");
        next.delete("key_prefix");
        next.delete("note");
        return next;
      },
      { replace: true },
    );
  }

  const queryFilter = useMemo<TrustedKeysQuery>(
    () => ({
      credential_id: urlCredentialId || undefined,
      key_prefix: keyPrefix || undefined,
      note: noteFilter || undefined,
      sample_filter: sampleFilter,
      sort,
      offset,
      limit: PAGE_SIZE,
    }),
    [urlCredentialId, keyPrefix, noteFilter, sampleFilter, sort, offset],
  );

  const keysQuery = useQuery({
    queryKey: queryKeys.trustedKeys(queryFilter),
    queryFn: ({ signal }) => listTrustedKeys(queryFilter, { signal }),
    placeholderData: keepPreviousData,
  });

  const items = keysQuery.data?.items ?? [];
  const total = keysQuery.data?.total ?? 0;

  useEffect(() => {
    if (keysQuery.data) {
      onTotalChange?.(total);
    }
  }, [keysQuery.data, total, onTotalChange]);

  useEffect(() => {
    const valid = new Set(items.map((i) => i.id));
    setSelectedIds((prev) => {
      const next = prev.filter((id) => valid.has(id));
      return next.length === prev.length ? prev : next;
    });
  }, [items]);

  async function invalidateTrustedKeys() {
    await queryClient.invalidateQueries({ queryKey: ["trusted-keys"] });
  }

  const noteMutation = useMutation({
    mutationFn: ({ id, note }: { id: string; note: string }) =>
      updateTrustedKeyNote(id, note),
    onSuccess: async () => {
      notifySuccess("凭证备注已保存");
      await invalidateTrustedKeys();
    },
    onError: (err) => {
      notifyError(err);
    },
  });

  const sampleMutation = useMutation({
    mutationFn: ({ id, rate }: { id: string; rate: number }) =>
      updateKeySampleRate(id, rate),
    onMutate: ({ id }) => {
      setBusyKeyId(id);
    },
    onSuccess: async (_res, vars) => {
      notifySuccess(
        vars.rate === 0
          ? "已设为免审 (0%)"
          : `已更新抽样率为 ${vars.rate}%`,
      );
      await invalidateTrustedKeys();
    },
    onError: (err) => {
      notifyError(err);
    },
    onSettled: () => {
      setBusyKeyId(null);
    },
  });

  const batchSampleMutation = useMutation({
    mutationFn: ({ ids, rate }: { ids: string[]; rate: number }) =>
      updateTrustedKeysSamplingBatch(ids, rate),
    onSuccess: async (res, vars) => {
      notifySuccess(
        `已批量更新 ${formatCount(res.updated)} 个凭证抽样率为 ${vars.rate}%`,
      );
      setSelectedIds([]);
      await invalidateTrustedKeys();
    },
    onError: (err) => {
      notifyError(err);
    },
  });

  const revokeMutation = useMutation({
    mutationFn: (id: string) => deleteTrustedKey(id),
    onSuccess: async (res) => {
      notifySuccess("已重置该凭证的抽样规则");
      setSelectedIds((prev) => prev.filter((id) => id !== res.id));
      await invalidateTrustedKeys();
    },
    onError: (err) => {
      notifyError(err);
    },
  });

  function handleRequestSingleRate(item: TrustedKey, rate: number) {
    if (rate === 0) {
      setPendingExempt({ kind: "single", key: item });
      return;
    }
    sampleMutation.mutate({ id: item.id, rate });
  }

  function handleRequestBatchRate(rate: number) {
    if (selectedIds.length === 0) return;
    if (rate === 0) {
      setPendingExempt({ kind: "batch", ids: [...selectedIds] });
      return;
    }
    batchSampleMutation.mutate({ ids: selectedIds, rate });
  }

  const visibleIds = items.map((i) => i.id);
  const allSelected =
    visibleIds.length > 0 && visibleIds.every((id) => selectedIds.includes(id));
  const currentPage = Math.floor(offset / PAGE_SIZE) + 1;
  const idleDays = policy.trusted_key_idle_days ?? 30;

  return (
    <div className="space-y-4">
      {/* Exact Credential Deep-Link Banner */}
      {urlCredentialId && (
        <div
          role="status"
          className="flex flex-wrap items-center justify-between gap-2 rounded-2xl border border-teal-500/30 bg-teal-500/[0.07] px-4 py-2.5 text-xs text-teal-800 dark:text-teal-200"
        >
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            <span className="font-semibold">已精准定位凭证</span>
            <code className="max-w-[260px] truncate rounded-md bg-teal-500/12 px-1.5 py-0.5 font-mono text-[11px] font-medium">
              {urlCredentialId}
            </code>
          </div>
          <Button
            type="button"
            size="xs"
            variant="ghost"
            onClick={() => clearUrlParam("credential_id")}
            aria-label="清除精准定位凭证"
            className="h-6 gap-1 px-2 text-xs text-teal-700 hover:bg-teal-500/15 dark:text-teal-300"
          >
            <X className="size-3" />
            清除
          </Button>
        </div>
      )}

      {/* Batch Selection Bar (explicitly surfaced when >= 1 key selected) */}
      {selectedIds.length > 0 && (
        <div
          role="region"
          aria-label="批量抽样率调整栏"
          className="sael-card flex flex-wrap items-center justify-between gap-3 rounded-2xl border-teal-500/35 bg-teal-500/[0.06] px-4 py-3"
        >
          <div className="flex items-center gap-2 text-xs">
            <SlidersHorizontal className="size-4 text-primary" />
            <span className="font-semibold text-foreground">
              已选择{" "}
              <span className="tabular-nums text-primary">
                {selectedIds.length}
              </span>{" "}
              个凭证
            </span>
            <Button
              type="button"
              size="xs"
              variant="ghost"
              onClick={() => setSelectedIds([])}
              className="text-muted-foreground"
            >
              取消选择
            </Button>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <div className="flex items-center gap-1">
              {([100, 50, 25, 10, 0] as const).map((preset) => (
                <Button
                  key={preset}
                  type="button"
                  size="xs"
                  variant={preset === 0 ? "destructive" : "outline"}
                  disabled={batchSampleMutation.isPending}
                  onClick={() => handleRequestBatchRate(preset)}
                  className="tabular-nums"
                >
                  {preset === 0 ? "0% 免审" : `${preset}%`}
                </Button>
              ))}
            </div>

            <div className="flex items-center gap-2 rounded-xl border border-border bg-card px-2.5 py-1">
              <div className="w-24">
                <Slider
                  min={0}
                  max={100}
                  step={5}
                  value={[batchRate]}
                  thumbLabel="批量设置抽样率"
                  onValueChange={(vals) => {
                    if (vals[0] !== undefined) setBatchRate(vals[0]);
                  }}
                />
              </div>
              <span className="w-9 text-right font-mono text-xs font-semibold tabular-nums text-foreground">
                {batchRate}%
              </span>
              <Button
                type="button"
                size="xs"
                disabled={batchSampleMutation.isPending}
                onClick={() => handleRequestBatchRate(batchRate)}
              >
                应用
              </Button>
            </div>
          </div>
        </div>
      )}

      {/* Main Trusted Keys Table */}
      <DataTableShell
        isLoading={keysQuery.isPending && !keysQuery.data}
        isFetching={keysQuery.isFetching}
        isEmpty={items.length === 0}
        error={keysQuery.isError ? keysQuery.error : undefined}
        onRetry={() => void keysQuery.refetch()}
        emptyTitle="暂无匹配的可信凭证"
        emptyDescription="客户端携 API Key 经网关成功代理后，系统会自动记录脱敏指纹并支持按凭证配置抽样率与备注。"
        emptyAction={
          sampleFilter !== "all" ||
          prefixDraft ||
          noteDraft ||
          Boolean(urlCredentialId) ? (
            <Button
              type="button"
              size="sm"
              variant="outline"
              onClick={resetAllFilters}
            >
              清空筛选
            </Button>
          ) : undefined
        }
        skeletonRows={6}
        skeletonCols={6}
        pagination={{
          page: currentPage,
          pageSize: PAGE_SIZE,
          total,
          hasPrev: offset > 0,
          hasNext: offset + items.length < total,
          onPrev: () => setOffset((prev) => Math.max(0, prev - PAGE_SIZE)),
          onNext: () => setOffset((prev) => prev + PAGE_SIZE),
        }}
        toolbar={
          <div className="flex w-full flex-wrap items-center justify-between gap-3">
            {/* sample_filter pills */}
            <div
              role="group"
              aria-label="抽样率状态筛选"
              className="inline-flex flex-wrap rounded-xl border border-border bg-well p-0.5"
            >
              {(
                [
                  { value: "all", label: "全部" },
                  { value: "exempt", label: "免审 (0%)" },
                  { value: "partial", label: "抽样 (<100%)" },
                  { value: "full", label: "全审 (100%)" },
                ] as const
              ).map((pill) => (
                <button
                  key={pill.value}
                  type="button"
                  aria-pressed={sampleFilter === pill.value}
                  onClick={() => {
                    setSampleFilter(pill.value);
                    setOffset(0);
                  }}
                  className={cn(
                    "cursor-pointer rounded-lg px-2.5 py-1 text-xs font-medium transition-colors",
                    sampleFilter === pill.value
                      ? "bg-card text-foreground shadow-xs"
                      : "text-muted-foreground hover:text-foreground",
                  )}
                >
                  {pill.label}
                </button>
              ))}
            </div>

            {/* Search + Sort controls */}
            <div className="flex flex-wrap items-center gap-2">
              <div className="relative w-44">
                <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
                <Input
                  aria-label="按凭证前缀搜索"
                  placeholder="凭证前缀 (sk-...)"
                  value={prefixDraft}
                  onChange={(e) => setPrefixDraft(e.target.value)}
                  className="h-8.5 rounded-xl pr-7 pl-8 text-xs"
                />
                {prefixDraft && (
                  <button
                    type="button"
                    aria-label="清空凭证前缀搜索"
                    onClick={() => clearUrlParam("key_prefix")}
                    className="absolute top-1/2 right-2 -translate-y-1/2 cursor-pointer rounded-md p-0.5 text-muted-foreground transition-colors hover:bg-accent hover:text-foreground"
                  >
                    <X className="size-3.5" />
                  </button>
                )}
              </div>
              <div className="relative w-40">
                <Input
                  aria-label="按备注搜索"
                  placeholder="搜索备注…"
                  value={noteDraft}
                  onChange={(e) => setNoteDraft(e.target.value)}
                  className="h-8.5 rounded-xl pr-7 text-xs"
                />
                {noteDraft && (
                  <button
                    type="button"
                    aria-label="清空备注搜索"
                    onClick={() => clearUrlParam("note")}
                    className="absolute top-1/2 right-2 -translate-y-1/2 cursor-pointer rounded-md p-0.5 text-muted-foreground transition-colors hover:bg-accent hover:text-foreground"
                  >
                    <X className="size-3.5" />
                  </button>
                )}
              </div>
              <Select
                value={sort}
                onValueChange={(val) => {
                  setSort(val as SortMode);
                  setOffset(0);
                }}
              >
                <SelectTrigger aria-label="排序方式" className="h-8.5 text-xs">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent position="popper">
                  <SelectItem value="last_seen">按最近活跃排序</SelectItem>
                  <SelectItem value="sample_rate">按抽样率排序</SelectItem>
                </SelectContent>
              </Select>
            </div>
          </div>
        }
      >
        <Table>
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead className="w-10 pl-4">
                <Checkbox
                  aria-label="全选当前页凭证"
                  checked={allSelected}
                  onCheckedChange={(checked) => {
                    if (checked) {
                      setSelectedIds((prev) => [
                        ...new Set([...prev, ...visibleIds]),
                      ]);
                    } else {
                      const set = new Set(visibleIds);
                      setSelectedIds((prev) => prev.filter((id) => !set.has(id)));
                    }
                  }}
                />
              </TableHead>
              <TableHead className="w-[210px]">凭证指纹 / 上游</TableHead>
              <TableHead className="w-[220px]">备注</TableHead>
              <TableHead className="w-[150px]">抽样率</TableHead>
              <TableHead className="w-[170px]">活跃与过期预计</TableHead>
              <TableHead className="w-[170px] pr-4 text-right">操作</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {items.map((item) => {
              const isSelected = selectedIds.includes(item.id);
              const eta = computeTrustedKeyExpiryEta(
                item.last_seen_at,
                idleDays,
              );
              const isRowBusy = busyKeyId === item.id;

              return (
                <TableRow
                  key={item.id}
                  data-state={isSelected ? "selected" : undefined}
                >
                  <TableCell className="pl-4">
                    <Checkbox
                      aria-label={`选择凭证 ${item.masked_key}`}
                      checked={isSelected}
                      onCheckedChange={(checked) => {
                        setSelectedIds((prev) =>
                          checked
                            ? [...new Set([...prev, item.id])]
                            : prev.filter((id) => id !== item.id),
                        );
                      }}
                    />
                  </TableCell>

                  <TableCell>
                    <div className="space-y-0.5">
                      <div className="flex items-center gap-1">
                        <code className="font-mono text-xs font-semibold text-foreground">
                          {item.masked_key}
                        </code>
                        <CopyButton
                          value={item.id}
                          label="复制凭证 ID"
                          size="icon-xs"
                        />
                      </div>
                      <div className="max-w-[180px] truncate text-[11px] text-muted-foreground">
                        {item.upstream || "默认上游"}
                      </div>
                    </div>
                  </TableCell>

                  <TableCell>
                    <InlineNoteCell
                      item={item}
                      onSave={async (id, note) => {
                        await noteMutation.mutateAsync({ id, note });
                      }}
                    />
                  </TableCell>

                  <TableCell>
                    <SampleRateCell
                      item={item}
                      busy={isRowBusy}
                      onRequestRate={handleRequestSingleRate}
                    />
                  </TableCell>

                  <TableCell>
                    <div className="space-y-1 text-xs">
                      <div className="tabular-nums text-foreground">
                        {formatRelative(item.last_seen_at)}活跃
                      </div>
                      <StatusBadge tone={eta.tone} size="xs" dot={false}>
                        {eta.label}
                      </StatusBadge>
                    </div>
                  </TableCell>

                  <TableCell className="pr-4 text-right">
                    <div className="inline-flex items-center justify-end gap-1.5">
                      <Button
                        size="xs"
                        variant="ghost"
                        asChild
                        className="text-primary hover:bg-primary/10"
                      >
                        <Link
                          to={`/events?credential_id=${encodeURIComponent(item.id)}`}
                        >
                          查看记录
                          <ArrowUpRight className="size-3" />
                        </Link>
                      </Button>
                      <Button
                        type="button"
                        size="xs"
                        variant="ghost"
                        aria-label={`重置凭证 ${item.masked_key}`}
                        onClick={() => setPendingRevoke(item)}
                        className="text-muted-foreground hover:bg-rose-500/10 hover:text-rose-600 dark:hover:text-rose-400"
                      >
                        <RotateCcw className="size-3.5" />
                        重置
                      </Button>
                    </div>
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      </DataTableShell>

      {/* High-Risk Confirmation Dialog for 0% Exempt */}
      <ConfirmDialog
        open={Boolean(pendingExempt)}
        onOpenChange={(open) => !open && setPendingExempt(null)}
        tone="danger"
        title={
          pendingExempt?.kind === "batch"
            ? `高危操作：将 ${pendingExempt.ids.length} 个凭证设为免审 (0%)？`
            : `高危操作：将凭证 ${pendingExempt?.key.masked_key ?? ""} 设为免审 (0%)？`
        }
        description={
          <div className="space-y-1.5">
            <p>
              将抽样率设为 <strong className="text-rose-600 dark:text-rose-400">0%（免审）</strong>{" "}
              后，使用该凭证发起的所有请求将<strong>完全跳过内容安全审核直接放行</strong>，不再送交分类器评估。
            </p>
            <p className="text-xs text-muted-foreground">
              仅建议对完全可信的内部服务凭证开启免审；如需降低成本同时保持风控威慑，建议使用 10%–50% 抽样审核。
            </p>
          </div>
        }
        confirmLabel="确认设为 0% 免审"
        loading={sampleMutation.isPending || batchSampleMutation.isPending}
        onConfirm={async () => {
          if (!pendingExempt) return;
          if (pendingExempt.kind === "single") {
            await sampleMutation.mutateAsync({
              id: pendingExempt.key.id,
              rate: 0,
            });
          } else {
            await batchSampleMutation.mutateAsync({
              ids: pendingExempt.ids,
              rate: 0,
            });
          }
          setPendingExempt(null);
        }}
      />

      {/* Reset Trusted Key Rules Confirmation Dialog */}
      <ConfirmDialog
        open={Boolean(pendingRevoke)}
        onOpenChange={(open) => !open && setPendingRevoke(null)}
        tone="danger"
        title="重置该凭证的抽样规则？"
        description={`重置后将移除 ${pendingRevoke?.masked_key ?? "该凭证"} 的自定义抽样率与备注，后续请求将恢复按默认 100% 全审处理。`}
        confirmLabel="确认重置"
        loading={revokeMutation.isPending}
        onConfirm={async () => {
          if (!pendingRevoke) return;
          await revokeMutation.mutateAsync(pendingRevoke.id);
          setPendingRevoke(null);
        }}
      />
    </div>
  );
}
