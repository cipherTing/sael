import { useSearchParams } from "react-router";
import {
  BellRing,
  Cpu,
  Database,
  HardDrive,
  History,
  Server,
  Settings2,
  type LucideIcon,
} from "lucide-react";
import type { PolicyResponse, RuntimeStatus } from "@/api/types";
import { PageHeader, type StatusTone } from "@/components/shared";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { useConsole } from "@/layout/ConsoleContext";
import { cn } from "@/lib/utils";
import { AlertsSection } from "./AlertsSection";
import { AuditAndSessionsSection } from "./AuditAndSessionsSection";
import { CacheSection } from "./CacheSection";
import { ClassifierSection } from "./ClassifierSection";
import { StorageSection } from "./StorageSection";
import { UpstreamSection } from "./UpstreamSection";

export type SettingsSectionId =
  | "upstream"
  | "classifier"
  | "cache"
  | "storage"
  | "alerts"
  | "audit";

type SettingsSectionMeta = {
  id: SettingsSectionId;
  label: string;
  icon: LucideIcon;
};

const SETTINGS_SECTIONS: readonly SettingsSectionMeta[] = [
  { id: "upstream", label: "上游与接入", icon: Server },
  { id: "classifier", label: "分类器诊断", icon: Cpu },
  { id: "cache", label: "审核缓存", icon: Database },
  { id: "storage", label: "数据与开关", icon: HardDrive },
  { id: "alerts", label: "监控与告警", icon: BellRing },
  { id: "audit", label: "审计与会话", icon: History },
] as const;

const VALID_SECTIONS = new Set<string>(SETTINGS_SECTIONS.map((s) => s.id));

function resolveSection(raw: string | null): SettingsSectionId {
  if (raw && VALID_SECTIONS.has(raw)) return raw as SettingsSectionId;
  return "upstream";
}

function getSectionStatusDot(
  id: SettingsSectionId,
  runtime: RuntimeStatus | undefined,
  policy: PolicyResponse,
): { tone: StatusTone; pulse?: boolean; title: string } | null {
  switch (id) {
    case "upstream": {
      const st = runtime?.dependencies?.upstream?.status;
      if (st === "ok") return { tone: "ok", title: "上游探活正常" };
      if (st === "error") return { tone: "danger", pulse: true, title: "上游探活异常" };
      return { tone: "muted", title: "上游尚未探活" };
    }
    case "classifier": {
      const st = runtime?.classifier ?? runtime?.dependencies?.classifier?.status;
      if (st === "ok") return { tone: "ok", title: "分类器运行正常" };
      if (st === "error") return { tone: "danger", pulse: true, title: "分类器调用异常" };
      if (st === "degraded" || st === "unconfigured") {
        return { tone: "warn", title: "分类器未就绪或降级" };
      }
      return { tone: "muted", title: "分类器待检测" };
    }
    case "cache": {
      const st = runtime?.dependencies?.review_cache?.status;
      if (st === "ok") return { tone: "ok", title: "审核缓存可用" };
      if (st === "error") return { tone: "danger", pulse: true, title: "审核缓存异常" };
      if (st === "disabled") return { tone: "muted", title: "审核缓存未启用" };
      return null;
    }
    case "storage": {
      return policy.enabled
        ? { tone: "ok", title: "全局安全审核已开启" }
        : { tone: "warn", title: "全局安全审核已关闭" };
    }
    default:
      return null;
  }
}

const dotColorClasses: Record<StatusTone, string> = {
  ok: "bg-emerald-500 dark:bg-emerald-400",
  warn: "bg-amber-500 dark:bg-amber-400",
  danger: "bg-rose-500 dark:bg-rose-400",
  info: "bg-sky-500 dark:bg-sky-400",
  muted: "bg-slate-400 dark:bg-slate-500",
  teal: "bg-teal-500 dark:bg-teal-400",
  blue: "bg-blue-500 dark:bg-blue-400",
};

function StatusDot({
  tone,
  pulse = false,
  title,
}: {
  tone: StatusTone;
  pulse?: boolean;
  title: string;
}) {
  return (
    <span
      title={title}
      aria-label={title}
      className="relative flex size-2 shrink-0"
    >
      {pulse && (
        <span
          className={cn(
            "sael-pulse-ring absolute inline-flex size-full rounded-full",
            dotColorClasses[tone],
          )}
        />
      )}
      <span
        className={cn(
          "relative inline-flex size-2 rounded-full",
          dotColorClasses[tone],
        )}
      />
    </span>
  );
}

export function SettingsPage() {
  const [searchParams, setSearchParams] = useSearchParams();
  const { policy, runtime } = useConsole();

  const activeSection = resolveSection(searchParams.get("section"));

  function selectSection(next: SettingsSectionId) {
    setSearchParams(
      (prev) => {
        const updated = new URLSearchParams(prev);
        updated.set("section", next);
        return updated;
      },
      { replace: false },
    );
  }

  function getSectionDot(id: SettingsSectionId) {
    return getSectionStatusDot(id, runtime, policy);
  }

  return (
    <div className="space-y-5">
      <PageHeader
        title="系统管理"
        icon={<Settings2 className="size-4.5" />}
      />

      <Tabs
        value={activeSection}
        onValueChange={(value) => selectSection(resolveSection(value))}
        className="space-y-5"
      >
        <TabsList
          aria-label="系统管理分组"
          className="w-full max-w-full justify-start overflow-x-auto sm:w-fit"
        >
          {SETTINGS_SECTIONS.map((item) => {
            const Icon = item.icon;
            const statusDot = getSectionDot(item.id);
            return (
              <TabsTrigger key={item.id} value={item.id} className="shrink-0 gap-2 px-3.5">
                <Icon className="size-4" />
                <span>{item.label}</span>
                {statusDot && (
                  <StatusDot
                    tone={statusDot.tone}
                    pulse={statusDot.pulse}
                    title={statusDot.title}
                  />
                )}
              </TabsTrigger>
            );
          })}
        </TabsList>

        <TabsContent value={activeSection} className="mt-0">
          {activeSection === "upstream" && <UpstreamSection />}
          {activeSection === "classifier" && <ClassifierSection />}
          {activeSection === "cache" && <CacheSection />}
          {activeSection === "storage" && <StorageSection />}
          {activeSection === "alerts" && <AlertsSection />}
          {activeSection === "audit" && <AuditAndSessionsSection />}
        </TabsContent>
      </Tabs>
    </div>
  );
}

export default SettingsPage;
