import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import {
  getChartThemePalette,
  THEME_STORAGE_KEY,
  ThemeProvider,
  useTheme,
} from "./theme";

function Probe() {
  const { theme, resolvedTheme, toggleTheme } = useTheme();
  return (
    <div>
      <span data-testid="mode">{theme}</span>
      <span data-testid="resolved">{resolvedTheme}</span>
      <button type="button" onClick={toggleTheme}>
        toggle
      </button>
    </div>
  );
}

beforeEach(() => {
  window.localStorage.clear();
  document.documentElement.classList.remove("dark");
});

afterEach(cleanup);

describe("ThemeProvider", () => {
  it("defaults to dark mode and toggles smoothly to light mode", () => {
    render(
      <ThemeProvider>
        <Probe />
      </ThemeProvider>,
    );
    expect(screen.getByTestId("resolved").textContent).toBe("dark");
    expect(document.documentElement.classList.contains("dark")).toBe(true);

    fireEvent.click(screen.getByRole("button", { name: "toggle" }));
    expect(screen.getByTestId("resolved").textContent).toBe("light");
    expect(document.documentElement.classList.contains("dark")).toBe(false);
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBe("light");
  });

  it("provides distinct chart palettes for dark and light themes", () => {
    const dark = getChartThemePalette("dark");
    const light = getChartThemePalette("light");
    expect(dark.isDark).toBe(true);
    expect(light.isDark).toBe(false);
    expect(dark.tooltipBg).not.toBe(light.tooltipBg);
  });
});
