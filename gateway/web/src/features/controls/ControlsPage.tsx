import { useCallback, useState } from "react";
import { useSearchParams } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import { KeyRound, ShieldAlert, Snowflake } from "lucide-react";
import { queryKeys } from "@/api/endpoints";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { PageHeader, RefreshControl } from "@/components/shared";
import { useConsole } from "@/layout/ConsoleContext";
import { formatCount } from "@/lib/format";
import { useAutoRefresh } from "@/lib/useAutoRefresh";
import { SessionBlocksPanel } from "./SessionBlocksPanel";
import { TrustedKeysPanel } from "./TrustedKeysPanel";

type ControlsTab = "sessions" | "keys";

export default function ControlsPage() {
  const queryClient = useQueryClient();
  const { runtime, reloadRuntime } = useConsole();
  const [searchParams, setSearchParams] = useSearchParams();

  const rawTab = searchParams.get("tab");
  const activeTab: ControlsTab = rawTab === "keys" ? "keys" : "sessions";

  const [sessionTotal, setSessionTotal] = useState<number | null>(null);
  const [keysTotal, setKeysTotal] = useState<number | null>(null);

  const displayedSessions = sessionTotal ?? runtime?.active_session_blocks ?? 0;

  const handleRefresh = useCallback(async () => {
    const tasks: Promise<unknown>[] = [reloadRuntime()];
    if (activeTab === "sessions") {
      tasks.push(
        queryClient.refetchQueries({ queryKey: queryKeys.sessionBlocks }),
      );
    } else {
      tasks.push(queryClient.refetchQueries({ queryKey: ["trusted-keys"] }));
    }
    await Promise.allSettled(tasks);
  }, [activeTab, queryClient, reloadRuntime]);

  const refresh = useAutoRefresh({
    onRefresh: handleRefresh,
    intervalSec: 30,
    storageKey: "sael-controls-refresh-sec",
  });

  function handleTabChange(next: string) {
    const tab: ControlsTab = next === "keys" ? "keys" : "sessions";
    setSearchParams(
      (prev) => {
        const updated = new URLSearchParams(prev);
        updated.set("tab", tab);
        return updated;
      },
      { replace: true },
    );
  }

  return (
    <div className="space-y-5">
      <PageHeader
        title="实时风控"
        icon={<ShieldAlert className="size-4.5" />}
        actions={<RefreshControl refresh={refresh} />}
      />

      <Tabs
        value={activeTab}
        onValueChange={handleTabChange}
        className="space-y-4"
      >
        <TabsList>
          <TabsTrigger value="sessions" className="gap-2 px-4">
            <Snowflake className="size-4 text-rose-500" />
            <span>会话冻结管理</span>
            <span
              className={
                displayedSessions > 0
                  ? "rounded-full bg-rose-500/15 px-1.5 py-0.5 text-[11px] font-semibold tabular-nums text-rose-600 dark:text-rose-300"
                  : "rounded-full bg-secondary px-1.5 py-0.5 text-[11px] tabular-nums text-muted-foreground"
              }
            >
              {formatCount(displayedSessions)}
            </span>
          </TabsTrigger>
          <TabsTrigger value="keys" className="gap-2 px-4">
            <KeyRound className="size-4 text-teal-500" />
            <span>可信凭证</span>
            {keysTotal !== null && (
              <span className="rounded-full bg-secondary px-1.5 py-0.5 text-[11px] tabular-nums text-muted-foreground">
                {formatCount(keysTotal)}
              </span>
            )}
          </TabsTrigger>
        </TabsList>

        <TabsContent value="sessions">
          <SessionBlocksPanel onTotalChange={setSessionTotal} />
        </TabsContent>

        <TabsContent value="keys">
          <TrustedKeysPanel onTotalChange={setKeysTotal} />
        </TabsContent>
      </Tabs>
    </div>
  );
}
