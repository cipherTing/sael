import { useEffect, useId, useRef, useState } from "react";
import { useNavigate } from "react-router";
import {
  AlertTriangle,
  ArrowUpRight,
  CheckCircle2,
  Info,
  ShieldAlert,
  Sparkles,
} from "lucide-react";
import type { RuntimeDiagnosis } from "@/api/types";
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@/components/ui/popover";
import { StatusBadge } from "@/components/shared/StatusBadge";
import { formatSeverityLabel } from "@/lib/format";
import { cn } from "@/lib/utils";

type HealthScoreRingProps = {
  score: number;
  diagnosis?: RuntimeDiagnosis[];
  loading?: boolean;
};

const RADIUS = 46;
const CIRCUMFERENCE = 2 * Math.PI * RADIUS;

function scoreTheme(score: number) {
  if (score >= 90) {
    return {
      label: "运行健康",
      gradFrom: "#34d399",
      gradMid: "#14b8a6",
      gradTo: "#22d3ee",
      halo: "stroke-emerald-500/20 dark:stroke-teal-400/20",
      text: "text-emerald-600 dark:text-emerald-400",
      badgeTone: "ok" as const,
      glow: "drop-shadow-[0_0_12px_rgba(20,184,166,0.34)]",
    };
  }
  if (score >= 70) {
    return {
      label: "轻度降级",
      gradFrom: "#fbbf24",
      gradMid: "#f59e0b",
      gradTo: "#f97316",
      halo: "stroke-amber-500/20 dark:stroke-amber-400/20",
      text: "text-amber-600 dark:text-amber-400",
      badgeTone: "warn" as const,
      glow: "drop-shadow-[0_0_12px_rgba(245,158,11,0.34)]",
    };
  }
  return {
    label: "高危告警",
    gradFrom: "#fb7185",
    gradMid: "#f43f5e",
    gradTo: "#e11d48",
    halo: "stroke-rose-500/25 dark:stroke-rose-400/25",
    text: "text-rose-600 dark:text-rose-400",
    badgeTone: "danger" as const,
    glow: "drop-shadow-[0_0_14px_rgba(244,63,94,0.38)]",
  };
}

function severityMeta(severity: RuntimeDiagnosis["severity"]) {
  const label = formatSeverityLabel(severity);
  if (severity === "critical") {
    return {
      icon: ShieldAlert,
      tone: "danger" as const,
      label,
      box: "border-rose-500/30 bg-rose-500/[0.06]",
      iconColor: "text-rose-600 dark:text-rose-400",
    };
  }
  if (severity === "warning") {
    return {
      icon: AlertTriangle,
      tone: "warn" as const,
      label,
      box: "border-amber-500/30 bg-amber-500/[0.06]",
      iconColor: "text-amber-600 dark:text-amber-400",
    };
  }
  return {
    icon: Info,
    tone: "info" as const,
    label,
    box: "border-sky-500/25 bg-sky-500/[0.05]",
    iconColor: "text-sky-600 dark:text-sky-400",
  };
}

export function HealthScoreRing({
  score,
  diagnosis = [],
  loading = false,
}: HealthScoreRingProps) {
  const navigate = useNavigate();
  const gradientId = useId();
  const [open, setOpen] = useState(false);
  const closeTimerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (closeTimerRef.current !== null) {
        window.clearTimeout(closeTimerRef.current);
      }
    };
  }, []);

  function cancelClose() {
    if (closeTimerRef.current !== null) {
      window.clearTimeout(closeTimerRef.current);
      closeTimerRef.current = null;
    }
  }

  function scheduleClose() {
    cancelClose();
    closeTimerRef.current = window.setTimeout(() => {
      setOpen(false);
      closeTimerRef.current = null;
    }, 180);
  }

  const clamped = Math.max(0, Math.min(100, Math.round(score)));
  const dashOffset = CIRCUMFERENCE * (1 - clamped / 100);
  const theme = scoreTheme(clamped);
  const criticalCount = diagnosis.filter(
    (d) => d.severity === "critical",
  ).length;
  const warningCount = diagnosis.filter((d) => d.severity === "warning").length;
  const issueCount = diagnosis.length;
  const issueBadgeColor =
    criticalCount > 0
      ? "bg-rose-500"
      : warningCount > 0
        ? "bg-amber-500"
        : "bg-sky-500";

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <button
          type="button"
          aria-label={`系统健康评分 ${clamped} 分，点击或悬停查看智能诊断`}
          onMouseEnter={() => {
            cancelClose();
            setOpen(true);
          }}
          onMouseLeave={scheduleClose}
          className={cn(
            "group relative flex flex-col items-center gap-2 rounded-2xl p-2 text-center transition-all outline-none",
            "hover:bg-accent/60 focus-visible:ring-2 focus-visible:ring-ring",
          )}
        >
          <div className="relative flex size-28 items-center justify-center sm:size-[120px]">
            <svg
              viewBox="0 0 118 118"
              className="size-full -rotate-90 overflow-visible"
              aria-hidden="true"
            >
              <defs>
                <linearGradient
                  id={gradientId}
                  x1="0%"
                  y1="0%"
                  x2="100%"
                  y2="100%"
                >
                  <stop offset="0%" stopColor={theme.gradFrom} />
                  <stop offset="55%" stopColor={theme.gradMid} />
                  <stop offset="100%" stopColor={theme.gradTo} />
                </linearGradient>
              </defs>
              {/* Subtle outer halo ring */}
              <circle
                cx="59"
                cy="59"
                r={RADIUS + 7}
                fill="none"
                strokeWidth="1.5"
                strokeDasharray="3 5"
                className={theme.halo}
              />
              {/* Background track */}
              <circle
                cx="59"
                cy="59"
                r={RADIUS}
                fill="none"
                strokeWidth="8"
                className="stroke-slate-200/85 dark:stroke-slate-800/90"
              />
              {/* Luminous gradient progress arc */}
              <circle
                cx="59"
                cy="59"
                r={RADIUS}
                fill="none"
                stroke={`url(#${gradientId})`}
                strokeWidth="8"
                strokeLinecap="round"
                strokeDasharray={CIRCUMFERENCE}
                strokeDashoffset={loading ? CIRCUMFERENCE * 0.25 : dashOffset}
                className={cn(
                  "transition-[stroke-dashoffset] duration-700 ease-out",
                  theme.glow,
                )}
              />
            </svg>

            <div className="absolute inset-0 flex flex-col items-center justify-center">
              {loading ? (
                <div className="sael-skeleton h-7 w-12 rounded-md" />
              ) : (
                <>
                  <span
                    className={cn(
                      "text-3xl font-bold tracking-tight tabular-nums leading-none",
                      theme.text,
                    )}
                  >
                    {clamped}
                  </span>
                  <span className="mt-1 text-[11px] font-medium text-muted-foreground">
                    健康评分
                  </span>
                </>
              )}
            </div>

            {issueCount > 0 && !loading && (
              <span
                className={cn(
                  "absolute -top-0.5 -right-0.5 inline-flex min-w-5 items-center justify-center rounded-full px-1.5 py-0.5 text-[10px] font-bold tabular-nums text-white shadow-sm",
                  issueBadgeColor,
                )}
              >
                {issueCount}
              </span>
            )}
          </div>

          <div className="flex items-center gap-1.5">
            <StatusBadge
              tone={theme.badgeTone}
              size="xs"
              pulse={clamped < 70}
            >
              {theme.label}
            </StatusBadge>
            <span className="inline-flex items-center gap-0.5 text-[11px] font-medium text-muted-foreground transition-colors group-hover:text-foreground">
              <Sparkles className="size-3 text-teal-500" />
              诊断
            </span>
          </div>
        </button>
      </PopoverTrigger>

      <PopoverContent
        align="start"
        sideOffset={8}
        onMouseEnter={cancelClose}
        onMouseLeave={scheduleClose}
        className="w-80 p-0 sm:w-96"
      >
        <div className="flex items-center justify-between border-b border-border px-4 py-3">
          <div className="flex items-center gap-2">
            <Sparkles className="size-4 text-teal-500" />
            <h3 className="text-sm font-semibold text-foreground">
              智能运行诊断
            </h3>
          </div>
          <StatusBadge tone={theme.badgeTone} size="xs" dot={false}>
            {clamped} / 100
          </StatusBadge>
        </div>

        <div className="max-h-80 space-y-2.5 overflow-y-auto p-3.5">
          {diagnosis.length === 0 ? (
            <div className="flex items-start gap-2.5 rounded-xl border border-emerald-500/25 bg-emerald-500/[0.06] p-3 text-xs">
              <CheckCircle2 className="mt-0.5 size-4 shrink-0 text-emerald-500" />
              <div className="space-y-0.5">
                <p className="font-semibold text-foreground">
                  系统全面健康，未发现异常诊断项
                </p>
                <p className="leading-relaxed text-muted-foreground">
                  核心存储、审核分类器、上游连接与内存护栏均处于安全水位。
                </p>
              </div>
            </div>
          ) : (
            diagnosis.map((item, idx) => {
              const meta = severityMeta(item.severity);
              const Icon = meta.icon;
              return (
                <div
                  key={`${item.title}-${idx}`}
                  className={cn(
                    "space-y-2 rounded-xl border p-3 text-xs",
                    meta.box,
                  )}
                >
                  <div className="flex items-start justify-between gap-2">
                    <div className="flex items-start gap-2">
                      <Icon
                        className={cn("mt-0.5 size-4 shrink-0", meta.iconColor)}
                      />
                      <span className="font-semibold text-foreground">
                        {item.title}
                      </span>
                    </div>
                    <StatusBadge tone={meta.tone} size="xs" dot={false}>
                      {meta.label}
                    </StatusBadge>
                  </div>
                  {item.impact && (
                    <p className="leading-relaxed text-muted-foreground">
                      {item.impact}
                    </p>
                  )}
                  {item.action && (
                    <div className="flex items-center justify-between gap-2 pt-0.5">
                      {item.route ? (
                        <button
                          type="button"
                          onClick={() => {
                            setOpen(false);
                            navigate(item.route!);
                          }}
                          className="inline-flex cursor-pointer items-center gap-1 rounded-lg bg-card px-2.5 py-1 text-xs font-medium text-primary ring-1 ring-border transition-colors hover:bg-accent"
                        >
                          <span>{item.action}</span>
                          <ArrowUpRight className="size-3.5" />
                        </button>
                      ) : (
                        <span className="font-medium text-foreground">
                          建议：{item.action}
                        </span>
                      )}
                    </div>
                  )}
                </div>
              );
            })
          )}
        </div>
      </PopoverContent>
    </Popover>
  );
}
