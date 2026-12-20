import type { ReactNode } from "react";
import { ArrowDownRight, ArrowUpRight, Minus } from "lucide-react";
import { cn } from "@/lib/utils";
import { HelpTip } from "./HelpTip";

export type KpiTone =
  | "default"
  | "teal"
  | "blue"
  | "emerald"
  | "amber"
  | "rose";

export type KpiDelta = {
  value: string;
  direction?: "up" | "down" | "flat";
  sentiment?: "good" | "bad" | "neutral";
};

export type KpiCardProps = {
  label: string;
  value: ReactNode;
  subvalue?: ReactNode;
  delta?: KpiDelta;
  icon?: ReactNode;
  tone?: KpiTone;
  tooltip?: ReactNode;
  footer?: ReactNode;
  loading?: boolean;
  onClick?: () => void;
  className?: string;
};

const iconToneStyles: Record<KpiTone, string> = {
  default:
    "bg-slate-100 text-slate-600 ring-slate-200 dark:bg-slate-800/90 dark:text-slate-300 dark:ring-slate-700/70",
  teal: "bg-teal-500/12 text-teal-700 ring-teal-500/25 dark:text-teal-300 dark:ring-teal-400/25",
  blue: "bg-blue-500/12 text-blue-700 ring-blue-500/25 dark:text-blue-300 dark:ring-blue-400/25",
  emerald:
    "bg-emerald-500/12 text-emerald-700 ring-emerald-500/25 dark:text-emerald-300 dark:ring-emerald-400/25",
  amber:
    "bg-amber-500/12 text-amber-700 ring-amber-500/25 dark:text-amber-300 dark:ring-amber-400/25",
  rose: "bg-rose-500/12 text-rose-700 ring-rose-500/25 dark:text-rose-300 dark:ring-rose-400/25",
};

const topAccentBar: Record<KpiTone, string> = {
  default: "from-slate-400/35 to-transparent",
  teal: "from-teal-400/80 via-cyan-400/40 to-transparent",
  blue: "from-blue-400/80 via-sky-400/40 to-transparent",
  emerald: "from-emerald-400/80 via-teal-400/35 to-transparent",
  amber: "from-amber-400/80 via-orange-400/35 to-transparent",
  rose: "from-rose-400/85 via-pink-400/35 to-transparent",
};

const deltaSentimentStyles: Record<
  NonNullable<KpiDelta["sentiment"]>,
  string
> = {
  good: "bg-emerald-500/12 text-emerald-700 dark:text-emerald-300",
  bad: "bg-rose-500/12 text-rose-700 dark:text-rose-300",
  neutral: "bg-slate-500/12 text-slate-600 dark:text-slate-300",
};

export function KpiCard({
  label,
  value,
  subvalue,
  delta,
  icon,
  tone = "default",
  tooltip,
  footer,
  loading = false,
  onClick,
  className,
}: KpiCardProps) {
  const InteractiveTag = onClick ? "button" : "div";

  return (
    <InteractiveTag
      type={onClick ? "button" : undefined}
      onClick={onClick}
      className={cn(
        "sael-card group relative flex w-full flex-col justify-between overflow-hidden rounded-2xl p-5 text-left transition-all duration-200",
        onClick &&
          "cursor-pointer hover:-translate-y-0.5 hover:border-teal-500/40 hover:ring-1 hover:ring-teal-500/30 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none",
        className,
      )}
    >
      {/* Subtle luminous top edge */}
      <span
        aria-hidden="true"
        className={cn(
          "pointer-events-none absolute inset-x-0 top-0 h-[2px] bg-gradient-to-r opacity-75 transition-opacity group-hover:opacity-100",
          topAccentBar[tone],
        )}
      />

      <div className="flex items-start justify-between gap-3">
        <div className="flex min-w-0 items-center gap-1.5">
          <span className="truncate text-xs font-medium tracking-wide text-muted-foreground">
            {label}
          </span>
          {tooltip && <HelpTip content={tooltip} />}
        </div>
        {icon && (
          <span
            className={cn(
              "inline-flex size-8 shrink-0 items-center justify-center rounded-xl ring-1",
              iconToneStyles[tone],
            )}
          >
            {icon}
          </span>
        )}
      </div>

      <div className="mt-3 flex items-baseline justify-between gap-2">
        {loading ? (
          <div className="sael-skeleton h-8 w-28 rounded-lg" />
        ) : (
          <div className="text-2xl font-bold tracking-tight tabular-nums text-foreground sm:text-[1.75rem]">
            {value}
          </div>
        )}
        {delta && !loading && (
          <span
            className={cn(
              "inline-flex shrink-0 items-center gap-0.5 rounded-full px-2 py-0.5 text-[11px] font-semibold tabular-nums",
              deltaSentimentStyles[delta.sentiment ?? "neutral"],
            )}
          >
            {delta.direction === "up" ? (
              <ArrowUpRight className="size-3" />
            ) : delta.direction === "down" ? (
              <ArrowDownRight className="size-3" />
            ) : (
              <Minus className="size-3" />
            )}
            {delta.value}
          </span>
        )}
      </div>

      {(subvalue || footer) && (
        <div className="mt-2.5 flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
          {loading ? (
            <div className="sael-skeleton h-4 w-36 rounded" />
          ) : (
            subvalue && <span className="tabular-nums">{subvalue}</span>
          )}
          {!loading && footer}
        </div>
      )}
    </InteractiveTag>
  );
}
