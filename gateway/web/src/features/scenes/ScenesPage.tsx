import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useSearchParams } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import { FlaskConical, History, Layers, ShieldCheck } from "lucide-react";
import { APIError } from "@/api/client";
import { queryKeys } from "@/api/endpoints";
import type { Policy, PolicyResponse, Scene } from "@/api/types";
import { PageHeader } from "@/components/shared/PageHeader";
import { StatusBadge } from "@/components/shared/StatusBadge";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { useConsole } from "@/layout/ConsoleContext";
import { notifyError, notifySuccess } from "@/lib/notifications";
import { DEFAULT_BLOCK_MESSAGE } from "@/lib/policy";
import { PolicyHistoryTab } from "./PolicyHistoryTab";
import {
  SceneEditorTab,
  type ConflictBannerState,
} from "./SceneEditorTab";
import { SimulatorTab } from "./SimulatorTab";
import {
  buildInitialTtlMap,
  canonicalDraftSignature,
  normalizeScenesList,
  prepareScenesForSave,
} from "./sceneHelpers";

type ScenesTab = "editor" | "simulator" | "history";

const DRAFT_STORAGE_KEY = "sael-scene-draft";

function resolveTab(params: URLSearchParams): ScenesTab {
  const raw = params.get("tab");
  if (raw === "editor" || raw === "simulator" || raw === "history") return raw;
  if (params.get("sample")) return "simulator";
  return "editor";
}

function extractConflictLatest(err: APIError): Policy | null {
  if (!err.data || typeof err.data !== "object") return null;
  const latest = (err.data as { latest?: unknown }).latest;
  if (latest && typeof latest === "object" && "scenes" in latest) {
    return latest as Policy;
  }
  return null;
}

export function buildCleanPolicyForSim(
  source: PolicyResponse,
  scenes: Scene[],
  blockMessage: string,
): Policy {
  const clean: Policy = {
    enabled: Boolean(source.enabled),
    review_api_enabled: Boolean(source.review_api_enabled),
    scenes,
    preview_chars: source.preview_chars ?? null,
    retention_days: source.retention_days ?? null,
    block_message: blockMessage,
  };
  if (source.trusted_key_idle_days !== undefined) {
    clean.trusted_key_idle_days = source.trusted_key_idle_days;
  }
  return clean;
}

export default function ScenesPage() {
  const { policy, savePolicy, reloadPolicy } = useConsole();
  const queryClient = useQueryClient();
  const [searchParams, setSearchParams] = useSearchParams();

  const activeTab = resolveTab(searchParams);

  const serverScenes = useMemo(
    () => normalizeScenesList(policy.scenes || []),
    [policy.scenes],
  );
  const serverBlockMessage = policy.block_message || DEFAULT_BLOCK_MESSAGE;
  const serverTtlMap = useMemo(
    () => buildInitialTtlMap(serverScenes),
    [serverScenes],
  );
  const serverSignature = useMemo(
    () =>
      canonicalDraftSignature(serverScenes, serverBlockMessage, serverTtlMap),
    [serverScenes, serverBlockMessage, serverTtlMap],
  );

  const [draftScenes, setDraftScenes] = useState<Scene[]>(serverScenes);
  const [draftBlockMessage, setDraftBlockMessage] =
    useState<string>(serverBlockMessage);
  const [ttlDraftById, setTtlDraftById] =
    useState<Record<string, string>>(serverTtlMap);
  const [saving, setSaving] = useState(false);
  const [conflict, setConflict] = useState<ConflictBannerState | null>(null);

  const draftSignature = useMemo(
    () =>
      canonicalDraftSignature(draftScenes, draftBlockMessage, ttlDraftById),
    [draftScenes, draftBlockMessage, ttlDraftById],
  );
  const dirty = draftSignature !== serverSignature;

  // Keep a ref to dirty so background policy refetches never wipe active edits,
  // while explicit force-reload/rollback resets state deterministically.
  const dirtyRef = useRef(dirty);
  dirtyRef.current = dirty;

  const syncedUpdatedAtRef = useRef<string | undefined>(policy.updated_at);
  const forceSyncNextRef = useRef(false);

  useEffect(() => {
    if (
      forceSyncNextRef.current ||
      (!dirtyRef.current && syncedUpdatedAtRef.current !== policy.updated_at)
    ) {
      forceSyncNextRef.current = false;
      setDraftScenes(serverScenes);
      setDraftBlockMessage(serverBlockMessage);
      setTtlDraftById(serverTtlMap);
      setConflict(null);
      syncedUpdatedAtRef.current = policy.updated_at;
    }
  }, [policy.updated_at, serverScenes, serverBlockMessage, serverTtlMap]);

  // Persist draft snapshot to sessionStorage cleanly while dirty; remove when clean.
  useEffect(() => {
    if (typeof window === "undefined") return;
    try {
      if (dirty) {
        window.sessionStorage.setItem(
          DRAFT_STORAGE_KEY,
          JSON.stringify({
            scenes: draftScenes,
            block_message: draftBlockMessage,
          }),
        );
      } else {
        window.sessionStorage.removeItem(DRAFT_STORAGE_KEY);
      }
    } catch {
      // Ignore storage quota errors.
    }
  }, [dirty, draftScenes, draftBlockMessage]);

  const applyServerPolicy = useCallback((next: Policy) => {
    const normalized = normalizeScenesList(next.scenes || []);
    const nextBlock = next.block_message || DEFAULT_BLOCK_MESSAGE;
    const nextTtl = buildInitialTtlMap(normalized);
    setDraftScenes(normalized);
    setDraftBlockMessage(nextBlock);
    setTtlDraftById(nextTtl);
    setConflict(null);
    syncedUpdatedAtRef.current = next.updated_at;
    try {
      window.sessionStorage.removeItem(DRAFT_STORAGE_KEY);
    } catch {
      // Ignore storage restriction errors.
    }
  }, []);

  function handleTabChange(nextTab: string) {
    if (nextTab !== "editor" && nextTab !== "simulator" && nextTab !== "history") {
      return;
    }
    const next = new URLSearchParams(searchParams);
    next.set("tab", nextTab);
    setSearchParams(next, { replace: true });
  }

  async function handleSave() {
    setSaving(true);
    setConflict(null);
    try {
      const prepared = prepareScenesForSave(draftScenes, ttlDraftById);
      const updated = await savePolicy({
        scenes: prepared,
        block_message: draftBlockMessage.trim() || DEFAULT_BLOCK_MESSAGE,
        expected_updated_at: policy.updated_at,
      });
      applyServerPolicy(updated);
      await queryClient.invalidateQueries({
        queryKey: queryKeys.policyChanges,
      });
      notifySuccess("策略场景与拦截提示已保存并生效");
    } catch (err) {
      if (err instanceof APIError && err.status === 409) {
        const latest = extractConflictLatest(err);
        setConflict({
          message: err.message,
          latest,
        });
        return;
      }
      notifyError(err);
    } finally {
      setSaving(false);
    }
  }

  function handleReset() {
    applyServerPolicy(policy);
    notifySuccess("已放弃未保存更改并恢复至线上策略");
  }

  function handleImportDraft(imported: {
    scenes: Scene[];
    blockMessage?: string;
  }) {
    const normalized = normalizeScenesList(imported.scenes);
    setDraftScenes(normalized);
    setTtlDraftById(buildInitialTtlMap(normalized));
    if (imported.blockMessage !== undefined) {
      setDraftBlockMessage(imported.blockMessage);
    }
    setConflict(null);
  }

  /**
   * CRITICAL FIX for the old `if (!dirty)` reload bug:
   * Explicitly syncs both React Query policy cache AND local draft state,
   * clearing `dirty` and dismissing the 409 conflict banner immediately!
   */
  async function handleForceReloadLatest() {
    forceSyncNextRef.current = true;
    try {
      if (conflict?.latest) {
        const merged = {
          ...conflict.latest,
          questions: policy.questions,
        };
        queryClient.setQueryData(queryKeys.policy, merged);
        applyServerPolicy(conflict.latest);
      }
      await reloadPolicy();
      const refreshed = queryClient.getQueryData<Policy>(queryKeys.policy);
      if (refreshed) {
        applyServerPolicy(refreshed);
      } else if (!conflict?.latest) {
        applyServerPolicy(policy);
      }
      notifySuccess("已强制载入线上最新策略并清空冲突草稿");
    } catch (err) {
      forceSyncNextRef.current = false;
      notifyError(err);
    }
  }

  async function handlePolicyRolledBack(restored: Policy) {
    queryClient.setQueryData(queryKeys.policy, {
      ...restored,
      questions: policy.questions,
    });
    applyServerPolicy(restored);
    await reloadPolicy();
  }

  const draftPolicyForSim = useMemo<Policy>(
    () =>
      buildCleanPolicyForSim(
        policy,
        prepareScenesForSave(draftScenes, ttlDraftById),
        draftBlockMessage.trim() || DEFAULT_BLOCK_MESSAGE,
      ),
    [policy, draftScenes, ttlDraftById, draftBlockMessage],
  );

  const onlinePolicyForSim = useMemo<Policy>(
    () => buildCleanPolicyForSim(policy, serverScenes, serverBlockMessage),
    [policy, serverScenes, serverBlockMessage],
  );

  const activeSceneCount = draftScenes.filter((s) => s.enabled !== false).length;

  return (
    <div className="space-y-5">
      <PageHeader
        icon={<ShieldCheck className="size-5" />}
        title="策略与仿真"
        badge={
          <div className="flex flex-wrap items-center gap-2">
            {!policy.enabled && (
              <StatusBadge tone="warn" dot>
                全局审核已关闭
              </StatusBadge>
            )}
            <StatusBadge tone="teal" dot={false}>
              {activeSceneCount} / {draftScenes.length} 场景启用
            </StatusBadge>
            {dirty && (
              <StatusBadge tone="warn" dot pulse>
                草稿未保存
              </StatusBadge>
            )}
          </div>
        }
      />

      <Tabs value={activeTab} onValueChange={handleTabChange}>
        <TabsList className="w-full justify-start sm:w-fit">
          <TabsTrigger value="editor" className="gap-1.5">
            <Layers className="size-3.5" />
            <span>场景编排</span>
            {dirty && (
              <span
                aria-label="有未保存改动"
                className="size-1.5 rounded-full bg-amber-500"
              />
            )}
          </TabsTrigger>
          <TabsTrigger value="simulator" className="gap-1.5">
            <FlaskConical className="size-3.5" />
            <span>策略仿真</span>
          </TabsTrigger>
          <TabsTrigger value="history" className="gap-1.5">
            <History className="size-3.5" />
            <span>变更历史</span>
          </TabsTrigger>
        </TabsList>

        <TabsContent value="editor" className="mt-4">
          <SceneEditorTab
            scenes={draftScenes}
            blockMessage={draftBlockMessage}
            ttlDraftById={ttlDraftById}
            policyEnabled={policy.enabled}
            questions={policy.questions || []}
            dirty={dirty}
            saving={saving}
            conflict={conflict}
            onChangeScenes={setDraftScenes}
            onChangeBlockMessage={setDraftBlockMessage}
            onChangeTtlDraft={(id, raw) =>
              setTtlDraftById((prev) => ({ ...prev, [id]: raw }))
            }
            onImportDraft={handleImportDraft}
            onSave={handleSave}
            onReset={handleReset}
            onForceReloadLatest={handleForceReloadLatest}
            onDismissConflict={() => setConflict(null)}
          />
        </TabsContent>

        <TabsContent value="simulator" className="mt-4">
          <SimulatorTab
            draftPolicy={draftPolicyForSim}
            onlinePolicy={onlinePolicyForSim}
            hasDraftDiff={dirty}
          />
        </TabsContent>

        <TabsContent value="history" className="mt-4">
          <PolicyHistoryTab onPolicyRolledBack={handlePolicyRolledBack} />
        </TabsContent>
      </Tabs>
    </div>
  );
}
