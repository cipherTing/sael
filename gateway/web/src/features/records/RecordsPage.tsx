import { useCallback, useEffect, useMemo, useState } from "react";
import { useLocation, useSearchParams } from "react-router";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import {
  Download,
  FileSearch,
  Image as ImageIcon,
  Scissors,
} from "lucide-react";
import {
  getObservedModels,
  listEventsPaged,
  queryKeys,
} from "@/api/endpoints";
import type { Event, EventCursor } from "@/api/types";
import { Button } from "@/components/ui/button";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import {
  ActionBadge,
  DataTableShell,
  EndpointLabel,
  PageHeader,
  rangeFromQuery,
  rangeQuery,
  RefreshControl,
  requestRange,
  StatusBadge,
  type TimeRangeValue,
} from "@/components/shared";
import { errorNames } from "@/lib/analytics";
import {
  formatCount,
  formatDuration,
  formatTime,
} from "@/lib/format";
import { useAutoRefresh } from "@/lib/useAutoRefresh";
import { cn } from "@/lib/utils";
import { ExportDialog } from "./ExportDialog";
import { RecordDetailSheet } from "./RecordDetailSheet";
import { RecordsFiltersBar } from "./RecordsFiltersBar";
import {
  buildEventsApiParams,
  eventKindMeta,
  formatEndpointFallback,
  parseRecordsFilters,
  type RecordsFilterState,
} from "./recordsUtils";

const PAGE_SIZE = 50;

export default function RecordsPage() {
  const location = useLocation();
  const [searchParams, setSearchParams] = useSearchParams();
  const [exportOpen, setExportOpen] = useState(false);
  const [selectedEvent, setSelectedEvent] = useState<Event | null>(null);
  const [cursorStack, setCursorStack] = useState<EventCursor[]>([]);

  const filters = useMemo(
    () => parseRecordsFilters(searchParams),
    [searchParams],
  );
  const range = useMemo(() => rangeFromQuery(searchParams), [searchParams]);

  const resolvedRangeParams = useMemo(() => {
    const base = new URLSearchParams();
    for (const key of ["range", "minutes", "start", "end"]) {
      const val = searchParams.get(key);
      if (val) base.set(key, val);
    }
    return requestRange(base);
  }, [searchParams]);

  // Reset keyset pagination whenever filters or time range change.
  const filterSignature = useMemo(() => {
    const base = new URLSearchParams(searchParams);
    base.delete("event_id");
    return base.toString();
  }, [searchParams]);

  useEffect(() => {
    setCursorStack([]);
    setSelectedEvent(null);
  }, [filterSignature]);

  const currentCursor = cursorStack[cursorStack.length - 1];

  const apiQueryParams = useMemo(
    () =>
      buildEventsApiParams(filters, resolvedRangeParams, currentCursor, PAGE_SIZE),
    [filters, resolvedRangeParams, currentCursor],
  );
  const apiQueryString = apiQueryParams.toString();

  const eventsQuery = useQuery({
    queryKey: queryKeys.events(apiQueryString),
    queryFn: ({ signal }) =>
      listEventsPaged(new URLSearchParams(apiQueryString), { signal }),
    placeholderData: keepPreviousData,
  });

  const modelsQuery = useQuery({
    queryKey: queryKeys.models,
    queryFn: ({ signal }) => getObservedModels({ signal }),
    staleTime: 60_000,
  });

  const handleRefresh = useCallback(async () => {
    await eventsQuery.refetch();
  }, [eventsQuery]);

  const refresh = useAutoRefresh({
    onRefresh: handleRefresh,
    intervalSec: 0,
    storageKey: "sael-records-refresh-sec",
  });

  const updateFilters = useCallback(
    (patch: Partial<RecordsFilterState>) => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          for (const [key, val] of Object.entries(patch)) {
            if (val === undefined || val === null || val === "" || val === false) {
              next.delete(key);
            } else {
              next.set(key, String(val));
            }
          }
          return next;
        },
        { replace: true },
      );
    },
    [setSearchParams],
  );

  const handleRangeChange = useCallback(
    (next: TimeRangeValue) => {
      setSearchParams((prev) => rangeQuery(prev, next), { replace: true });
    },
    [setSearchParams],
  );

  const handleClearFilters = useCallback(() => {
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams();
        for (const key of ["range", "minutes", "start", "end", "kind"]) {
          const val = prev.get(key);
          if (val) next.set(key, val);
        }
        return next;
      },
      { replace: true },
    );
  }, [setSearchParams]);

  const modelOptions = useMemo(() => {
    const set = new Set<string>(modelsQuery.data?.models ?? []);
    if (filters.model) set.add(filters.model);
    return [...set].sort((a, b) => a.localeCompare(b));
  }, [modelsQuery.data?.models, filters.model]);

  const items = eventsQuery.data?.items ?? [];
  const hasMore = Boolean(eventsQuery.data?.has_more);
  const nextCursor = eventsQuery.data?.next_cursor;
  const pageNumber = cursorStack.length + 1;

  const urlEventId = searchParams.get("event_id");
  const activeEventId = selectedEvent?.id ?? urlEventId;

  const activeIndex = useMemo(
    () =>
      activeEventId ? items.findIndex((item) => item.id === activeEventId) : -1,
    [activeEventId, items],
  );
  const resolvedInitialEvent =
    selectedEvent ?? (activeIndex >= 0 ? items[activeIndex] : undefined);

  const returnPath = `${location.pathname}${location.search}`;

  function openEvent(evt: Event) {
    setSelectedEvent(evt);
  }

  const stepToEvent = useCallback(
    (nextEvt: Event) => {
      setSelectedEvent(nextEvt);
      if (urlEventId) {
        setSearchParams(
          (prev) => {
            const next = new URLSearchParams(prev);
            next.set("event_id", nextEvt.id);
            return next;
          },
          { replace: true },
        );
      }
    },
    [urlEventId, setSearchParams],
  );

  const handleStepPrev = useCallback(() => {
    if (activeIndex <= 0) return;
    stepToEvent(items[activeIndex - 1]);
  }, [activeIndex, items, stepToEvent]);

  const handleStepNext = useCallback(() => {
    if (activeIndex < 0 || activeIndex >= items.length - 1) return;
    stepToEvent(items[activeIndex + 1]);
  }, [activeIndex, items, stepToEvent]);

  const dismissSelection = useCallback(() => {
    setSelectedEvent(null);
  }, []);

  function closeEvent() {
    setSelectedEvent(null);
    if (urlEventId) {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          next.delete("event_id");
          return next;
        },
        { replace: true },
      );
    }
  }

  return (
    <div className="space-y-5">
      <PageHeader
        title="审计记录"
        icon={<FileSearch className="size-4.5" />}
        actions={
          <>
            <RefreshControl refresh={refresh} busy={eventsQuery.isFetching} />
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="h-9 rounded-lg px-3 text-xs"
              onClick={() => setExportOpen(true)}
            >
              <Download className="size-3.5 text-primary" />
              导出记录
            </Button>
          </>
        }
      />

      <RecordsFiltersBar
        filters={filters}
        range={range}
        modelOptions={modelOptions}
        onRangeChange={handleRangeChange}
        onUpdateFilter={updateFilters}
        onClearFilters={handleClearFilters}
      />

      <DataTableShell
        isLoading={eventsQuery.isPending && !eventsQuery.data}
        isFetching={eventsQuery.isFetching}
        isEmpty={items.length === 0}
        error={eventsQuery.isError ? eventsQuery.error : undefined}
        onRetry={() => void eventsQuery.refetch()}
        emptyTitle="当前筛选条件下暂无审计记录"
        emptyDescription="请尝试放宽时间范围、切换记录类型标签或清空筛选。"
        emptyAction={
          <Button
            type="button"
            size="sm"
            variant="outline"
            onClick={handleClearFilters}
          >
            清空筛选
          </Button>
        }
        skeletonRows={8}
        skeletonCols={5}
        pagination={{
          page: pageNumber,
          hasPrev: cursorStack.length > 0,
          hasNext: hasMore && Boolean(nextCursor),
          onPrev: () => setCursorStack((prev) => prev.slice(0, -1)),
          onNext: () => {
            if (nextCursor) {
              setCursorStack((prev) => [...prev, nextCursor]);
            }
          },
          summary: `第 ${pageNumber} 页 · 当前显示 ${formatCount(items.length)} 条${hasMore ? " · 还有更多" : " · 已到末页"}`,
        }}
      >
        <Table>
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead className="w-[180px] pl-4">时间 / 通道</TableHead>
              <TableHead className="w-[200px]">端点 / 模型</TableHead>
              <TableHead className="w-[220px]">判定与场景</TableHead>
              <TableHead>请求摘要</TableHead>
              <TableHead className="w-[160px] pr-4 text-right">
                耗时 / 身份
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {items.map((evt) => {
              const kindMeta = eventKindMeta(evt.kind);
              const isWs = evt.transport === "ws";
              const isReviewApi = evt.request_source === "review_api";
              const isActiveRow = Boolean(activeEventId && evt.id === activeEventId);
              return (
                <TableRow
                  key={evt.id}
                  tabIndex={0}
                  role="button"
                  aria-label={`查看审计事件 ${evt.id}`}
                  aria-current={isActiveRow ? "true" : undefined}
                  data-active={isActiveRow ? "true" : undefined}
                  onClick={(e) => {
                    const target = e.target as HTMLElement | null;
                    if (target?.closest("button,a,input")) return;
                    openEvent(evt);
                  }}
                  onKeyDown={(e) => {
                    if (e.key !== "Enter" && e.key !== " ") return;
                    const target = e.target as HTMLElement | null;
                    if (target?.closest("button,a,input")) return;
                    e.preventDefault();
                    openEvent(evt);
                  }}
                  className={cn(
                    "cursor-pointer focus-visible:bg-accent/70 focus-visible:outline-none",
                    isActiveRow &&
                      "bg-teal-500/[0.08] ring-1 ring-teal-500/25 ring-inset hover:bg-teal-500/[0.12]",
                  )}
                >
                  {/* Time + Transport + Source */}
                  <TableCell className="pl-4 align-top">
                    <div className="space-y-1">
                      <div className="font-mono text-xs font-medium tabular-nums text-foreground">
                        {formatTime(evt.time, { seconds: true })}
                      </div>
                      <div className="flex flex-wrap items-center gap-1.5">
                        {!isWs && !isReviewApi ? (
                          <span className="text-[11px] text-muted-foreground">
                            HTTP · 网关
                          </span>
                        ) : (
                          <>
                            {isWs ? (
                              <StatusBadge tone="blue" size="xs" dot={false}>
                                WS
                              </StatusBadge>
                            ) : (
                              <span className="text-[11px] text-muted-foreground">
                                HTTP
                              </span>
                            )}
                            {isReviewApi ? (
                              <StatusBadge tone="teal" size="xs" dot={false}>
                                审核 API
                              </StatusBadge>
                            ) : (
                              <span className="text-[11px] text-muted-foreground">
                                网关
                              </span>
                            )}
                          </>
                        )}
                      </div>
                    </div>
                  </TableCell>

                  {/* Endpoint + Model */}
                  <TableCell className="align-top">
                    <div className="space-y-1 text-xs">
                      <div className="font-medium text-foreground">
                        {evt.endpoint_group || evt.protocol || evt.endpoint ? (
                          <EndpointLabel
                            id={
                              evt.endpoint_group || evt.protocol || evt.endpoint
                            }
                            compact
                          />
                        ) : (
                          <span className="text-muted-foreground">
                            {formatEndpointFallback(evt.endpoint)}
                          </span>
                        )}
                      </div>
                      <div className="max-w-[185px] truncate font-mono text-[11px] text-muted-foreground">
                        {evt.model || "—"}
                      </div>
                    </div>
                  </TableCell>

                  {/* Decision + Scene + Folded Badge */}
                  <TableCell className="align-top">
                    <div className="space-y-1">
                      <div className="flex flex-wrap items-center gap-1">
                        <StatusBadge tone={kindMeta.tone} size="xs">
                          {kindMeta.label}
                        </StatusBadge>
                        {evt.kind === "hit" && evt.decision && (
                          <ActionBadge
                            action={evt.decision.action}
                            reason={evt.decision.reason}
                          />
                        )}
                      </div>
                      {evt.decision?.scene_name && (
                        <div className="max-w-[205px] truncate text-xs font-medium text-foreground">
                          {evt.decision.scene_name}
                        </div>
                      )}
                      {evt.error_kind && (
                        <div className="max-w-[205px] truncate text-xs text-rose-600 dark:text-rose-400">
                          {errorNames[evt.error_kind] || evt.error_kind}
                        </div>
                      )}
                      {evt.text_folded && (
                        <StatusBadge tone="warn" size="xs" dot={false}>
                          <Scissors className="size-3" />
                          首尾折叠 · 省 {formatCount(evt.omitted_chars ?? 0)} 字
                        </StatusBadge>
                      )}
                    </div>
                  </TableCell>

                  {/* Text Preview */}
                  <TableCell className="max-w-[360px] align-top whitespace-normal">
                    <div className="space-y-1 text-xs">
                      <p className="line-clamp-2 leading-relaxed text-foreground/90">
                        {evt.text_preview || (
                          <span className="text-muted-foreground italic">
                            （无文本摘要）
                          </span>
                        )}
                      </p>
                      {evt.has_non_text_input && (
                        <span className="inline-flex items-center gap-1 text-[11px] text-amber-600 dark:text-amber-400">
                          <ImageIcon className="size-3" />
                          含图像/非文本载荷
                        </span>
                      )}
                    </div>
                  </TableCell>

                  {/* Latency + Masked Key / Client IP */}
                  <TableCell className="pr-4 text-right align-top">
                    <div className="space-y-1 text-xs tabular-nums">
                      <div className="font-medium text-foreground">
                        {formatDuration(evt.classifier_ms ?? null)}
                      </div>
                      <div className="truncate font-mono text-[11px] text-muted-foreground">
                        {evt.masked_key || evt.client_ip || "—"}
                      </div>
                    </div>
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      </DataTableShell>

      <RecordDetailSheet
        eventId={activeEventId}
        initialEvent={resolvedInitialEvent}
        returnPath={returnPath}
        currentIndex={activeIndex >= 0 ? activeIndex : undefined}
        totalCount={items.length}
        onPrev={handleStepPrev}
        onNext={handleStepNext}
        onClose={closeEvent}
        onDismiss={dismissSelection}
        onApplyFilter={updateFilters}
      />

      <ExportDialog
        open={exportOpen}
        onOpenChange={setExportOpen}
        queryParams={apiQueryParams}
        range={range}
      />
    </div>
  );
}
