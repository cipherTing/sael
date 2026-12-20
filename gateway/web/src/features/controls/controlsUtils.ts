import type { SessionBlock } from "@/api/types";
import type { StatusTone } from "@/components/shared/StatusBadge";

export type SessionScopeKind = "explicit" | "history";

export function classifySessionScope(scope?: string): SessionScopeKind {
  const s = (scope || "").toLowerCase();
  return s.includes("explicit") || s === "conversation" || s === "session"
    ? "explicit"
    : "history";
}

export function sessionScopeLabel(scope?: string): string {
  return classifySessionScope(scope) === "explicit" ? "显式会话" : "历史指纹";
}

export function computeRemainingTTL(
  block: SessionBlock,
  fetchedAtMs: number,
  nowMs: number,
): number {
  if (block.expires_at) {
    const expiresMs = Date.parse(block.expires_at);
    if (Number.isFinite(expiresMs)) {
      return Math.max(0, Math.ceil((expiresMs - nowMs) / 1000));
    }
  }
  const elapsedSec = Math.max(0, (nowMs - fetchedAtMs) / 1000);
  return Math.max(0, Math.ceil(block.ttl_remaining_seconds - elapsedSec));
}

export type ExpiryEtaInfo = {
  label: string;
  tone: StatusTone;
  daysLeft: number | null;
};

export function computeTrustedKeyExpiryEta(
  lastSeenAt: string | undefined,
  idleDays: number | undefined,
  nowMs = Date.now(),
): ExpiryEtaInfo {
  const days = idleDays && idleDays > 0 ? idleDays : 30;
  if (!lastSeenAt) {
    return { label: `闲置 ${days} 天后过期`, tone: "muted", daysLeft: null };
  }
  const lastMs = Date.parse(lastSeenAt);
  if (!Number.isFinite(lastMs)) {
    return { label: `闲置 ${days} 天后过期`, tone: "muted", daysLeft: null };
  }
  const expireMs = lastMs + days * 86_400_000;
  const diffMs = expireMs - nowMs;
  if (diffMs <= 0) {
    return { label: "待清理过期", tone: "danger", daysLeft: 0 };
  }
  const daysLeft = Math.ceil(diffMs / 86_400_000);
  if (daysLeft <= 3) {
    return {
      label: `${daysLeft} 天后过期`,
      tone: "warn",
      daysLeft,
    };
  }
  return {
    label: `约 ${daysLeft} 天后过期`,
    tone: "muted",
    daysLeft,
  };
}

export function sampleRateMeta(rate: number): {
  label: string;
  tone: StatusTone;
} {
  if (rate <= 0) {
    return { label: "免审 (0%)", tone: "danger" };
  }
  if (rate < 100) {
    return { label: `抽样 (${rate}%)`, tone: "blue" };
  }
  return { label: "全审 (100%)", tone: "ok" };
}

export function buildSessionBlockEventsLink(block: SessionBlock): string {
  if (block.session_id) {
    return `/events?session_id=${encodeURIComponent(block.session_id)}`;
  }
  if (block.credential_id) {
    return `/events?credential_id=${encodeURIComponent(block.credential_id)}`;
  }
  if (block.scene_id) {
    return `/events?kind=hit&scene=${encodeURIComponent(block.scene_id)}`;
  }
  return "/events?kind=hit";
}
