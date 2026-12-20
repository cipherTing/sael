import type { ReactNode } from "react";
import { cn } from "@/lib/utils";
import { endpointGroup, endpoints } from "@/lib/analytics";

export type StatusTone =
  | "ok"
  | "warn"
  | "danger"
  | "info"
  | "muted"
  | "teal"
  | "blue";

const badgeToneStyles: Record<StatusTone, string> = {
  ok: "bg-emerald-500/12 text-emerald-700 ring-emerald-500/25 dark:text-emerald-300 dark:ring-emerald-400/25",
  warn: "bg-amber-500/12 text-amber-700 ring-amber-500/25 dark:text-amber-300 dark:ring-amber-400/25",
  danger:
    "bg-rose-500/12 text-rose-700 ring-rose-500/25 dark:text-rose-300 dark:ring-rose-400/25",
  info: "bg-sky-500/12 text-sky-700 ring-sky-500/25 dark:text-sky-300 dark:ring-sky-400/25",
  muted:
    "bg-slate-500/10 text-slate-600 ring-slate-500/20 dark:text-slate-300 dark:ring-slate-400/20",
  teal: "bg-teal-500/12 text-teal-700 ring-teal-500/25 dark:text-teal-300 dark:ring-teal-400/25",
  blue: "bg-blue-500/12 text-blue-700 ring-blue-500/25 dark:text-blue-300 dark:ring-blue-400/25",
};

const dotToneStyles: Record<StatusTone, string> = {
  ok: "bg-emerald-500 dark:bg-emerald-400",
  warn: "bg-amber-500 dark:bg-amber-400",
  danger: "bg-rose-500 dark:bg-rose-400",
  info: "bg-sky-500 dark:bg-sky-400",
  muted: "bg-slate-400 dark:bg-slate-500",
  teal: "bg-teal-500 dark:bg-teal-400",
  blue: "bg-blue-500 dark:bg-blue-400",
};

export type StatusBadgeProps = {
  tone?: StatusTone;
  label?: ReactNode;
  children?: ReactNode;
  dot?: boolean;
  pulse?: boolean;
  size?: "xs" | "sm";
  className?: string;
};

export function StatusBadge({
  tone = "muted",
  label,
  children,
  dot = true,
  pulse = false,
  size = "sm",
  className,
}: StatusBadgeProps) {
  return (
    <span
      className={cn(
        "inline-flex shrink-0 items-center gap-1.5 rounded-full font-medium whitespace-nowrap ring-1",
        size === "xs" ? "px-2 py-0.5 text-[11px]" : "px-2.5 py-0.5 text-xs",
        badgeToneStyles[tone],
        className,
      )}
    >
      {dot && (
        <span className="relative flex size-1.5 shrink-0">
          {pulse && (
            <span
              className={cn(
                "sael-pulse-ring absolute inline-flex size-full rounded-full",
                dotToneStyles[tone],
              )}
            />
          )}
          <span
            className={cn(
              "relative inline-flex size-1.5 rounded-full",
              dotToneStyles[tone],
            )}
          />
        </span>
      )}
      {label ?? children}
    </span>
  );
}

export function ActionBadge({
  action,
  reason,
  className,
}: {
  action: string;
  reason?: string;
  className?: string;
}) {
  const blocked = action === "block";
  const text = blocked
    ? "拦截"
    : reason === "condition_record_only"
      ? "条件仅记录"
      : reason === "scene_record_only"
        ? "场景仅记录"
        : reason === "non_blocking"
          ? "非阻塞仅记录"
          : "记录放行";

  return (
    <StatusBadge
      tone={blocked ? "danger" : "warn"}
      dot
      size="xs"
      className={className}
    >
      {text}
    </StatusBadge>
  );
}

export function SceneModeBadge({
  action,
  mode,
  className,
}: {
  action?: string;
  mode?: "blocking" | "non_blocking";
  className?: string;
}) {
  const blocking = mode ? mode === "blocking" : action === "block";
  return (
    <StatusBadge
      tone={blocking ? "danger" : "teal"}
      dot
      size="xs"
      className={className}
    >
      {blocking ? "阻塞审核" : "非阻塞审核"}
    </StatusBadge>
  );
}

export function EndpointLabel({
  id,
  compact = false,
  className,
}: {
  id: string;
  compact?: boolean;
  className?: string;
}) {
  const ep = endpoints.find((x) => x.id === endpointGroup(id));
  return (
    <span className={cn("inline-flex items-center gap-1.5", className)}>
      {ep && (
        <img
          src={ep.icon}
          width={16}
          height={16}
          alt={ep.provider}
          className="size-4 shrink-0 dark:invert"
        />
      )}
      <span className="truncate">{ep ? (compact ? ep.short : ep.name) : id}</span>
    </span>
  );
}
