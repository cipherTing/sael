import { ChevronDown, Pause, Play, RefreshCw } from "lucide-react";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import {
  REFRESH_INTERVAL_OPTIONS,
  type RefreshInterval,
  type UseAutoRefreshResult,
} from "@/lib/useAutoRefresh";
import { cn } from "@/lib/utils";

export type RefreshControlProps = {
  refresh: UseAutoRefreshResult;
  busy?: boolean;
  label?: string;
  className?: string;
};

/**
 * Unified auto-refresh + manual trigger toolbar control backed by `useAutoRefresh`.
 */
export function RefreshControl({
  refresh,
  busy = false,
  label = "刷新",
  className,
}: RefreshControlProps) {
  const spinning = busy || refresh.isRefreshing;

  return (
    <div
      className={cn(
        "inline-flex items-center overflow-hidden rounded-lg border border-border bg-card shadow-xs",
        className,
      )}
    >
      <Button
        type="button"
        variant="ghost"
        size="sm"
        aria-label={label}
        disabled={spinning}
        onClick={() => void refresh.triggerNow()}
        className="h-9 rounded-none px-3 text-xs font-medium"
      >
        <RefreshCw className={cn("size-3.5", spinning && "animate-spin")} />
        <span>{label}</span>
      </Button>

      {refresh.intervalSec > 0 && (
        <>
          <span className="h-4 w-px bg-border" aria-hidden="true" />
          <Button
            type="button"
            variant="ghost"
            size="sm"
            aria-label={refresh.paused ? "恢复自动刷新" : "暂停自动刷新"}
            title={refresh.paused ? "恢复自动刷新" : "暂停自动刷新"}
            onClick={refresh.togglePaused}
            className="h-9 gap-1 rounded-none px-2.5 text-xs tabular-nums text-muted-foreground hover:text-foreground"
          >
            {refresh.paused ? (
              <Play className="size-3 text-amber-500" />
            ) : (
              <Pause className="size-3 text-teal-500" />
            )}
            <span>{refresh.paused ? "已暂停" : `${refresh.countdown}s`}</span>
          </Button>
        </>
      )}

      <span className="h-4 w-px bg-border" aria-hidden="true" />
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label="设置自动刷新频率"
            className="h-9 w-7 rounded-none text-muted-foreground hover:text-foreground"
          >
            <ChevronDown className="size-3.5" />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" className="w-40">
          <DropdownMenuRadioGroup
            value={String(refresh.intervalSec)}
            onValueChange={(val) =>
              refresh.setIntervalSec(Number(val) as RefreshInterval)
            }
          >
            {REFRESH_INTERVAL_OPTIONS.map((opt) => (
              <DropdownMenuRadioItem key={opt.value} value={String(opt.value)}>
                {opt.label}
              </DropdownMenuRadioItem>
            ))}
          </DropdownMenuRadioGroup>
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  );
}
