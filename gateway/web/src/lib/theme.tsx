import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useState,
  type ReactNode,
} from "react";

export const THEME_STORAGE_KEY = "sael-theme";

export type ThemeMode = "dark" | "light" | "system";
export type ResolvedTheme = "dark" | "light";

export type ThemeContextValue = {
  theme: ThemeMode;
  resolvedTheme: ResolvedTheme;
  setTheme: (theme: ThemeMode) => void;
  toggleTheme: () => void;
};

export type ChartThemePalette = {
  isDark: boolean;
  textPrimary: string;
  textSecondary: string;
  textMuted: string;
  axisLine: string;
  splitLine: string;
  tooltipBg: string;
  tooltipBorder: string;
  tooltipText: string;
  cardBorder: string;
  emptyTrack: string;
  series: {
    teal: string;
    blue: string;
    emerald: string;
    amber: string;
    rose: string;
    violet: string;
    sky: string;
    slate: string;
  };
};

export function getChartThemePalette(
  resolvedTheme: ResolvedTheme,
): ChartThemePalette {
  if (resolvedTheme === "light") {
    return {
      isDark: false,
      textPrimary: "#0f172a",
      textSecondary: "#334155",
      textMuted: "#64748b",
      axisLine: "#e2e8f0",
      splitLine: "#f1f5f9",
      tooltipBg: "rgba(255, 255, 255, 0.94)",
      tooltipBorder: "rgba(203, 213, 225, 0.85)",
      tooltipText: "#0f172a",
      cardBorder: "#ffffff",
      emptyTrack: "#e2e8f0",
      series: {
        teal: "#0d9488",
        blue: "#2563eb",
        emerald: "#059669",
        amber: "#d97706",
        rose: "#e11d48",
        violet: "#7c3aed",
        sky: "#0284c7",
        slate: "#94a3b8",
      },
    };
  }
  return {
    isDark: true,
    textPrimary: "#f8fafc",
    textSecondary: "#cbd5e1",
    textMuted: "#94a3b8",
    axisLine: "rgba(148, 163, 184, 0.22)",
    splitLine: "rgba(148, 163, 184, 0.12)",
    tooltipBg: "rgba(15, 23, 42, 0.88)",
    tooltipBorder: "rgba(148, 163, 184, 0.24)",
    tooltipText: "#f8fafc",
    cardBorder: "#0f172a",
    emptyTrack: "#1e293b",
    series: {
      teal: "#14b8a6",
      blue: "#3b82f6",
      emerald: "#10b981",
      amber: "#f59e0b",
      rose: "#f43f5e",
      violet: "#8b5cf6",
      sky: "#38bdf8",
      slate: "#64748b",
    },
  };
}

function readStoredTheme(): ThemeMode {
  if (typeof window === "undefined") return "dark";
  try {
    const raw = window.localStorage.getItem(THEME_STORAGE_KEY);
    if (raw === "dark" || raw === "light" || raw === "system") return raw;
  } catch {
    // Ignore storage restriction errors.
  }
  return "dark";
}

function getSystemTheme(): ResolvedTheme {
  if (typeof window === "undefined" || !window.matchMedia) return "dark";
  return window.matchMedia("(prefers-color-scheme: dark)").matches
    ? "dark"
    : "light";
}

function applyDocumentTheme(resolved: ResolvedTheme) {
  if (typeof document === "undefined") return;
  const root = document.documentElement;
  const isDark = resolved === "dark";
  root.classList.toggle("dark", isDark);
  root.dataset.theme = resolved;
  root.style.colorScheme = resolved;
  const meta = document.querySelector('meta[name="theme-color"]');
  if (meta) meta.setAttribute("content", isDark ? "#020617" : "#f8fafc");
}

const ThemeContext = createContext<ThemeContextValue>({
  theme: "dark",
  resolvedTheme: "dark",
  setTheme: () => {},
  toggleTheme: () => {},
});

export function ThemeProvider({
  children,
  defaultTheme,
}: {
  children: ReactNode;
  defaultTheme?: ThemeMode;
}) {
  const [theme, setThemeState] = useState<ThemeMode>(
    () => defaultTheme ?? readStoredTheme(),
  );
  const [systemTheme, setSystemTheme] = useState<ResolvedTheme>(() =>
    getSystemTheme(),
  );

  const resolvedTheme: ResolvedTheme =
    theme === "system" ? systemTheme : theme;

  useEffect(() => {
    applyDocumentTheme(resolvedTheme);
  }, [resolvedTheme]);

  useEffect(() => {
    if (typeof window === "undefined" || !window.matchMedia) return;
    const mq = window.matchMedia("(prefers-color-scheme: dark)");
    const onChange = (event: MediaQueryListEvent) => {
      setSystemTheme(event.matches ? "dark" : "light");
    };
    mq.addEventListener("change", onChange);
    return () => mq.removeEventListener("change", onChange);
  }, []);

  useEffect(() => {
    if (typeof window === "undefined") return;
    const onStorage = (event: StorageEvent) => {
      if (event.key !== THEME_STORAGE_KEY) return;
      const val = event.newValue;
      if (val === "dark" || val === "light" || val === "system") {
        setThemeState(val);
      }
    };
    window.addEventListener("storage", onStorage);
    return () => window.removeEventListener("storage", onStorage);
  }, []);

  const setTheme = useCallback((next: ThemeMode) => {
    setThemeState(next);
    try {
      window.localStorage.setItem(THEME_STORAGE_KEY, next);
    } catch {
      // Ignore storage errors.
    }
  }, []);

  const toggleTheme = useCallback(() => {
    setTheme(resolvedTheme === "dark" ? "light" : "dark");
  }, [resolvedTheme, setTheme]);

  const value = useMemo<ThemeContextValue>(
    () => ({ theme, resolvedTheme, setTheme, toggleTheme }),
    [theme, resolvedTheme, setTheme, toggleTheme],
  );

  return (
    <ThemeContext.Provider value={value}>{children}</ThemeContext.Provider>
  );
}

export function useTheme(): ThemeContextValue {
  return useContext(ThemeContext);
}
