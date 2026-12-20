import { AlertCircle, RotateCcw } from "lucide-react";
import { Button } from "@/components/ui/button";
import { errorMessage } from "@/lib/notifications";
import { cn } from "@/lib/utils";

export type ErrorStateProps = {
  error?: unknown;
  title?: string;
  description?: string;
  onRetry?: () => void;
  onReset?: () => void;
  resetLabel?: string;
  compact?: boolean;
  className?: string;
};

export function ErrorState({
  error,
  title = "数据加载失败",
  description,
  onRetry,
  onReset,
  resetLabel = "重置筛选",
  compact = false,
  className,
}: ErrorStateProps) {
  const detail = description ?? (error ? errorMessage(error) : undefined);

  return (
    <div
      role="alert"
      className={cn(
        "flex flex-col items-center justify-center rounded-2xl border border-rose-500/25 bg-rose-500/[0.04] text-center",
        compact ? "gap-2 px-4 py-7" : "gap-3 px-6 py-12",
        className,
      )}
    >
      <div className="inline-flex size-11 items-center justify-center rounded-2xl bg-rose-500/12 text-rose-600 ring-1 ring-rose-500/25 dark:text-rose-400">
        <AlertCircle className="size-5" />
      </div>
      <div className="space-y-1">
        <p className="text-sm font-semibold text-foreground">{title}</p>
        {detail && (
          <p className="max-w-lg text-xs leading-relaxed text-muted-foreground">
            {detail}
          </p>
        )}
      </div>
      {(onRetry || onReset) && (
        <div className="mt-1 flex flex-wrap items-center justify-center gap-2">
          {onRetry && (
            <Button type="button" size="sm" variant="outline" onClick={onRetry}>
              <RotateCcw className="size-3.5" />
              重试
            </Button>
          )}
          {onReset && (
            <Button type="button" size="sm" variant="ghost" onClick={onReset}>
              {resetLabel}
            </Button>
          )}
        </div>
      )}
    </div>
  );
}
