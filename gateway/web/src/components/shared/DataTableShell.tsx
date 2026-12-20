import type { ReactNode } from "react";
import { ChevronLeft, ChevronRight, Loader2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { formatCount } from "@/lib/format";
import { cn } from "@/lib/utils";
import { EmptyState } from "./EmptyState";
import { ErrorState } from "./ErrorState";

export type DataTablePagination = {
  /** 1-based current page number (optional for cursor-only pagination). */
  page?: number;
  pageSize?: number;
  total?: number;
  hasPrev?: boolean;
  hasNext?: boolean;
  onPrev?: () => void;
  onNext?: () => void;
  /** Custom summary string (e.g. "第 1 页 · 当前显示 50 条"). */
  summary?: string;
};

export type DataTableShellProps = {
  toolbar?: ReactNode;
  isLoading?: boolean;
  isFetching?: boolean;
  isEmpty?: boolean;
  error?: unknown;
  onRetry?: () => void;
  emptyTitle?: string;
  emptyDescription?: ReactNode;
  emptyAction?: ReactNode;
  skeletonRows?: number;
  skeletonCols?: number;
  pagination?: DataTablePagination;
  footer?: ReactNode;
  children: ReactNode;
  className?: string;
};

export function DataTableShell({
  toolbar,
  isLoading = false,
  isFetching = false,
  isEmpty = false,
  error,
  onRetry,
  emptyTitle = "暂无匹配记录",
  emptyDescription,
  emptyAction,
  skeletonRows = 6,
  skeletonCols = 5,
  pagination,
  footer,
  children,
  className,
}: DataTableShellProps) {
  const showOverlay = !isLoading && isFetching;

  const paginationSummary =
    pagination?.summary ??
    (pagination?.total !== undefined
      ? `共 ${formatCount(pagination.total)} 条${pagination.page ? ` · 第 ${pagination.page} 页` : ""}`
      : pagination?.page
        ? `第 ${pagination.page} 页`
        : undefined);

  return (
    <section
      className={cn(
        "sael-card overflow-hidden rounded-2xl",
        className,
      )}
    >
      {toolbar && (
        <div className="flex flex-wrap items-center justify-between gap-3 border-b border-border px-4 py-3.5 sm:px-5">
          {toolbar}
        </div>
      )}

      <div className="relative">
        {error ? (
          <div className="p-5">
            <ErrorState error={error} onRetry={onRetry} compact />
          </div>
        ) : isLoading ? (
          <div
            className="space-y-2.5 p-5"
            role="status"
            aria-label="表格加载中"
          >
            <div className="sael-skeleton h-8 w-full rounded-lg" />
            {Array.from({ length: skeletonRows }).map((_, rowIdx) => (
              <div
                key={rowIdx}
                className="grid gap-3 py-1.5"
                style={{
                  gridTemplateColumns: `repeat(${skeletonCols}, minmax(0, 1fr))`,
                }}
              >
                {Array.from({ length: skeletonCols }).map((__, colIdx) => (
                  <div
                    key={colIdx}
                    className="sael-skeleton h-5 rounded-md"
                    style={{
                      opacity: Math.max(0.45, 1 - rowIdx * 0.08),
                    }}
                  />
                ))}
              </div>
            ))}
          </div>
        ) : isEmpty ? (
          <EmptyState
            title={emptyTitle}
            description={emptyDescription}
            action={emptyAction}
          />
        ) : (
          <div
            className={cn(
              "w-full overflow-x-auto transition-opacity duration-150",
              showOverlay && "opacity-60",
            )}
          >
            {children}
          </div>
        )}

        {showOverlay && (
          <div
            role="status"
            aria-label="正在刷新数据"
            className="pointer-events-none absolute top-3 right-3 inline-flex items-center gap-1.5 rounded-full border border-border bg-card/95 px-2.5 py-1 text-xs font-medium text-muted-foreground shadow-md backdrop-blur-xs"
          >
            <Loader2 className="size-3.5 animate-spin text-primary" />
            <span>更新中…</span>
          </div>
        )}
      </div>

      {(pagination || footer) && !error && !isLoading && (
        <div className="flex flex-wrap items-center justify-between gap-3 border-t border-border bg-well/60 px-4 py-3 text-xs text-muted-foreground sm:px-5">
          <div className="flex items-center gap-3 tabular-nums">
            {paginationSummary && <span>{paginationSummary}</span>}
            {footer}
          </div>
          {pagination && (pagination.onPrev || pagination.onNext) && (
            <div className="flex items-center gap-1.5">
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={!pagination.hasPrev || isFetching}
                onClick={pagination.onPrev}
              >
                <ChevronLeft className="size-3.5" />
                上一页
              </Button>
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={!pagination.hasNext || isFetching}
                onClick={pagination.onNext}
              >
                下一页
                <ChevronRight className="size-3.5" />
              </Button>
            </div>
          )}
        </div>
      )}
    </section>
  );
}
