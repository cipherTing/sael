import { Link } from "react-router";
import { ArrowRight, BellRing, KeyRound } from "lucide-react";
import type { AlertEvent, ReviewAPIOverview } from "@/api/types";
import { StatusBadge, type StatusTone } from "@/components/shared/StatusBadge";
import {
  formatAlertDeliveryLabel,
  formatCount,
  formatDuration,
  formatRelative,
  formatRPM,
  formatSeverityLabel,
} from "@/lib/format";
import { cn } from "@/lib/utils";

type DashboardFooterStripProps = {
  alertEvents: AlertEvent[];
  reviewApiEnabled: boolean;
  reviewApiOverview?: ReviewAPIOverview;
};

function alertTone(severity: string): StatusTone {
  if (severity === "critical") return "danger";
  if (severity === "warning") return "warn";
  return "info";
}

export function DashboardFooterStrip({
  alertEvents,
  reviewApiEnabled,
  reviewApiOverview,
}: DashboardFooterStripProps) {
  const recentAlerts = alertEvents.slice(0, 3);
  if (recentAlerts.length === 0 && !reviewApiEnabled) {
    return null;
  }

  return (
    <div
      className={cn(
        "grid grid-cols-1 gap-4",
        recentAlerts.length > 0 && reviewApiEnabled && "lg:grid-cols-12",
      )}
    >
      {/* Recent Alert Events Strip */}
      {recentAlerts.length > 0 && (
        <section
          aria-label="近期告警事件"
          className={cn(
            "sael-card rounded-2xl p-4 sm:p-5",
            reviewApiEnabled ? "lg:col-span-7" : "w-full",
          )}
        >
          <div className="flex items-center justify-between gap-2 pb-3">
            <div className="inline-flex items-center gap-2">
              <BellRing className="size-4 text-amber-500" />
              <h2 className="text-sm font-semibold text-foreground">
                近期告警动态
              </h2>
            </div>
            <Link
              to="/settings?section=alerts"
              className="inline-flex items-center gap-1 text-xs font-medium text-primary hover:underline"
            >
              管理告警与历史
              <ArrowRight className="size-3.5" />
            </Link>
          </div>

          <div className="space-y-2">
            {recentAlerts.map((evt) => (
              <div
                key={String(evt.id)}
                className="sael-well flex flex-wrap items-center justify-between gap-3 rounded-xl px-3 py-2 text-xs sm:flex-nowrap"
              >
                <div className="flex min-w-0 flex-1 items-center gap-2">
                  <StatusBadge tone={alertTone(evt.severity)} size="xs">
                    {formatSeverityLabel(evt.severity)}
                  </StatusBadge>
                  <span className="shrink-0 truncate font-medium text-foreground max-w-[45%]">
                    {evt.title}
                  </span>
                  {evt.message && (
                    <span className="hidden min-w-0 truncate text-muted-foreground sm:inline">
                      · {evt.message}
                    </span>
                  )}
                </div>
                <div className="flex shrink-0 items-center gap-2 tabular-nums">
                  <StatusBadge
                    tone={evt.delivered ? "ok" : "danger"}
                    size="xs"
                    dot={false}
                  >
                    {formatAlertDeliveryLabel(
                      evt.delivered ? "delivered" : "failed",
                    )}
                  </StatusBadge>
                  <span className="whitespace-nowrap text-[11px] text-muted-foreground">
                    {formatRelative(evt.time)}
                  </span>
                </div>
              </div>
            ))}
          </div>
        </section>
      )}

      {/* Compact Review API Summary Card (NO duplicate TimeRangePicker or RefreshButton) */}
      {reviewApiEnabled && (
        <section
          aria-label="独立审核 API 摘要"
          className={cn(
            "sael-card flex flex-col justify-between gap-3 rounded-2xl p-4 sm:p-5",
            recentAlerts.length > 0 ? "lg:col-span-5" : "w-full",
          )}
        >
          <div className="flex items-center justify-between gap-2">
            <div className="inline-flex items-center gap-2">
              <span className="inline-flex size-8 items-center justify-center rounded-xl bg-teal-500/12 text-teal-600 ring-1 ring-teal-500/25 dark:text-teal-300">
                <KeyRound className="size-4" />
              </span>
              <div>
                <h2 className="text-sm font-semibold text-foreground">
                  审核 API
                </h2>
                <p className="text-xs text-muted-foreground">
                  与当前时间范围同步的概要指标
                </p>
              </div>
            </div>
            <Link
              to="/review-api"
              className="inline-flex shrink-0 items-center gap-1 rounded-xl border border-border bg-well px-3 py-1.5 text-xs font-medium text-primary transition-colors hover:bg-accent"
            >
              进入管理
              <ArrowRight className="size-3.5" />
            </Link>
          </div>

          <div className="grid grid-cols-2 gap-2.5 sm:grid-cols-4">
            <div className="sael-well rounded-xl px-3 py-2">
              <div className="text-[11px] text-muted-foreground">调用总量</div>
              <div className="mt-0.5 text-base font-bold tabular-nums text-foreground">
                {formatCount(reviewApiOverview?.requests ?? 0)}
              </div>
            </div>
            <div className="sael-well rounded-xl px-3 py-2">
              <div className="text-[11px] text-muted-foreground">实时 RPM</div>
              <div className="mt-0.5 text-base font-bold tabular-nums text-foreground">
                {formatRPM(reviewApiOverview?.rpm ?? 0)}
              </div>
            </div>
            <div className="sael-well rounded-xl px-3 py-2">
              <div className="text-[11px] text-muted-foreground">命中拦截</div>
              <div className="mt-0.5 text-base font-bold tabular-nums text-rose-600 dark:text-rose-400">
                {formatCount(reviewApiOverview?.blocked ?? 0)}
              </div>
            </div>
            <div className="sael-well rounded-xl px-3 py-2">
              <div className="text-[11px] text-muted-foreground">P95 延迟</div>
              <div className="mt-0.5 text-base font-bold tabular-nums text-foreground">
                {formatDuration(reviewApiOverview?.p95_ms ?? null)}
              </div>
            </div>
          </div>
        </section>
      )}
    </div>
  );
}
