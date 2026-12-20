import { useCallback, useEffect, useRef, useState } from "react";

export type RefreshInterval = 0 | 10 | 30 | 60;

export const REFRESH_INTERVAL_OPTIONS: {
  value: RefreshInterval;
  label: string;
}[] = [
  { value: 0, label: "关闭自动刷新" },
  { value: 10, label: "每 10 秒" },
  { value: 30, label: "每 30 秒" },
  { value: 60, label: "每 60 秒" },
];

export type UseAutoRefreshOptions = {
  /** Callback invoked when auto-refresh triggers or triggerNow() is called. */
  onRefresh: () => void | Promise<unknown>;
  /** Initial refresh interval in seconds (0 = manual only). Default: 30. */
  intervalSec?: RefreshInterval;
  /** Disable polling altogether (e.g. when a feature toggle is off). Default: true. */
  enabled?: boolean;
  /** Optional localStorage key to persist the user's interval preference. */
  storageKey?: string;
};

export type UseAutoRefreshResult = {
  intervalSec: RefreshInterval;
  setIntervalSec: (sec: RefreshInterval) => void;
  countdown: number;
  paused: boolean;
  setPaused: (paused: boolean) => void;
  togglePaused: () => void;
  isRefreshing: boolean;
  lastUpdated: Date | null;
  triggerNow: () => Promise<void>;
};

function isValidInterval(val: number): val is RefreshInterval {
  return val === 0 || val === 10 || val === 30 || val === 60;
}

function readStoredInterval(
  storageKey: string | undefined,
  fallback: RefreshInterval,
): RefreshInterval {
  if (!storageKey || typeof window === "undefined") return fallback;
  try {
    const raw = Number(window.localStorage.getItem(storageKey));
    if (isValidInterval(raw)) return raw;
  } catch {
    // Ignore storage errors.
  }
  return fallback;
}

function hasOpenModal(): boolean {
  if (typeof document === "undefined") return false;
  return Boolean(
    document.querySelector(
      '[role="dialog"][data-state="open"], [role="alertdialog"][data-state="open"], [aria-modal="true"]',
    ),
  );
}

export function useAutoRefresh({
  onRefresh,
  intervalSec: initialInterval = 30,
  enabled = true,
  storageKey,
}: UseAutoRefreshOptions): UseAutoRefreshResult {
  const [intervalSec, setIntervalState] = useState<RefreshInterval>(() =>
    readStoredInterval(storageKey, initialInterval),
  );
  const [paused, setPaused] = useState(false);
  const [countdown, setCountdown] = useState<number>(intervalSec);
  const [isRefreshing, setIsRefreshing] = useState(false);
  const [lastUpdated, setLastUpdated] = useState<Date | null>(() => new Date());

  const onRefreshRef = useRef(onRefresh);
  onRefreshRef.current = onRefresh;

  const refreshingRef = useRef(false);

  const setIntervalSec = useCallback(
    (next: RefreshInterval) => {
      setIntervalState(next);
      setCountdown(next);
      if (storageKey && typeof window !== "undefined") {
        try {
          window.localStorage.setItem(storageKey, String(next));
        } catch {
          // Ignore storage errors.
        }
      }
    },
    [storageKey],
  );

  const triggerNow = useCallback(async () => {
    if (refreshingRef.current) return;
    refreshingRef.current = true;
    setIsRefreshing(true);
    try {
      await onRefreshRef.current();
      setLastUpdated(new Date());
    } finally {
      refreshingRef.current = false;
      setIsRefreshing(false);
      setCountdown(intervalSec);
    }
  }, [intervalSec]);

  useEffect(() => {
    setCountdown(intervalSec);
  }, [intervalSec]);

  useEffect(() => {
    if (!enabled || intervalSec === 0 || paused) return;

    const tick = () => {
      if (typeof document !== "undefined") {
        if (document.visibilityState === "hidden") return;
        if (hasOpenModal()) return;
      }
      if (refreshingRef.current) return;

      setCountdown((prev) => {
        if (prev <= 1) {
          void triggerNow();
          return intervalSec;
        }
        return prev - 1;
      });
    };

    const timer = window.setInterval(tick, 1000);
    return () => window.clearInterval(timer);
  }, [enabled, intervalSec, paused, triggerNow]);

  const togglePaused = useCallback(() => {
    setPaused((prev) => !prev);
  }, []);

  return {
    intervalSec,
    setIntervalSec,
    countdown,
    paused,
    setPaused,
    togglePaused,
    isRefreshing,
    lastUpdated,
    triggerNow,
  };
}
