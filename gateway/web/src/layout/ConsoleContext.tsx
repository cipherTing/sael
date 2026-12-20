import { createContext, useContext } from "react";
import type { PolicyPatch, PolicyResponse, RuntimeStatus } from "@/api/types";

export type ConsoleContextValue = {
  /** Active gateway policy + available classifier questions. */
  policy: PolicyResponse;
  /** Latest runtime health snapshot (dependencies, guardrails, health_score, active_session_blocks). */
  runtime: RuntimeStatus | undefined;
  /** Patch gateway policy and sync shared TanStack Query caches. */
  savePolicy: (patch: PolicyPatch) => Promise<PolicyResponse>;
  /** Refetch gateway policy from server. */
  reloadPolicy: () => Promise<void>;
  /** Refetch runtime health snapshot from server. */
  reloadRuntime: () => Promise<void>;
};

export const ConsoleContext = createContext<ConsoleContextValue | null>(null);

export function useConsole(): ConsoleContextValue {
  const ctx = useContext(ConsoleContext);
  if (!ctx) {
    throw new Error("useConsole must be used inside ConsoleContext.Provider");
  }
  return ctx;
}
