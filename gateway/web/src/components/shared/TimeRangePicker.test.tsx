import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  DEFAULT_RANGE,
  rangeFromQuery,
  rangeQuery,
  requestRange,
  TimeRangePicker,
  type TimeRangeValue,
} from "./TimeRangePicker";

afterEach(cleanup);

const current: TimeRangeValue = { key: "24h", label: "近 24 小时", hours: 24 };

describe("TimeRangePicker", () => {
  it("applies quick preset immediately when clicked", () => {
    const onChange = vi.fn();
    render(<TimeRangePicker value={current} onChange={onChange} showLabel />);
    expect(screen.getByText("时间范围")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "时间范围：近 24 小时" }));
    fireEvent.click(screen.getByRole("button", { name: "近 7 天" }));
    expect(onChange).toHaveBeenCalledWith(
      expect.objectContaining({ key: "7d", hours: 168, label: "近 7 天" }),
    );
  });

  it("waits for apply before submitting a custom date range", () => {
    const onChange = vi.fn();
    render(<TimeRangePicker value={current} onChange={onChange} />);
    fireEvent.click(screen.getByRole("button", { name: "时间范围：近 24 小时" }));
    fireEvent.change(screen.getByLabelText("开始日期"), {
      target: { value: "2026-09-23" },
    });
    fireEvent.change(screen.getByLabelText("结束日期"), {
      target: { value: "2026-09-24" },
    });
    expect(onChange).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "应用" }));
    expect(onChange).toHaveBeenCalledWith(
      expect.objectContaining({
        key: "custom",
        startDate: "2026-09-23",
        endDate: "2026-09-24",
      }),
    );
  });

  it("never crashes on malformed URL date/minutes query parameters", () => {
    expect(
      rangeFromQuery(new URLSearchParams("start=not-a-date&end=also-bad")),
    ).toEqual(DEFAULT_RANGE);
    expect(
      rangeFromQuery(
        new URLSearchParams("start=2026-10-10T00:00:00Z&end=2026-10-01T00:00:00Z"),
      ),
    ).toEqual(DEFAULT_RANGE);
    expect(rangeFromQuery(new URLSearchParams("minutes=NaN"))).toEqual(
      DEFAULT_RANGE,
    );
    expect(rangeFromQuery(new URLSearchParams("minutes=-50"))).toEqual(
      DEFAULT_RANGE,
    );

    const sanitized = requestRange(
      new URLSearchParams("start=broken&end=broken"),
    );
    expect(sanitized.get("start")).toBeNull();
    expect(sanitized.get("minutes")).toBe("1440");
  });

  it("resolves rolling calendar presets like today cleanly", () => {
    const q = rangeQuery(new URLSearchParams(), {
      key: "today",
      label: "今天",
      hours: 1,
    });
    expect(rangeFromQuery(q).label).toBe("今天");
    expect(
      requestRange(q, new Date("2026-09-24T11:00:00Z")).get("end"),
    ).toBe("2026-09-24T11:00:00.000Z");
  });
});
