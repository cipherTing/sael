import { useEffect, useState } from "react";
import { CalendarDays, ChevronDown } from "lucide-react";
import { zhCN } from "react-day-picker/locale";
import {
  format,
  startOfDay,
  startOfMonth,
  startOfWeek,
  subDays,
  subMonths,
} from "date-fns";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@/components/ui/popover";
import { Calendar } from "@/components/ui/calendar";
import { notifyError } from "@/lib/notifications";
import { cn } from "@/lib/utils";

export type TimeRangeValue = {
  key: string;
  label: string;
  hours: number;
  start?: string;
  end?: string;
  startDate?: string;
  endDate?: string;
};

export const QUICK_PRESETS: TimeRangeValue[] = [
  { key: "1h", label: "近 1 小时", hours: 1 },
  { key: "6h", label: "近 6 小时", hours: 6 },
  { key: "24h", label: "近 24 小时", hours: 24 },
  { key: "7d", label: "近 7 天", hours: 168 },
  { key: "30d", label: "近 30 天", hours: 720 },
];

const EXTRA_RELATIVE: TimeRangeValue[] = [
  { key: "15m", label: "近 15 分钟", hours: 0.25 },
  { key: "3d", label: "近 3 天", hours: 72 },
  { key: "14d", label: "近 14 天", hours: 336 },
];

const ALL_RELATIVE: TimeRangeValue[] = [...QUICK_PRESETS, ...EXTRA_RELATIVE];

export const DEFAULT_RANGE: TimeRangeValue = QUICK_PRESETS[2]; // 24h

const CALENDAR_LABELS: Record<string, string> = {
  today: "今天",
  yesterday: "昨天",
  week: "本周",
  month: "本月",
  lastMonth: "上月",
};

const MAX_SPAN_MS = 366 * 86_400_000;

function safeDateText(date: Date): string {
  return format(date, "yyyy-MM-dd");
}

function calendarRange(key: string, now = new Date()): TimeRangeValue {
  let from = startOfDay(now);
  let to = now;
  if (key === "yesterday") {
    from = subDays(from, 1);
    to = startOfDay(now);
  } else if (key === "week") {
    from = startOfWeek(now, { weekStartsOn: 1 });
  } else if (key === "month") {
    from = startOfMonth(now);
  } else if (key === "lastMonth") {
    from = startOfMonth(subMonths(now, 1));
    to = startOfMonth(now);
  }
  return {
    key,
    label: CALENDAR_LABELS[key] || DEFAULT_RANGE.label,
    hours: Math.max(0.01, (to.getTime() - from.getTime()) / 3_600_000),
    start: from.toISOString(),
    end: to.toISOString(),
  };
}

/**
 * Resolves calendar presets (`today`, `yesterday`, `week`, `month`, `lastMonth`)
 * into explicit ISO `start`/`end` query parameters for API calls.
 * Also guards against malformed URL date strings so backend requests stay valid.
 */
export function requestRange(
  query: URLSearchParams,
  now = new Date(),
): URLSearchParams {
  const next = new URLSearchParams(query);
  const key = next.get("range") || "";
  next.delete("range");

  if (Object.hasOwn(CALENDAR_LABELS, key)) {
    const value = calendarRange(key, now);
    next.delete("minutes");
    next.set("start", value.start!);
    next.set("end", value.end!);
    return next;
  }

  const startRaw = next.get("start");
  const endRaw = next.get("end");
  if (startRaw || endRaw) {
    const startMs = startRaw ? Date.parse(startRaw) : NaN;
    const endMs = endRaw ? Date.parse(endRaw) : NaN;
    if (
      !Number.isFinite(startMs) ||
      !Number.isFinite(endMs) ||
      endMs <= startMs ||
      endMs - startMs > MAX_SPAN_MS
    ) {
      next.delete("start");
      next.delete("end");
      next.set("minutes", "1440");
    }
    return next;
  }

  const minutesRaw = next.get("minutes");
  if (minutesRaw !== null) {
    const mins = Number(minutesRaw);
    if (!Number.isFinite(mins) || mins <= 0 || mins > 366 * 1440) {
      next.set("minutes", "1440");
    }
  }
  return next;
}

/**
 * Safely parses URL search parameters into a TimeRangeValue.
 * Malformed `?start=`/`?end=` or invalid `minutes` NEVER throw — they fall back cleanly to 24h.
 */
export function rangeFromQuery(query: URLSearchParams): TimeRangeValue {
  const key = query.get("range") || "";
  if (Object.hasOwn(CALENDAR_LABELS, key)) {
    return calendarRange(key);
  }

  const start = query.get("start");
  const end = query.get("end");
  if (start && end) {
    const startMs = Date.parse(start);
    const endMs = Date.parse(end);
    if (
      Number.isFinite(startMs) &&
      Number.isFinite(endMs) &&
      endMs > startMs &&
      endMs - startMs <= MAX_SPAN_MS
    ) {
      const fromDate = new Date(startMs);
      const toDate = new Date(endMs);
      return {
        key: "custom",
        label: `${format(fromDate, "MM/dd HH:mm")} – ${format(toDate, "MM/dd HH:mm")}`,
        hours: (endMs - startMs) / 3_600_000,
        start: fromDate.toISOString(),
        end: toDate.toISOString(),
        startDate: safeDateText(fromDate),
        endDate: safeDateText(new Date(endMs - 1)),
      };
    }
    return DEFAULT_RANGE;
  }

  const minutesParam = query.get("minutes");
  if (!minutesParam) return DEFAULT_RANGE;
  const minutes = Number(minutesParam);
  if (!Number.isFinite(minutes) || minutes <= 0 || minutes > 366 * 1440) {
    return DEFAULT_RANGE;
  }
  const hours = minutes / 60;
  return (
    ALL_RELATIVE.find((item) => item.hours === hours) || {
      key: "relative",
      label:
        hours < 1
          ? `近 ${Math.round(minutes)} 分钟`
          : Number.isInteger(hours)
            ? `近 ${hours} 小时`
            : `近 ${hours.toFixed(1)} 小时`,
      hours,
    }
  );
}

export function rangeQuery(
  query: URLSearchParams,
  value: TimeRangeValue,
): URLSearchParams {
  const next = new URLSearchParams(query);
  for (const key of ["minutes", "hours", "start", "end", "range"]) {
    next.delete(key);
  }
  if (Object.hasOwn(CALENDAR_LABELS, value.key)) {
    next.set("range", value.key);
  } else if (value.start && value.end) {
    next.set("start", value.start);
    next.set("end", value.end);
  } else {
    next.set("minutes", String(Math.max(1, Math.round(value.hours * 60))));
  }
  return next;
}

function useDesktopMonths(): 1 | 2 {
  const [months, setMonths] = useState<1 | 2>(() => {
    if (typeof window === "undefined" || !window.matchMedia) return 2;
    return window.matchMedia("(min-width: 768px)").matches ? 2 : 1;
  });

  useEffect(() => {
    if (typeof window === "undefined" || !window.matchMedia) return;
    const mq = window.matchMedia("(min-width: 768px)");
    const update = () => setMonths(mq.matches ? 2 : 1);
    update();
    mq.addEventListener("change", update);
    return () => mq.removeEventListener("change", update);
  }, []);

  return months;
}

export type TimeRangePickerProps = {
  value: TimeRangeValue;
  onChange: (value: TimeRangeValue) => void;
  /** Optional inline label above or beside trigger; omit for compact toolbar usage. */
  showLabel?: boolean;
  className?: string;
};

export function TimeRangePicker({
  value,
  onChange,
  showLabel = false,
  className,
}: TimeRangePickerProps) {
  const numberOfMonths = useDesktopMonths();
  const [open, setOpen] = useState(false);
  const [start, setStart] = useState(
    value.startDate || safeDateText(subDays(new Date(), 1)),
  );
  const [end, setEnd] = useState(value.endDate || safeDateText(new Date()));
  const [startTime, setStartTime] = useState("00:00");
  const [endTime, setEndTime] = useState("23:59");

  function choose(next: TimeRangeValue) {
    onChange(next);
    setOpen(false);
  }

  function applyCustom() {
    const from = new Date(`${start}T${startTime}`);
    const toBase = new Date(`${end}T${endTime}`);
    const to = new Date(toBase.getTime() + 60_000);
    if (
      !Number.isFinite(from.getTime()) ||
      !Number.isFinite(to.getTime()) ||
      to <= from
    ) {
      notifyError(new Error("请选择有效的开始和结束时间"));
      return;
    }
    if (to.getTime() - from.getTime() > MAX_SPAN_MS) {
      notifyError(new Error("时间范围不能超过 366 天"));
      return;
    }
    choose({
      key: "custom",
      label: `${format(from, "MM/dd HH:mm")} – ${format(to, "MM/dd HH:mm")}`,
      hours: (to.getTime() - from.getTime()) / 3_600_000,
      start: from.toISOString(),
      end: to.toISOString(),
      startDate: start,
      endDate: end,
    });
  }

  const parsedStart = start ? new Date(`${start}T00:00`) : undefined;
  const parsedEnd = end ? new Date(`${end}T00:00`) : undefined;
  const validStart =
    parsedStart && Number.isFinite(parsedStart.getTime())
      ? parsedStart
      : undefined;
  const validEnd =
    parsedEnd && Number.isFinite(parsedEnd.getTime()) ? parsedEnd : undefined;

  return (
    <div className={cn("inline-flex items-center gap-2", className)}>
      {showLabel && (
        <span className="text-xs font-medium text-muted-foreground">
          时间范围
        </span>
      )}
      <Popover
        open={open}
        onOpenChange={(nextOpen) => {
          if (nextOpen && value.start && value.end) {
            const fromMs = Date.parse(value.start);
            const toMs = Date.parse(value.end);
            if (Number.isFinite(fromMs) && Number.isFinite(toMs)) {
              const from = new Date(fromMs);
              const to = new Date(toMs - 60_000);
              setStart(safeDateText(from));
              setStartTime(format(from, "HH:mm"));
              setEnd(safeDateText(to));
              setEndTime(format(to, "HH:mm"));
            }
          }
          setOpen(nextOpen);
        }}
      >
        <PopoverTrigger asChild>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-9 gap-2 rounded-lg px-3 font-medium tabular-nums"
            aria-label={`时间范围：${value.label}`}
          >
            <CalendarDays className="size-4 text-primary" />
            <span>{value.label}</span>
            <ChevronDown className="size-3.5 text-muted-foreground" />
          </Button>
        </PopoverTrigger>
        <PopoverContent
          align="end"
          collisionPadding={12}
          className="w-auto max-w-[calc(100vw-24px)] p-0"
        >
          <div className="flex flex-col md:flex-row">
            {/* Quick presets sidebar */}
            <div className="flex flex-row flex-wrap gap-1 border-b border-border p-3 md:w-36 md:flex-col md:border-r md:border-b-0">
              <div className="mb-1 hidden px-2 text-[11px] font-semibold tracking-wider text-muted-foreground uppercase md:block">
                快速选择
              </div>
              {QUICK_PRESETS.map((item) => (
                <Button
                  key={item.key}
                  type="button"
                  size="sm"
                  variant={value.key === item.key ? "default" : "ghost"}
                  className="justify-start text-xs"
                  onClick={() => choose(item)}
                >
                  {item.label}
                </Button>
              ))}
              <div className="my-1 hidden h-px bg-border md:block" />
              {(
                [
                  { key: "today", label: "今天" },
                  { key: "yesterday", label: "昨天" },
                  { key: "week", label: "本周" },
                  { key: "month", label: "本月" },
                  { key: "lastMonth", label: "上月" },
                ] as const
              ).map((item) => (
                <Button
                  key={item.key}
                  type="button"
                  size="sm"
                  variant={value.key === item.key ? "default" : "ghost"}
                  className="justify-start text-xs"
                  onClick={() => choose(calendarRange(item.key))}
                >
                  {item.label}
                </Button>
              ))}
            </div>

            {/* Responsive calendar + custom time range */}
            <div className="flex flex-col justify-between p-3">
              <Calendar
                locale={zhCN}
                defaultMonth={validStart}
                mode="range"
                numberOfMonths={numberOfMonths}
                selected={{ from: validStart, to: validEnd }}
                onSelect={(range) => {
                  setStart(range?.from ? safeDateText(range.from) : "");
                  setEnd(range?.to ? safeDateText(range.to) : "");
                }}
              />
              <div className="mt-2 flex flex-col gap-2.5 border-t border-border pt-3 sm:flex-row sm:items-end">
                <div className="flex flex-1 flex-col gap-1">
                  <span className="text-[11px] font-medium text-muted-foreground">
                    开始
                  </span>
                  <div className="flex gap-1.5">
                    <Input
                      aria-label="开始日期"
                      type="date"
                      value={start}
                      onChange={(e) => setStart(e.target.value)}
                      className="h-8 text-xs tabular-nums"
                    />
                    <Input
                      aria-label="开始时间"
                      type="time"
                      value={startTime}
                      onChange={(e) => setStartTime(e.target.value)}
                      className="h-8 w-24 text-xs tabular-nums"
                    />
                  </div>
                </div>
                <div className="flex flex-1 flex-col gap-1">
                  <span className="text-[11px] font-medium text-muted-foreground">
                    结束
                  </span>
                  <div className="flex gap-1.5">
                    <Input
                      aria-label="结束日期"
                      type="date"
                      value={end}
                      onChange={(e) => setEnd(e.target.value)}
                      className="h-8 text-xs tabular-nums"
                    />
                    <Input
                      aria-label="结束时间"
                      type="time"
                      value={endTime}
                      onChange={(e) => setEndTime(e.target.value)}
                      className="h-8 w-24 text-xs tabular-nums"
                    />
                  </div>
                </div>
                <Button
                  type="button"
                  size="sm"
                  className="h-8 px-4"
                  onClick={applyCustom}
                >
                  应用
                </Button>
              </div>
            </div>
          </div>
        </PopoverContent>
      </Popover>
    </div>
  );
}
