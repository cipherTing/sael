import { act, cleanup, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useAutoRefresh } from "./useAutoRefresh";

function AutoRefreshHarness({
  onRefresh,
  intervalSec = 10,
}: {
  onRefresh: () => void;
  intervalSec?: 0 | 10 | 30 | 60;
}) {
  const state = useAutoRefresh({ onRefresh, intervalSec });
  return (
    <div>
      <span data-testid="countdown">{state.countdown}</span>
      <span data-testid="paused">{String(state.paused)}</span>
      <button type="button" onClick={state.togglePaused}>
        pause
      </button>
    </div>
  );
}

beforeEach(() => {
  vi.useFakeTimers();
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("useAutoRefresh", () => {
  it("counts down and triggers refresh when visible and no modal is open", async () => {
    const onRefresh = vi.fn();
    render(<AutoRefreshHarness onRefresh={onRefresh} intervalSec={10} />);

    expect(screen.getByTestId("countdown").textContent).toBe("10");
    await act(async () => {
      vi.advanceTimersByTime(10_000);
    });
    expect(onRefresh).toHaveBeenCalledTimes(1);
  });

  it("pauses countdown while a Radix dialog modal is open", async () => {
    const onRefresh = vi.fn();
    const modal = document.createElement("div");
    modal.setAttribute("role", "dialog");
    modal.setAttribute("data-state", "open");
    document.body.appendChild(modal);

    try {
      render(<AutoRefreshHarness onRefresh={onRefresh} intervalSec={10} />);
      await act(async () => {
        vi.advanceTimersByTime(15_000);
      });
      expect(onRefresh).not.toHaveBeenCalled();
      expect(screen.getByTestId("countdown").textContent).toBe("10");
    } finally {
      document.body.removeChild(modal);
    }
  });

  it("pauses countdown when tab visibility is hidden", async () => {
    const onRefresh = vi.fn();
    const spy = vi
      .spyOn(document, "visibilityState", "get")
      .mockReturnValue("hidden");

    render(<AutoRefreshHarness onRefresh={onRefresh} intervalSec={10} />);
    await act(async () => {
      vi.advanceTimersByTime(15_000);
    });
    expect(onRefresh).not.toHaveBeenCalled();
    spy.mockRestore();
  });
});
