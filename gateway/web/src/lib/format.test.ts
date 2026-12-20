import { describe, expect, it } from "vitest";
import {
  formatAlertDeliveryLabel,
  formatBytes,
  formatCount,
  formatDuration,
  formatPercent,
  formatRelative,
  formatRPM,
  formatSampleRateLabel,
  formatSeverityLabel,
  formatTime,
  formatTTL,
  runeCount,
} from "./format";

describe("format utilities", () => {
  it("formats counts and percentages safely", () => {
    expect(formatCount(123456)).toBe("123,456");
    expect(formatCount(null)).toBe("—");
    expect(formatPercent(12.345)).toBe("12.35%");
    expect(formatPercent(null)).toBe("—");
  });

  it.each([
    [423.534, "423.5 ms"],
    [12.04, "12 ms"],
    [0.25, "0.25 ms"],
    [0.256, "0.26 ms"],
    [1000, "1.00 s"],
    [1234.56, "1.23 s"],
    [1500, "1.50 s"],
    [9999, "10.00 s"],
    [12000, "12 s"],
    [null, "—"],
  ])("formats duration %s as %s", (input, expected) => {
    expect(formatDuration(input)).toBe(expected);
  });

  it("formats bytes cleanly", () => {
    expect(formatBytes(0)).toBe("0 B");
    expect(formatBytes(512)).toBe("512 B");
    expect(formatBytes(1024 * 1024)).toBe("1 MB");
    expect(formatBytes(256 * 1024 * 1024)).toBe("256 MB");
    expect(formatBytes(null)).toBe("—");
  });

  it("formats RPM and TTL", () => {
    expect(formatRPM(0.004)).toBe("<0.01");
    expect(formatRPM(12.5)).toBe("12.5");
    expect(formatTTL(0)).toBe("已过期");
    expect(formatTTL(45)).toBe("45 秒");
    expect(formatTTL(120)).toBe("2 分");
    expect(formatTTL(125)).toBe("2 分 5 秒");
    expect(formatTTL(3600)).toBe("1 小时");
    expect(formatTTL(3660)).toBe("1 小时 1 分");
    expect(formatTTL(86400 * 2)).toBe("2 天");
    expect(formatTTL(86400 + 7200)).toBe("1 天 2 小时");
  });

  it("formats shared sample rate, severity, and alert delivery labels", () => {
    expect(formatSampleRateLabel(0)).toBe("免审 (0%)");
    expect(formatSampleRateLabel(100)).toBe("全审 (100%)");
    expect(formatSampleRateLabel(25)).toBe("抽样 (25%)");
    expect(formatSeverityLabel("critical")).toBe("严重");
    expect(formatSeverityLabel("warning")).toBe("警告");
    expect(formatSeverityLabel("info")).toBe("提示");
    expect(formatSeverityLabel("other")).toBe("提示");
    expect(formatAlertDeliveryLabel("delivered")).toBe("已送达");
    expect(formatAlertDeliveryLabel("sent")).toBe("已送达");
    expect(formatAlertDeliveryLabel("ok")).toBe("已送达");
    expect(formatAlertDeliveryLabel("failed")).toBe("发送失败");
  });

  it("formats timestamps and relative time safely, rejecting Go zero times (year <= 1)", () => {
    const base = new Date(2026, 8, 24, 14, 30, 5).getTime();
    expect(formatTime(base)).toBe("2026/09/24 14:30");
    expect(formatTime(base, { seconds: true })).toBe("2026/09/24 14:30:05");
    expect(formatTime("invalid-date")).toBe("—");
    expect(formatTime("0001-01-01T00:00:00Z")).toBe("—");
    expect(formatTime("0001-01-01T00:00:00Z", { seconds: true })).toBe("—");
    expect(formatRelative("0001-01-01T00:00:00Z", base)).toBe("—");
    expect(formatRelative(base - 3000, base)).toBe("刚刚");
    expect(formatRelative(base - 180_000, base)).toBe("3 分钟前");
  });

  it("counts Unicode runes accurately (CJK + emoji)", () => {
    expect(runeCount("你好世界")).toBe(4);
    expect(runeCount("🛡️Sael")).toBe(6); // shield + variation selector + Sael
    expect(runeCount("😀ab")).toBe(3); // surrogate pair counts as 1 rune, not 2 UTF-16 code units
    expect(runeCount("")).toBe(0);
  });
});
