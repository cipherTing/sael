import { useMemo, useState } from "react";
import {
  DndContext,
  KeyboardSensor,
  PointerSensor,
  closestCenter,
  useSensor,
  useSensors,
  type DragEndEvent,
} from "@dnd-kit/core";
import {
  SortableContext,
  arrayMove,
  sortableKeyboardCoordinates,
  verticalListSortingStrategy,
} from "@dnd-kit/sortable";
import { useQuery } from "@tanstack/react-query";
import {
  AlertOctagon,
  AlertTriangle,
  BarChart3,
  ChevronDown,
  ChevronsDownUp,
  ChevronsUpDown,
  Download,
  MessageSquareWarning,
  MoreHorizontal,
  Plus,
  RefreshCw,
  RotateCcw,
  Upload,
} from "lucide-react";
import { getObservedModels, queryKeys } from "@/api/endpoints";
import type { Policy, Question, Scene } from "@/api/types";
import { EmptyState } from "@/components/shared/EmptyState";
import { FormNavigationGuard } from "@/components/shared/FormNavigationGuard";
import { StatusBadge } from "@/components/shared/StatusBadge";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Textarea } from "@/components/ui/textarea";
import { formatTime } from "@/lib/format";
import { notifySuccess } from "@/lib/notifications";
import {
  BLOCK_MESSAGE_VARIABLES,
  DEFAULT_BLOCK_MESSAGE,
  renderBlockMessagePreview,
} from "@/lib/policy";
import {
  PolicyImportExportDialog,
  exportPolicyDraftAsJSON,
} from "./PolicyImportExportDialog";
import { SceneAnalysisDrawer } from "./SceneAnalysisDrawer";
import { SceneCard } from "./SceneCard";
import {
  SCENE_TEMPLATES,
  createBlankScene,
  createSceneFromTemplate,
  duplicateScene,
  initialTtlMinutesString,
  validateDraftPolicy,
} from "./sceneHelpers";

export type ConflictBannerState = {
  message: string;
  latest: Policy | null;
};

export type SceneEditorTabProps = {
  scenes: Scene[];
  blockMessage: string;
  ttlDraftById: Record<string, string>;
  policyEnabled: boolean;
  questions: Question[];
  dirty: boolean;
  saving: boolean;
  conflict: ConflictBannerState | null;
  onChangeScenes: (next: Scene[]) => void;
  onChangeBlockMessage: (next: string) => void;
  onChangeTtlDraft: (sceneId: string, raw: string) => void;
  onImportDraft?: (imported: { scenes: Scene[]; blockMessage?: string }) => void;
  onSave: () => Promise<void>;
  onReset: () => void;
  onForceReloadLatest: () => Promise<void>;
  onDismissConflict: () => void;
};

export function SceneEditorTab({
  scenes,
  blockMessage,
  ttlDraftById,
  policyEnabled,
  questions,
  dirty,
  saving,
  conflict,
  onChangeScenes,
  onChangeBlockMessage,
  onChangeTtlDraft,
  onImportDraft,
  onSave,
  onReset,
  onForceReloadLatest,
  onDismissConflict,
}: SceneEditorTabProps) {
  const [expandedIds, setExpandedIds] = useState<Set<string>>(() => new Set());
  const [analysisOpen, setAnalysisOpen] = useState(false);
  const [analysisSceneId, setAnalysisSceneId] = useState<string | null>(null);
  const [importDialogOpen, setImportDialogOpen] = useState(false);
  const [reloadingLatest, setReloadingLatest] = useState(false);

  const modelsQuery = useQuery({
    queryKey: queryKeys.models,
    queryFn: ({ signal }) => getObservedModels({ signal }),
    staleTime: 60_000,
  });

  const observedModels = modelsQuery.data?.models ?? [];

  const configuredModels = useMemo(() => {
    const set = new Set<string>();
    for (const s of scenes) {
      for (const m of s.models || []) {
        if (m) set.add(m);
      }
    }
    return Array.from(set);
  }, [scenes]);

  const validation = useMemo(
    () =>
      validateDraftPolicy({
        scenes,
        blockMessage,
        ttlDraftById,
        policyEnabled,
        questions,
      }),
    [scenes, blockMessage, ttlDraftById, policyEnabled, questions],
  );

  const sensors = useSensors(
    useSensor(PointerSensor, { activationConstraint: { distance: 6 } }),
    useSensor(KeyboardSensor, {
      coordinateGetter: sortableKeyboardCoordinates,
    }),
  );

  function handleDragEnd(event: DragEndEvent) {
    const { active, over } = event;
    if (!over || active.id === over.id) return;
    const oldIndex = scenes.findIndex((s) => s.id === String(active.id));
    const newIndex = scenes.findIndex((s) => s.id === String(over.id));
    if (oldIndex < 0 || newIndex < 0) return;
    onChangeScenes(arrayMove(scenes, oldIndex, newIndex));
  }

  function handleAddScene(nextScene: Scene) {
    onChangeScenes([...scenes, nextScene]);
    onChangeTtlDraft(nextScene.id, initialTtlMinutesString(nextScene));
    setExpandedIds((prev) => new Set([...prev, nextScene.id]));
  }

  function handleMove(index: number, direction: -1 | 1) {
    const target = index + direction;
    if (target < 0 || target >= scenes.length) return;
    onChangeScenes(arrayMove(scenes, index, target));
  }

  function handleDuplicate(index: number) {
    const copy = duplicateScene(scenes[index], scenes);
    const next = [...scenes];
    next.splice(index + 1, 0, copy);
    onChangeScenes(next);
    onChangeTtlDraft(copy.id, initialTtlMinutesString(copy));
    setExpandedIds((prev) => new Set([...prev, copy.id]));
  }

  function handleDelete(id: string) {
    onChangeScenes(scenes.filter((s) => s.id !== id));
    setExpandedIds((prev) => {
      const next = new Set(prev);
      next.delete(id);
      return next;
    });
  }

  function toggleExpand(id: string) {
    setExpandedIds((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  }

  const allExpanded =
    scenes.length > 0 && scenes.every((s) => expandedIds.has(s.id));

  function toggleAllExpanded() {
    if (allExpanded) {
      setExpandedIds(new Set());
    } else {
      setExpandedIds(new Set(scenes.map((s) => s.id)));
    }
  }

  async function handleForceLoadClick() {
    setReloadingLatest(true);
    try {
      await onForceReloadLatest();
    } finally {
      setReloadingLatest(false);
    }
  }

  function handleExportJSON() {
    const { filename, payload } = exportPolicyDraftAsJSON(
      scenes,
      blockMessage,
      ttlDraftById,
    );
    notifySuccess(
      `已导出 ${payload.scenes.length} 个场景及拦截提示模板（${filename}）`,
    );
  }

  function handleApplyImportedDraft(imported: {
    scenes: Scene[];
    blockMessage?: string;
  }) {
    if (onImportDraft) {
      onImportDraft(imported);
    } else {
      onChangeScenes(imported.scenes);
      for (const scene of imported.scenes) {
        onChangeTtlDraft(scene.id, initialTtlMinutesString(scene));
      }
      if (imported.blockMessage !== undefined) {
        onChangeBlockMessage(imported.blockMessage);
      }
    }
    setExpandedIds(
      new Set(imported.scenes.slice(0, 2).map((s) => s.id)),
    );
    notifySuccess(
      `已导入 ${imported.scenes.length} 个场景${imported.blockMessage !== undefined ? "及拦截提示模板" : ""}至当前编辑器草稿`,
    );
  }

  return (
    <div className="space-y-5">
      {/* 409 Optimistic Concurrency Conflict Banner */}
      {conflict && (
        <div
          role="alert"
          data-testid="policy-conflict-banner"
          className="rounded-2xl border border-amber-500/45 bg-amber-500/[0.09] p-4 shadow-lg ring-1 ring-amber-500/20"
        >
          <div className="flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between">
            <div className="flex items-start gap-3">
              <span className="mt-0.5 inline-flex size-9 shrink-0 items-center justify-center rounded-xl bg-amber-500/15 text-amber-600 ring-1 ring-amber-500/30 dark:text-amber-300">
                <AlertOctagon className="size-4.5" />
              </span>
              <div className="space-y-1">
                <h3 className="text-sm font-semibold text-foreground">
                  检测到策略版本冲突
                </h3>
                <p className="text-xs leading-relaxed text-muted-foreground">
                  {conflict.message ||
                    "另一位管理员或会话已更新了线上策略。为避免覆盖他人改动，当前保存已被拦截。"}
                  {conflict.latest?.updated_at && (
                    <span className="ml-1.5 font-mono text-foreground">
                      线上最新版本：{formatTime(conflict.latest.updated_at, { seconds: true })}
                    </span>
                  )}
                </p>
              </div>
            </div>

            <div className="flex shrink-0 flex-wrap items-center gap-2">
              <Button
                type="button"
                size="sm"
                variant="default"
                disabled={reloadingLatest}
                onClick={() => void handleForceLoadClick()}
              >
                <RefreshCw
                  className={reloadingLatest ? "size-3.5 animate-spin" : "size-3.5"}
                />
                强制加载线上最新策略
              </Button>
              <Button
                type="button"
                size="sm"
                variant="outline"
                onClick={onDismissConflict}
              >
                暂时保留草稿
              </Button>
            </div>
          </div>
        </div>
      )}

      {/* Compact Toolbar */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <span className="text-xs text-muted-foreground">
          按从上到下优先级依次匹配，首个命中场景生效
        </span>

        <div className="flex flex-wrap items-center gap-2">
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => {
              setAnalysisSceneId(scenes[0]?.id || null);
              setAnalysisOpen(true);
            }}
          >
            <BarChart3 className="size-3.5 text-primary" />
            分布与阈值分析
          </Button>
          {scenes.length > 0 && (
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={toggleAllExpanded}
            >
              {allExpanded ? (
                <ChevronsDownUp className="size-3.5" />
              ) : (
                <ChevronsUpDown className="size-3.5" />
              )}
              {allExpanded ? "全部收起" : "全部展开"}
            </Button>
          )}
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button type="button" size="sm">
                <Plus className="size-3.5" />
                新建场景
                <ChevronDown className="size-3.5 opacity-80" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-64">
              <DropdownMenuItem
                onSelect={() => handleAddScene(createBlankScene(scenes))}
              >
                <Plus className="size-4" />
                <span>空白场景</span>
              </DropdownMenuItem>
              <DropdownMenuSeparator />
              {SCENE_TEMPLATES.map((tpl) => (
                <DropdownMenuItem
                  key={tpl.id}
                  onSelect={() =>
                    handleAddScene(createSceneFromTemplate(tpl, scenes))
                  }
                  className="flex-col items-start gap-1 py-2"
                >
                  <div className="flex w-full items-center justify-between gap-2">
                    <span className="text-xs font-medium text-foreground">
                      {tpl.name}
                    </span>
                    <StatusBadge
                      tone={
                        tpl.id === "sensitive_observe"
                          ? "teal"
                          : tpl.id === "prompt_injection"
                            ? "warn"
                            : "danger"
                      }
                      dot={false}
                      size="xs"
                    >
                      {tpl.badge}
                    </StatusBadge>
                  </div>
                  <span className="line-clamp-2 text-[11px] leading-snug text-muted-foreground">
                    {tpl.description}
                  </span>
                </DropdownMenuItem>
              ))}
            </DropdownMenuContent>
          </DropdownMenu>

          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button
                type="button"
                variant="outline"
                size="icon-sm"
                aria-label="更多策略操作"
              >
                <MoreHorizontal className="size-4" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuItem onSelect={handleExportJSON}>
                <Download className="size-4" />
                <span>导出 JSON</span>
              </DropdownMenuItem>
              <DropdownMenuItem onSelect={() => setImportDialogOpen(true)}>
                <Upload className="size-4" />
                <span>导入 JSON</span>
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        </div>
      </div>

      {/* Inline Validation Summary Explicitly Naming Incomplete Scenes */}
      {!validation.valid && (
        <div
          role="alert"
          data-testid="policy-validation-summary"
          className="rounded-2xl border border-rose-500/35 bg-rose-500/[0.06] p-4"
        >
          <div className="flex items-start gap-2.5">
            <AlertTriangle className="mt-0.5 size-4 shrink-0 text-rose-600 dark:text-rose-400" />
            <div className="space-y-1.5 text-xs">
              <p className="font-semibold text-rose-700 dark:text-rose-300">
                当前有 {validation.summaryLines.length}{" "}
                项配置待修正，修正后方可保存：
              </p>
              <ul className="list-disc space-y-0.5 pl-4 text-rose-700/90 dark:text-rose-300/90">
                {validation.summaryLines.map((line) => (
                  <li key={line}>{line}</li>
                ))}
              </ul>
            </div>
          </div>
        </div>
      )}

      {/* Sortable Scene Cards List */}
      {scenes.length === 0 ? (
        <div className="sael-card rounded-2xl p-6">
          <EmptyState
            compact
            title="暂无审核场景规则"
            description="选择一个推荐模板快速创建基线场景，或新建空白场景开始编排优先级规则。"
            action={
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => handleAddScene(createBlankScene(scenes))}
              >
                <Plus className="size-3.5" />
                新建空白场景
              </Button>
            }
          />
          <div className="mt-2 grid grid-cols-1 gap-2.5 md:grid-cols-3">
            {SCENE_TEMPLATES.map((tpl) => (
              <button
                key={tpl.id}
                type="button"
                onClick={() =>
                  handleAddScene(createSceneFromTemplate(tpl, scenes))
                }
                className="sael-well group flex cursor-pointer flex-col justify-between gap-2 rounded-xl p-3.5 text-left transition-all hover:border-teal-500/45 hover:ring-1 hover:ring-teal-500/25"
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs font-semibold text-foreground group-hover:text-primary">
                    + {tpl.name}
                  </span>
                  <StatusBadge
                    tone={
                      tpl.id === "sensitive_observe"
                        ? "teal"
                        : tpl.id === "prompt_injection"
                          ? "warn"
                          : "danger"
                    }
                    dot={false}
                    size="xs"
                  >
                    {tpl.badge}
                  </StatusBadge>
                </div>
                <p className="text-[11px] leading-relaxed text-muted-foreground">
                  {tpl.description}
                </p>
              </button>
            ))}
          </div>
        </div>
      ) : (
        <DndContext
          sensors={sensors}
          collisionDetection={closestCenter}
          onDragEnd={handleDragEnd}
        >
          <SortableContext
            items={scenes.map((s) => s.id)}
            strategy={verticalListSortingStrategy}
          >
            <div className="space-y-3">
              {scenes.map((scene, index) => (
                <SceneCard
                  key={scene.id}
                  scene={scene}
                  index={index}
                  total={scenes.length}
                  expanded={expandedIds.has(scene.id)}
                  errors={validation.sceneErrors[scene.id] || []}
                  ttlMinutesInput={
                    ttlDraftById[scene.id] ?? initialTtlMinutesString(scene)
                  }
                  questions={questions}
                  observedModels={observedModels}
                  configuredModels={configuredModels}
                  loadingObservedModels={modelsQuery.isPending}
                  onToggleExpand={() => toggleExpand(scene.id)}
                  onUpdate={(next) =>
                    onChangeScenes(
                      scenes.map((item) => (item.id === scene.id ? next : item)),
                    )
                  }
                  onChangeTtlInput={(raw) => onChangeTtlDraft(scene.id, raw)}
                  onMove={(dir) => handleMove(index, dir)}
                  onDuplicate={() => handleDuplicate(index)}
                  onDelete={() => handleDelete(scene.id)}
                />
              ))}
            </div>
          </SortableContext>
        </DndContext>
      )}

      {/* Block Message Template Editor with Live Preview */}
      <section className="sael-card rounded-2xl p-5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <MessageSquareWarning className="size-4 text-primary" />
            <h2 className="text-sm font-semibold text-foreground">
              客户端拦截提示模板
            </h2>
          </div>
          <Button
            type="button"
            variant="ghost"
            size="xs"
            onClick={() => onChangeBlockMessage(DEFAULT_BLOCK_MESSAGE)}
            disabled={blockMessage === DEFAULT_BLOCK_MESSAGE}
          >
            <RotateCcw className="size-3" />
            恢复默认提示
          </Button>
        </div>
        <p className="mt-1 text-xs text-muted-foreground">
          当请求被阻塞性场景拦截时返回给调用方的错误文案，支持插入请求上下文变量（不会泄露内部场景名称或分类器分数）。
        </p>

        <div className="mt-3.5 grid grid-cols-1 gap-4 lg:grid-cols-2">
          <div className="space-y-2">
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="text-[11px] text-muted-foreground">
                插入变量：
              </span>
              {BLOCK_MESSAGE_VARIABLES.map((v) => (
                <button
                  key={v.value}
                  type="button"
                  onClick={() =>
                    onChangeBlockMessage(
                      blockMessage
                        ? `${blockMessage} ${v.value}`
                        : v.value,
                    )
                  }
                  className="cursor-pointer rounded-lg border border-border bg-well px-2 py-0.5 font-mono text-[11px] text-foreground transition-colors hover:border-teal-500/45 hover:text-primary"
                >
                  {v.value}
                  <span className="ml-1 font-sans text-muted-foreground">
                    {v.label}
                  </span>
                </button>
              ))}
            </div>

            <Textarea
              aria-label="拦截提示模板"
              value={blockMessage}
              rows={3}
              placeholder={DEFAULT_BLOCK_MESSAGE}
              onChange={(e) => onChangeBlockMessage(e.target.value)}
              className="font-mono text-xs"
            />

            <div className="flex items-center justify-between text-[11px]">
              {validation.blockMessageError ? (
                <span role="alert" className="font-medium text-rose-600 dark:text-rose-400">
                  {validation.blockMessageError}
                </span>
              ) : (
                <span className="text-muted-foreground">
                  支持最多 500 字
                </span>
              )}
              <span className="tabular-nums text-muted-foreground">
                {Array.from(blockMessage).length} / 500
              </span>
            </div>
          </div>

          <div className="sael-well flex flex-col justify-between rounded-xl p-4">
            <div className="text-[11px] font-semibold tracking-wider text-muted-foreground uppercase">
              实时渲染预览
            </div>
            <div
              data-testid="block-message-preview"
              className="mt-2 rounded-xl border border-rose-500/25 bg-card px-3.5 py-3 font-mono text-xs leading-relaxed break-words text-foreground"
            >
              {renderBlockMessagePreview(
                blockMessage.trim() || DEFAULT_BLOCK_MESSAGE,
              )}
            </div>
            <p className="mt-2 text-[11px] text-muted-foreground">
              示例替换：{"{request_id}"}=req-preview · {"{endpoint}"}=/v1/responses · {"{model}"}=gpt-4.1
            </p>
          </div>
        </div>
      </section>

      {/* Sticky Save Guard Bar */}
      <FormNavigationGuard
        dirty={dirty}
        saving={saving}
        disabled={!validation.valid}
        message={
          validation.valid
            ? "策略草稿有未保存的更改（可先切至「策略仿真」验证效果）"
            : `存在 ${validation.summaryLines.length} 项配置错误，请先修正标红场景`
        }
        saveLabel="保存策略变更"
        resetLabel="放弃未保存更改"
        onSave={onSave}
        onReset={onReset}
      />

      {/* Distribution & Threshold Analysis Drawer */}
      <SceneAnalysisDrawer
        open={analysisOpen}
        onOpenChange={setAnalysisOpen}
        scenes={scenes}
        initialSceneId={analysisSceneId}
      />

      {/* Policy JSON Draft Import Dialog */}
      <PolicyImportExportDialog
        open={importDialogOpen}
        onOpenChange={setImportDialogOpen}
        currentSceneCount={scenes.length}
        onImport={handleApplyImportedDraft}
      />
    </div>
  );
}
