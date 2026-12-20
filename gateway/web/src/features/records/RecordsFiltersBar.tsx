import { useContext, useEffect, useMemo, useState } from "react";
import {
  ChevronDown,
  RotateCcw,
  Scissors,
  Search,
  SlidersHorizontal,
  X,
} from "lucide-react";
import { Button } from "@/components/ui/button";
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
import { Switch } from "@/components/ui/switch";
import {
  HelpTip,
  TimeRangePicker,
  type TimeRangeValue,
} from "@/components/shared";
import { ConsoleContext } from "@/layout/ConsoleContext";
import { endpoints, errorNames } from "@/lib/analytics";
import { cn } from "@/lib/utils";
import {
  allowedErrorKindsForTab,
  countActiveFilters,
  countMoreFilters,
  isErrorKindCompatibleWithTab,
  RECORD_TABS,
  supportsUnreviewedToggle,
  type RecordsFilterState,
  type RecordTabKind,
} from "./recordsUtils";

type RecordsFiltersBarProps = {
  filters: RecordsFilterState;
  range: TimeRangeValue;
  modelOptions: string[];
  onRangeChange: (next: TimeRangeValue) => void;
  onUpdateFilter: (patch: Partial<RecordsFilterState>) => void;
  onClearFilters: () => void;
};

type DrilldownChip = {
  id: string;
  label: string;
  value: string;
  onRemove: () => void;
};

export function RecordsFiltersBar({
  filters,
  range,
  modelOptions,
  onRangeChange,
  onUpdateFilter,
  onClearFilters,
}: RecordsFiltersBarProps) {
  const consoleCtx = useContext(ConsoleContext);
  const policyScenes = consoleCtx?.policy.scenes ?? [];

  const [searchDraft, setSearchDraft] = useState(filters.search);

  useEffect(() => {
    setSearchDraft(filters.search);
  }, [filters.search]);

  useEffect(() => {
    if (searchDraft === filters.search) return;
    const timer = window.setTimeout(() => {
      onUpdateFilter({ search: searchDraft });
    }, 320);
    return () => window.clearTimeout(timer);
  }, [searchDraft, filters.search, onUpdateFilter]);

  const showUnreviewed = supportsUnreviewedToggle(filters.kind);
  const showSceneFilter = filters.kind === "" || filters.kind === "hit";
  const showActionFilter = filters.kind === "" || filters.kind === "hit";
  const showErrorKindFilter =
    filters.kind === "failure" || filters.kind === "warning";
  const activeCount = countActiveFilters(filters);
  const moreCount = countMoreFilters(filters);

  const sceneOptions = useMemo(() => {
    const list = policyScenes.map((s) => ({
      id: s.id,
      name: s.name || s.id,
    }));
    if (filters.scene && !list.some((s) => s.id === filters.scene)) {
      list.push({ id: filters.scene, name: filters.scene });
    }
    return list;
  }, [policyScenes, filters.scene]);

  const sceneNameMap = useMemo(() => {
    const map = new Map<string, string>();
    for (const s of sceneOptions) {
      map.set(s.id, s.name);
    }
    return map;
  }, [sceneOptions]);

  const errorKindOptions = useMemo(() => {
    const allowed = allowedErrorKindsForTab(filters.kind);
    const list = allowed.map((id) => ({
      id,
      label: errorNames[id] || id,
    }));
    if (
      filters.error_kind &&
      isErrorKindCompatibleWithTab(filters.error_kind, filters.kind) &&
      !allowed.includes(filters.error_kind)
    ) {
      list.push({
        id: filters.error_kind,
        label: errorNames[filters.error_kind] || filters.error_kind,
      });
    }
    return list;
  }, [filters.kind, filters.error_kind]);

  const drilldownChips: DrilldownChip[] = [];

  // Active popover filters surfaced as dismissible chips
  if (filters.transport) {
    drilldownChips.push({
      id: "transport",
      label: "协议",
      value: filters.transport === "ws" ? "WebSocket (WS)" : "HTTP",
      onRemove: () => onUpdateFilter({ transport: "" }),
    });
  }
  if (filters.request_source) {
    drilldownChips.push({
      id: "request_source",
      label: "来源",
      value:
        filters.request_source === "review_api" ? "独立审核 API" : "网关代理",
      onRemove: () => onUpdateFilter({ request_source: "" }),
    });
  }
  if (filters.folded) {
    drilldownChips.push({
      id: "folded",
      label: "折叠",
      value: filters.folded === "true" ? "仅首尾折叠" : "未折叠",
      onRemove: () => onUpdateFilter({ folded: "" }),
    });
  }
  if (showUnreviewed && filters.include_unreviewed) {
    drilldownChips.push({
      id: "include_unreviewed",
      label: "未送审",
      value: "含免审 / 抽样跳过",
      onRemove: () => onUpdateFilter({ include_unreviewed: false }),
    });
  }

  // Identity & deep-link filters
  if (filters.review_api_key_id) {
    drilldownChips.push({
      id: "review_api_key_id",
      label: "审核 API Key",
      value: filters.review_api_key_id,
      onRemove: () => onUpdateFilter({ review_api_key_id: "" }),
    });
  }
  if (filters.credential_id) {
    drilldownChips.push({
      id: "credential_id",
      label: "凭证",
      value: filters.credential_id,
      onRemove: () => onUpdateFilter({ credential_id: "" }),
    });
  }
  if (filters.client_ip) {
    drilldownChips.push({
      id: "client_ip",
      label: "IP",
      value: filters.client_ip,
      onRemove: () => onUpdateFilter({ client_ip: "" }),
    });
  }
  if (filters.session_id) {
    drilldownChips.push({
      id: "session_id",
      label: "会话",
      value: filters.session_id,
      onRemove: () => onUpdateFilter({ session_id: "" }),
    });
  }

  // Contextual filters only when not already represented by an active inline dropdown
  if (filters.scene && !showSceneFilter) {
    drilldownChips.push({
      id: "scene",
      label: "场景",
      value: sceneNameMap.get(filters.scene) || filters.scene,
      onRemove: () => onUpdateFilter({ scene: "" }),
    });
  }
  if (
    filters.error_kind &&
    (!showErrorKindFilter ||
      !isErrorKindCompatibleWithTab(filters.error_kind, filters.kind))
  ) {
    drilldownChips.push({
      id: "error_kind",
      label: "异常类型",
      value: errorNames[filters.error_kind] || filters.error_kind,
      onRemove: () => onUpdateFilter({ error_kind: "" }),
    });
  }

  return (
    <div className="space-y-3">
      {/* Row 1: Accessible Tabs */}
      <div className="flex flex-wrap items-center gap-2">
        <div
          role="tablist"
          aria-label="记录类型筛选"
          className="inline-flex w-fit items-center rounded-xl border border-border bg-well p-1"
        >
          {RECORD_TABS.map((tab) => {
            const active = filters.kind === tab.value;
            return (
              <button
                key={tab.value || "all"}
                type="button"
                role="tab"
                aria-selected={active}
                onClick={() => {
                  const nextKind = tab.value as RecordTabKind;
                  const patch: Partial<RecordsFilterState> = {
                    kind: nextKind,
                  };
                  if (!supportsUnreviewedToggle(nextKind)) {
                    patch.include_unreviewed = false;
                  }
                  if (nextKind === "failure" || nextKind === "warning") {
                    patch.action = "";
                    patch.scene = "";
                  }
                  if (
                    filters.error_kind &&
                    !isErrorKindCompatibleWithTab(filters.error_kind, nextKind)
                  ) {
                    patch.error_kind = "";
                  }
                  onUpdateFilter(patch);
                }}
                className={cn(
                  "cursor-pointer rounded-lg px-3.5 py-1.5 text-xs font-semibold transition-all outline-none focus-visible:ring-2 focus-visible:ring-ring",
                  active
                    ? "bg-card text-foreground shadow-xs ring-1 ring-border"
                    : "text-muted-foreground hover:text-foreground",
                )}
              >
                {tab.label}
              </button>
            );
          })}
        </div>
      </div>

      {/* Single-Row Forensic Filter Bar */}
      <div className="sael-card space-y-2.5 rounded-2xl p-3.5">
        <div className="flex flex-wrap items-center gap-2">
          <TimeRangePicker value={range} onChange={onRangeChange} />

          {/* Search box w/ inline clear button */}
          <div className="relative min-w-[190px] flex-1 sm:max-w-xs">
            <Search className="pointer-events-none absolute top-1/2 left-3 size-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              aria-label="搜索审计记录"
              placeholder="搜索摘要、请求/会话 ID、模型、IP…"
              value={searchDraft}
              onChange={(e) => setSearchDraft(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") {
                  onUpdateFilter({ search: searchDraft });
                }
              }}
              className="h-9 rounded-lg pr-7 pl-8.5 text-xs"
            />
            {searchDraft && (
              <button
                type="button"
                aria-label="清空搜索关键词"
                onClick={() => {
                  setSearchDraft("");
                  onUpdateFilter({ search: "" });
                }}
                className="absolute top-1/2 right-2 -translate-y-1/2 cursor-pointer rounded-md p-0.5 text-muted-foreground transition-colors hover:bg-accent hover:text-foreground"
              >
                <X className="size-3.5" />
              </button>
            )}
          </div>

          {/* Contextual Scene filter (All / Hit) */}
          {showSceneFilter && (
            <Select
              value={filters.scene || "__all__"}
              onValueChange={(val) =>
                onUpdateFilter({ scene: val === "__all__" ? "" : val })
              }
            >
              <SelectTrigger
                aria-label="场景筛选"
                className="h-9 max-w-[165px] text-xs"
              >
                <SelectValue placeholder="全部场景" />
              </SelectTrigger>
              <SelectContent position="popper">
                <SelectItem value="__all__">全部场景</SelectItem>
                {sceneOptions.map((scene) => (
                  <SelectItem key={scene.id} value={scene.id}>
                    {scene.name}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          )}

          {/* Contextual Action (All / Hit) OR ErrorKind (Failure) */}
          {showActionFilter && (
            <Select
              value={filters.action || "__all__"}
              onValueChange={(val) =>
                onUpdateFilter({
                  action:
                    val === "__all__"
                      ? ""
                      : (val as RecordsFilterState["action"]),
                })
              }
            >
              <SelectTrigger aria-label="处置动作筛选" className="h-9 text-xs">
                <SelectValue placeholder="全部动作" />
              </SelectTrigger>
              <SelectContent position="popper">
                <SelectItem value="__all__">全部动作</SelectItem>
                <SelectItem value="block">拦截</SelectItem>
                <SelectItem value="allow">放行</SelectItem>
              </SelectContent>
            </Select>
          )}

          {showErrorKindFilter && (
            <Select
              value={
                filters.error_kind &&
                isErrorKindCompatibleWithTab(filters.error_kind, filters.kind)
                  ? filters.error_kind
                  : "__all__"
              }
              onValueChange={(val) =>
                onUpdateFilter({ error_kind: val === "__all__" ? "" : val })
              }
            >
              <SelectTrigger
                aria-label="异常类型筛选"
                className="h-9 max-w-[185px] text-xs"
              >
                <SelectValue placeholder="全部异常类型" />
              </SelectTrigger>
              <SelectContent position="popper">
                <SelectItem value="__all__">全部异常类型</SelectItem>
                {errorKindOptions.map((opt) => (
                  <SelectItem key={opt.id} value={opt.id}>
                    {opt.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          )}

          {/* Endpoint filter */}
          <Select
            value={filters.endpoint || "__all__"}
            onValueChange={(val) =>
              onUpdateFilter({ endpoint: val === "__all__" ? "" : val })
            }
          >
            <SelectTrigger aria-label="端点筛选" className="h-9 text-xs">
              <SelectValue placeholder="全部端点" />
            </SelectTrigger>
            <SelectContent position="popper">
              <SelectItem value="__all__">全部端点</SelectItem>
              {endpoints.map((ep) => (
                <SelectItem key={ep.id} value={ep.id}>
                  {ep.provider} · {ep.short}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>

          {/* Model filter */}
          <Select
            value={filters.model || "__all__"}
            onValueChange={(val) =>
              onUpdateFilter({ model: val === "__all__" ? "" : val })
            }
          >
            <SelectTrigger
              aria-label="模型筛选"
              className="h-9 max-w-[175px] text-xs"
            >
              <SelectValue placeholder="全部模型" />
            </SelectTrigger>
            <SelectContent position="popper">
              <SelectItem value="__all__">全部模型</SelectItem>
              {modelOptions.map((m) => (
                <SelectItem key={m} value={m}>
                  {m}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>

          {/* Compact "更多筛选" Popover */}
          <Popover>
            <PopoverTrigger asChild>
              <Button
                type="button"
                variant="outline"
                size="sm"
                aria-label={
                  moreCount > 0 ? `更多筛选（已启用 ${moreCount} 项）` : "更多筛选"
                }
                className={cn(
                  "h-9 shrink-0 gap-1.5 rounded-lg px-3 text-xs",
                  moreCount > 0 &&
                    "border-teal-500/40 bg-teal-500/[0.08] text-teal-700 hover:bg-teal-500/15 dark:text-teal-300",
                )}
              >
                <SlidersHorizontal className="size-3.5" />
                <span>更多筛选</span>
                {moreCount > 0 && (
                  <span
                    data-testid="more-filters-badge"
                    className="inline-flex min-w-4.5 items-center justify-center rounded-full bg-teal-500 px-1.5 py-0.5 text-[10px] leading-none font-semibold tabular-nums text-white dark:bg-teal-400 dark:text-slate-950"
                  >
                    {moreCount}
                  </span>
                )}
                <ChevronDown className="size-3.5 opacity-60" />
              </Button>
            </PopoverTrigger>
            <PopoverContent align="end" className="w-80 space-y-3.5 p-4">
              <div className="flex items-center justify-between gap-2">
                <span className="text-xs font-semibold text-foreground">
                  更多筛选条件
                </span>
                {moreCount > 0 && (
                  <button
                    type="button"
                    onClick={() =>
                      onUpdateFilter({
                        transport: "",
                        request_source: "",
                        folded: "",
                        include_unreviewed: false,
                      })
                    }
                    className="cursor-pointer text-[11px] font-medium text-primary hover:underline"
                  >
                    重置此组
                  </button>
                )}
              </div>

              <div className="space-y-3">
                <div className="space-y-1.5">
                  <span className="block text-[11px] font-medium text-muted-foreground">
                    传输协议
                  </span>
                  <Select
                    value={filters.transport || "__all__"}
                    onValueChange={(val) =>
                      onUpdateFilter({
                        transport:
                          val === "__all__"
                            ? ""
                            : (val as RecordsFilterState["transport"]),
                      })
                    }
                  >
                    <SelectTrigger
                      aria-label="传输协议筛选"
                      className="h-8.5 w-full text-xs"
                    >
                      <SelectValue placeholder="全部协议" />
                    </SelectTrigger>
                    <SelectContent position="popper">
                      <SelectItem value="__all__">全部协议</SelectItem>
                      <SelectItem value="http">HTTP</SelectItem>
                      <SelectItem value="ws">WebSocket (WS)</SelectItem>
                    </SelectContent>
                  </Select>
                </div>

                <div className="space-y-1.5">
                  <span className="block text-[11px] font-medium text-muted-foreground">
                    请求来源
                  </span>
                  <Select
                    value={filters.request_source || "__all__"}
                    onValueChange={(val) =>
                      onUpdateFilter({
                        request_source:
                          val === "__all__"
                            ? ""
                            : (val as RecordsFilterState["request_source"]),
                      })
                    }
                  >
                    <SelectTrigger
                      aria-label="请求来源筛选"
                      className="h-8.5 w-full text-xs"
                    >
                      <SelectValue placeholder="全部来源" />
                    </SelectTrigger>
                    <SelectContent position="popper">
                      <SelectItem value="__all__">全部来源</SelectItem>
                      <SelectItem value="gateway">网关代理</SelectItem>
                      <SelectItem value="review_api">独立审核 API</SelectItem>
                    </SelectContent>
                  </Select>
                </div>

                <div className="space-y-2.5 border-t border-border pt-3">
                  <div className="flex items-center justify-between gap-3">
                    <div className="inline-flex items-center gap-1">
                      <label
                        htmlFor="records-folded-switch"
                        className="inline-flex cursor-pointer items-center gap-1.5 text-xs font-medium text-foreground select-none"
                      >
                        <Scissors className="size-3.5 text-amber-500" />
                        仅看首尾折叠
                      </label>
                      <HelpTip label="首尾折叠与落库说明" side="top">
                        正常放行的请求默认不落库；超长文本按 40%/60% 首尾折叠送审，并保留折叠文本与省略字数。
                      </HelpTip>
                    </div>
                    <Switch
                      id="records-folded-switch"
                      size="sm"
                      aria-label="仅看首尾折叠"
                      checked={filters.folded === "true"}
                      onCheckedChange={(checked) =>
                        onUpdateFilter({ folded: checked ? "true" : "" })
                      }
                    />
                  </div>

                  {showUnreviewed && (
                    <label className="flex cursor-pointer items-center justify-between gap-3 text-xs font-medium text-foreground select-none">
                      <span>显示未送审记录（免审 / 抽样）</span>
                      <Switch
                        size="sm"
                        aria-label="显示未送审记录"
                        checked={filters.include_unreviewed}
                        onCheckedChange={(checked) =>
                          onUpdateFilter({ include_unreviewed: checked })
                        }
                      />
                    </label>
                  )}
                </div>
              </div>
            </PopoverContent>
          </Popover>

          {activeCount > 0 && (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              onClick={onClearFilters}
              className="h-9 shrink-0 px-2.5 text-xs text-muted-foreground hover:text-foreground"
            >
              <RotateCcw className="size-3.5" />
              清空筛选 ({activeCount})
            </Button>
          )}
        </div>

        {/* Dismissible Chips Strip (active popover filters + deep-link identities) */}
        {drilldownChips.length > 0 && (
          <div className="flex flex-wrap items-center gap-1.5 pt-0.5">
            {drilldownChips.map((chip) => (
              <span
                key={chip.id}
                className="inline-flex items-center gap-1.5 rounded-full border border-teal-500/30 bg-teal-500/10 px-2.5 py-0.5 text-xs text-teal-700 dark:text-teal-300"
              >
                <span className="opacity-75">{chip.label}:</span>
                <code className="max-w-[180px] truncate font-mono font-medium">
                  {chip.value}
                </code>
                <button
                  type="button"
                  aria-label={`移除${chip.label}筛选`}
                  onClick={chip.onRemove}
                  className="cursor-pointer rounded-full p-0.5 hover:bg-teal-500/20"
                >
                  <X className="size-3" />
                </button>
              </span>
            ))}
          </div>
        )}
      </div>
    </div>
  );
}
