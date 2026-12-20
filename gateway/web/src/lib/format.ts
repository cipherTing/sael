// Module-singleton Intl.NumberFormat instances for zero-allocation zh-CN formatting.
const countFormatter = new Intl.NumberFormat("zh-CN");
const compactFormatter = new Intl.NumberFormat("zh-CN", {
  notation: "compact",
  maximumFractionDigits: 1,
});
const oneDecimalFormatter = new Intl.NumberFormat("zh-CN", {
  maximumFractionDigits: 1,
});
const twoDecimalFormatter = new Intl.NumberFormat("zh-CN", {
  maximumFractionDigits: 2,
});
const fixedTwoDecimalFormatter = new Intl.NumberFormat("zh-CN", {
  minimumFractionDigits: 2,
  maximumFractionDigits: 2,
});

function pad2(n: number): string {
  return String(n).padStart(2, "0");
}

function toDate(value: string | number | Date | null | undefined): Date | null {
  if (value === null || value === undefined || value === "") return null;
  const date = value instanceof Date ? value : new Date(value);
  if (!Number.isFinite(date.getTime()) || date.getUTCFullYear() <= 1) {
    return null;
  }
  return date;
}

export function formatCount(value: number | null | undefined): string {
  if (value === null || value === undefined || !Number.isFinite(value))
    return "—";
  return countFormatter.format(value);
}

export function formatCompactCount(value: number | null | undefined): string {
  if (value === null || value === undefined || !Number.isFinite(value))
    return "—";
  if (Math.abs(value) < 10_000) return countFormatter.format(value);
  return compactFormatter.format(value);
}

export function formatPercent(
  value: number | null | undefined,
  decimals: 1 | 2 = 2,
): string {
  if (value === null || value === undefined || !Number.isFinite(value))
    return "—";
  const fmt = decimals === 1 ? oneDecimalFormatter : twoDecimalFormatter;
  return `${fmt.format(value)}%`;
}

export function formatDuration(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms)) return "—";
  if (ms < 0) return "0 ms";
  if (ms < 1) return `${twoDecimalFormatter.format(ms)} ms`;
  if (ms < 1000) return `${oneDecimalFormatter.format(ms)} ms`;
  if (ms < 10_000) return `${fixedTwoDecimalFormatter.format(ms / 1000)} s`;
  return `${twoDecimalFormatter.format(ms / 1000)} s`;
}

export function formatBytes(bytes: number | null | undefined): string {
  if (bytes === null || bytes === undefined || !Number.isFinite(bytes))
    return "—";
  if (bytes <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let size = bytes;
  let idx = 0;
  while (size >= 1024 && idx < units.length - 1) {
    size /= 1024;
    idx++;
  }
  const formatted =
    idx === 0
      ? countFormatter.format(Math.round(size))
      : size >= 100
        ? oneDecimalFormatter.format(size)
        : twoDecimalFormatter.format(size);
  return `${formatted} ${units[idx]}`;
}

export function formatRPM(value: number | null | undefined): string {
  if (value === null || value === undefined || !Number.isFinite(value))
    return "—";
  if (value > 0 && value < 0.01) return "<0.01";
  return twoDecimalFormatter.format(value);
}

export function formatTime(
  value: string | number | Date | null | undefined,
  options?: { seconds?: boolean },
): string {
  const d = toDate(value);
  if (!d) return "—";
  const base = `${d.getFullYear()}/${pad2(d.getMonth() + 1)}/${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
  return options?.seconds ? `${base}:${pad2(d.getSeconds())}` : base;
}

export function formatClock(
  value: string | number | Date | null | undefined,
): string {
  const d = toDate(value);
  if (!d) return "—";
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`;
}

export function formatRelative(
  value: string | number | Date | null | undefined,
  now = Date.now(),
): string {
  const d = toDate(value);
  if (!d) return "—";
  const diffSec = Math.round((now - d.getTime()) / 1000);
  const abs = Math.abs(diffSec);
  const suffix = diffSec >= 0 ? "前" : "后";
  if (abs < 5) return diffSec >= 0 ? "刚刚" : "即将";
  if (abs < 60) return `${abs} 秒${suffix}`;
  const mins = Math.floor(abs / 60);
  if (mins < 60) return `${mins} 分钟${suffix}`;
  const hours = Math.floor(mins / 60);
  if (hours < 24) return `${hours} 小时${suffix}`;
  const days = Math.floor(hours / 24);
  if (days < 30) return `${days} 天${suffix}`;
  return formatTime(d);
}

export function formatTTL(seconds: number | null | undefined): string {
  if (seconds === null || seconds === undefined || !Number.isFinite(seconds))
    return "—";
  if (seconds <= 0) return "已过期";
  const s = Math.ceil(seconds);
  if (s < 60) return `${s} 秒`;
  const m = Math.floor(s / 60);
  const remS = s % 60;
  if (m < 60) return remS > 0 ? `${m} 分 ${remS} 秒` : `${m} 分`;
  const h = Math.floor(m / 60);
  const remM = m % 60;
  if (h < 24) return remM > 0 ? `${h} 小时 ${remM} 分` : `${h} 小时`;
  const d = Math.floor(h / 24);
  const remH = h % 24;
  return remH > 0 ? `${d} 天 ${remH} 小时` : `${d} 天`;
}

export function formatSampleRateLabel(rate: number): string {
  if (rate === 0) return "免审 (0%)";
  if (rate === 100) return "全审 (100%)";
  return `抽样 (${rate}%)`;
}

export function formatSeverityLabel(severity: string): string {
  switch (severity) {
    case "critical":
      return "严重";
    case "warning":
      return "警告";
    default:
      return "提示";
  }
}

export function formatAlertDeliveryLabel(status: string): string {
  switch (status) {
    case "delivered":
    case "sent":
    case "ok":
      return "已送达";
    default:
      return "发送失败";
  }
}

/** Counts Unicode code points (matches Go utf8.RuneCountInString). */
export function runeCount(text: string | null | undefined): number {
  if (!text) return 0;
  return Array.from(text).length;
}
