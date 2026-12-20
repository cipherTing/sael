import { act, cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { EChart, timeChartOption } from "./EChart";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("EChart", () => {
  it("initializes ECharts once and uses resize() instead of dispose+init on viewport resize", async () => {
    let width = 420;
    let triggerResize: ResizeObserverCallback = () => {};
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(
      () => new DOMRect(0, 0, width, 260),
    );
    vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue({
      measureText: (value: string) => ({ width: value.length * 6 }),
    } as unknown as CanvasRenderingContext2D);
    vi.stubGlobal(
      "ResizeObserver",
      class {
        constructor(cb: ResizeObserverCallback) {
          triggerResize = cb;
        }
        observe() {}
        unobserve() {}
        disconnect() {}
      },
    );

    render(
      <EChart
        label="resize test"
        option={{
          animation: false,
          xAxis: { type: "category", data: ["10:00", "11:00"] },
          yAxis: { type: "value" },
          series: [{ type: "bar", data: [5, 12] }],
        }}
      />,
    );

    await screen.findByText("10:00");
    const svgBefore = screen
      .getByRole("img", { name: "resize test" })
      .querySelector("svg");
    expect(svgBefore).toBeTruthy();
    expect(Number(svgBefore?.getAttribute("width"))).toBe(420);

    act(() => {
      width = 680;
      triggerResize([], {} as ResizeObserver);
    });

    const svgAfter = screen
      .getByRole("img", { name: "resize test" })
      .querySelector("svg");
    // Same SVG instance proves resize() was called without dispose()+init()!
    expect(svgAfter).toBe(svgBefore);
    expect(Number(svgAfter?.getAttribute("width"))).toBe(680);
  });

  it("caps percentage axis <= 100% and formats empty samples as 无样本", () => {
    const opt = timeChartOption(
      [
        {
          time: "2026-09-30T00:00:00Z",
          start: "2026-09-30T00:00:00Z",
          end: "2026-09-30T01:00:00Z",
          label: "2026/09/30 00:00",
          classifierCalls: 0,
          total: 0,
          checked: 0,
          hits: 0,
          blocked: 0,
          allowed: 0,
          clean: 0,
          failures: 0,
          skipped: 0,
          frozen: 0,
          hitRate: null,
          blockRate: null,
          failureRate: null,
          endpoints: {},
        },
      ],
      [{ name: "命中率", data: [2, 8, 12], color: "#14b8a6" }],
      "percent",
      "dark",
    );
    expect(opt.yAxis).toMatchObject({ min: 0, max: 15 });

    const fmt = (opt.tooltip as { formatter: (items: unknown) => string })
      .formatter;
    const html = fmt([{ dataIndex: 0, seriesName: "命中率", value: "-" }]);
    expect(html).toContain("无样本");
    expect(html).not.toContain("NaN");
  });
});
