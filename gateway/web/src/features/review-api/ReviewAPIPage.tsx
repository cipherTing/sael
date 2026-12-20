import { useCallback, useState } from "react";
import { useSearchParams } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import {
  BarChart3,
  BookOpen,
  KeyRound,
  ShieldAlert,
} from "lucide-react";
import { APIError } from "@/api/client";
import type { ReviewAPIKey } from "@/api/types";
import { Button } from "@/components/ui/button";
import { Switch } from "@/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { CopyButton } from "@/components/shared/CopyButton";
import { PageHeader } from "@/components/shared/PageHeader";
import { StatusBadge } from "@/components/shared/StatusBadge";
import { useConsole } from "@/layout/ConsoleContext";
import { notifyError, notifySuccess } from "@/lib/notifications";
import { ReviewAPIDocsTab } from "./ReviewAPIDocsTab";
import { ReviewAPIKeysTab } from "./ReviewAPIKeysTab";
import { ReviewAPIStatsTab } from "./ReviewAPIStatsTab";

type ReviewAPITab = "stats" | "keys" | "docs";

function parseTab(raw: string | null): ReviewAPITab {
  if (raw === "keys" || raw === "docs") return raw;
  return "stats";
}

export function ReviewAPIPage() {
  const { policy, savePolicy, reloadPolicy } = useConsole();
  const queryClient = useQueryClient();
  const [searchParams, setSearchParams] = useSearchParams();

  const [toggling, setToggling] = useState(false);
  const [disableConfirmOpen, setDisableConfirmOpen] = useState(false);

  // Kept in parent page state ABOVE Tabs so tab switches never wipe the one-time secret.
  const [mintedKey, setMintedKey] = useState<ReviewAPIKey | null>(null);

  const enabled = Boolean(policy.review_api_enabled);
  const activeTab = parseTab(searchParams.get("tab"));

  const applyMasterToggle = useCallback(
    async (nextEnabled: boolean) => {
      setToggling(true);
      try {
        await savePolicy({
          review_api_enabled: nextEnabled,
          expected_updated_at: policy.updated_at,
        });
        await queryClient.invalidateQueries({
          queryKey: ["review-api-overview"],
        });
        notifySuccess(nextEnabled ? "已启用审核 API" : "已停用审核 API");
      } catch (error) {
        if (error instanceof APIError && error.status === 409) {
          await reloadPolicy().catch(() => {});
          notifyError(
            new Error(
              error.message ||
                "策略已被其他管理员修改，已自动同步最新配置，请确认后重试。",
            ),
          );
        } else {
          notifyError(error);
        }
      } finally {
        setToggling(false);
      }
    },
    [policy.updated_at, queryClient, reloadPolicy, savePolicy],
  );

  function handleMasterSwitchChange(next: boolean) {
    if (toggling) return;
    if (!next) {
      setDisableConfirmOpen(true);
      return;
    }
    void applyMasterToggle(true);
  }

  function handleTabChange(nextTab: string) {
    const resolved = parseTab(nextTab);
    const nextParams = new URLSearchParams(searchParams);
    nextParams.set("tab", resolved);
    setSearchParams(nextParams, { replace: true });
  }

  return (
    <div className="space-y-6">
      <PageHeader
        icon={<KeyRound className="size-4.5" />}
        title="审核 API"
        actions={
          <div className="sael-card inline-flex items-center gap-3 rounded-xl px-3.5 py-2">
            <label
              htmlFor="review-api-master-switch"
              className="cursor-pointer text-xs font-medium text-foreground select-none"
            >
              审核 API 总开关
            </label>
            <Switch
              id="review-api-master-switch"
              aria-label="审核 API 总开关"
              checked={enabled}
              disabled={toggling}
              onCheckedChange={handleMasterSwitchChange}
            />
          </div>
        }
      />

      {/* Persistent one-time secret banner ABOVE Tabs so switching tabs never loses the secret */}
      {mintedKey?.secret && (
        <section
          role="region"
          aria-label="新创建的审核 API 密钥"
          className="rounded-2xl border border-amber-500/40 bg-amber-500/[0.08] p-4 shadow-xs sm:p-5 dark:border-amber-400/35 dark:bg-amber-400/[0.09]"
        >
          <div className="flex flex-col gap-4 lg:flex-row lg:items-start lg:justify-between">
            <div className="flex min-w-0 items-start gap-3">
              <span className="mt-0.5 inline-flex size-9 shrink-0 items-center justify-center rounded-xl bg-amber-500/15 text-amber-700 ring-1 ring-amber-500/30 dark:text-amber-300 dark:ring-amber-400/30">
                <ShieldAlert className="size-4.5" />
              </span>
              <div className="min-w-0 space-y-1">
                <div className="flex flex-wrap items-center gap-2">
                  <h2 className="text-sm font-semibold text-foreground">
                    新密钥已创建：{mintedKey.name}
                  </h2>
                  <StatusBadge tone="warn" dot={false} size="xs">
                    明文仅展示一次
                  </StatusBadge>
                </div>
                <p className="text-xs leading-relaxed text-muted-foreground">
                  请立即复制并安全保存下方完整密钥。切换「监控统计」「密钥管理」「接入文档」标签页期间此提示会持续保留，点击关闭后将无法再次查看明文。
                </p>
                {mintedKey.note && (
                  <p className="text-xs text-muted-foreground">
                    备注：{mintedKey.note}
                  </p>
                )}
              </div>
            </div>

            <div className="flex shrink-0 flex-wrap items-center gap-2">
              <CopyButton
                value={mintedKey.secret}
                text="复制完整密钥"
                variant="outline"
                size="sm"
              />
              <Button
                type="button"
                variant="secondary"
                size="sm"
                onClick={() => setMintedKey(null)}
              >
                我已安全复制并关闭
              </Button>
            </div>
          </div>

          <div className="mt-3.5 rounded-xl border border-border bg-card/95 px-3.5 py-2.5">
            <code className="block font-mono text-xs break-all text-foreground select-all sm:text-sm">
              {mintedKey.secret}
            </code>
          </div>
        </section>
      )}

      {/* Single-level URL-synced Tabs */}
      <Tabs
        value={activeTab}
        onValueChange={handleTabChange}
        className="space-y-5"
      >
        <TabsList>
          <TabsTrigger value="stats">
            <BarChart3 className="size-4" />
            <span>监控统计</span>
          </TabsTrigger>
          <TabsTrigger value="keys">
            <KeyRound className="size-4" />
            <span>密钥管理</span>
          </TabsTrigger>
          <TabsTrigger value="docs">
            <BookOpen className="size-4" />
            <span>接入文档</span>
          </TabsTrigger>
        </TabsList>

        <TabsContent value="stats">
          <ReviewAPIStatsTab
            enabled={enabled}
            enabling={toggling}
            onEnable={() => void applyMasterToggle(true)}
          />
        </TabsContent>

        <TabsContent value="keys">
          <ReviewAPIKeysTab
            onKeyCreated={(created) => {
              if (created.secret) {
                setMintedKey(created);
              }
            }}
          />
        </TabsContent>

        <TabsContent value="docs">
          <ReviewAPIDocsTab />
        </TabsContent>
      </Tabs>

      {/* Guarded disable confirmation dialog */}
      <ConfirmDialog
        open={disableConfirmOpen}
        onOpenChange={setDisableConfirmOpen}
        tone="warn"
        title="停用审核 API？"
        description={
          <div className="space-y-2">
            <p>
              停用后，所有发往{" "}
              <code className="rounded bg-well px-1.5 py-0.5 font-mono text-xs text-foreground">
                POST /v1/moderations
              </code>{" "}
              的请求将立即返回 404（
              <code className="font-mono text-xs text-foreground">
                review_api_disabled
              </code>
              ）。
            </p>
            <p>已有密钥和历史统计会被保留，重新启用开关后即可恢复调用。</p>
          </div>
        }
        confirmLabel="确认停用"
        loading={toggling}
        onConfirm={() => applyMasterToggle(false)}
      />
    </div>
  );
}

export default ReviewAPIPage;
