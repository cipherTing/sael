import { useSortable } from "@dnd-kit/sortable";
import { CSS } from "@dnd-kit/utilities";
import {
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  ChevronDown,
  Copy,
  GripVertical,
  MoreHorizontal,
  Snowflake,
  Trash2,
} from "lucide-react";
import type { Condition, Question, Scene } from "@/api/types";
import { HelpTip } from "@/components/shared/HelpTip";
import { SceneModeBadge, StatusBadge } from "@/components/shared/StatusBadge";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { endpointGroup } from "@/lib/analytics";
import { changeScene, sceneCanReject, sceneReviewMode } from "@/lib/policy";
import { cn } from "@/lib/utils";
import { ModelScopePicker } from "./ModelScopePicker";
import { SceneConditionEditor } from "./SceneConditionEditor";
import {
  SCENE_ENDPOINTS,
  parseSessionTtlMinutes,
} from "./sceneHelpers";

const TTL_PRESETS = [
  { minutes: 5, label: "5 分" },
  { minutes: 15, label: "15 分" },
  { minutes: 30, label: "30 分" },
  { minutes: 60, label: "1 小时" },
] as const;

export type SceneCardProps = {
  scene: Scene;
  index: number;
  total: number;
  expanded: boolean;
  errors: string[];
  ttlMinutesInput: string;
  questions: Question[];
  observedModels: string[];
  configuredModels: string[];
  loadingObservedModels: boolean;
  onToggleExpand: () => void;
  onUpdate: (next: Scene) => void;
  onChangeTtlInput: (raw: string) => void;
  onMove: (direction: -1 | 1) => void;
  onDuplicate: () => void;
  onDelete: () => void;
};

export function SceneCard({
  scene,
  index,
  total,
  expanded,
  errors,
  ttlMinutesInput,
  questions,
  observedModels,
  configuredModels,
  loadingObservedModels,
  onToggleExpand,
  onUpdate,
  onChangeTtlInput,
  onMove,
  onDuplicate,
  onDelete,
}: SceneCardProps) {
  const {
    attributes,
    listeners,
    setNodeRef,
    transform,
    transition,
    isDragging,
  } = useSortable({ id: scene.id });

  const style = {
    transform: CSS.Transform.toString(transform),
    transition,
  };

  const enabled = scene.enabled !== false;
  const mode = sceneReviewMode(scene);
  const canReject = sceneCanReject(scene);
  const showSceneDisposition = scene.match === "all" && mode === "blocking";
  const sceneLabel = scene.name || `#${index + 1}`;
  const selectedEndpoints = new Set(
    (scene.endpoints || []).map((ep) => endpointGroup(ep)),
  );
  const ttlValidation = scene.session_block_enabled
    ? parseSessionTtlMinutes(ttlMinutesInput)
    : null;

  function patchScene(patch: Partial<Scene>) {
    onUpdate(changeScene(scene, patch));
  }

  function handleConditionsChange(nextConditions: Condition[]) {
    onUpdate(changeScene(scene, { conditions: nextConditions }));
  }

  function toggleEndpoint(epId: string) {
    const next = new Set(selectedEndpoints);
    if (next.has(epId)) {
      next.delete(epId);
    } else {
      next.add(epId);
    }
    onUpdate({
      ...scene,
      needs_endpoint_selection: false,
      endpoints: Array.from(next),
    });
  }

  return (
    <article
      ref={setNodeRef}
      style={style}
      data-testid={`scene-card-${scene.id}`}
      className={cn(
        "sael-card overflow-hidden rounded-2xl transition-all",
        isDragging && "z-20 scale-[1.01] shadow-2xl ring-2 ring-teal-500/45",
        errors.length > 0 && "border-rose-500/45 ring-1 ring-rose-500/20",
        !enabled && "opacity-75",
      )}
    >
      {/* Header Bar */}
      <div className="flex flex-wrap items-center justify-between gap-3 px-4 py-3.5 sm:px-5">
        <div className="flex min-w-0 flex-1 items-center gap-2.5">
          <button
            type="button"
            aria-label={`拖拽调整场景 ${scene.name || `#${index + 1}`} 优先级`}
            className="inline-flex size-8 shrink-0 cursor-grab items-center justify-center rounded-lg text-muted-foreground transition-colors hover:bg-accent hover:text-foreground active:cursor-grabbing"
            {...attributes}
            {...listeners}
          >
            <GripVertical className="size-4" />
          </button>

          <span className="inline-flex h-6 min-w-7 shrink-0 items-center justify-center rounded-lg bg-well px-1.5 font-mono text-xs font-bold tabular-nums text-foreground ring-1 ring-border">
            #{index + 1}
          </span>

          <button
            type="button"
            onClick={onToggleExpand}
            aria-expanded={expanded}
            className="flex min-w-0 flex-1 cursor-pointer items-center gap-2.5 text-left"
          >
            <div className="min-w-0 flex-1">
              <div className="flex flex-wrap items-center gap-2">
                <h3 className="truncate text-sm font-semibold text-foreground">
                  {scene.name.trim() || "未命名场景"}
                </h3>
                {!expanded && (
                  <>
                    <SceneModeBadge mode={mode} action={scene.action} />
                    <StatusBadge tone="muted" dot={false} size="xs">
                      {scene.match === "all" ? "全部命中" : "任一命中"}
                    </StatusBadge>
                    <StatusBadge tone="info" dot={false} size="xs">
                      {scene.conditions.length} 条件
                    </StatusBadge>
                    {scene.session_block_enabled && canReject && (
                      <StatusBadge tone="warn" dot={false} size="xs">
                        <Snowflake className="size-3" />
                        冻结{" "}
                        {ttlValidation?.ok
                          ? `${ttlValidation.minutes} 分钟`
                          : "待修正"}
                      </StatusBadge>
                    )}
                    {errors.length > 0 && (
                      <StatusBadge tone="danger" dot size="xs">
                        {errors.length} 项待完善
                      </StatusBadge>
                    )}
                  </>
                )}
              </div>
              {scene.note && !expanded && (
                <p className="mt-0.5 truncate text-xs text-muted-foreground">
                  {scene.note}
                </p>
              )}
            </div>
          </button>
        </div>

        {/* Actions */}
        <div className="flex shrink-0 items-center gap-1.5">
          <div className="mr-1 flex items-center">
            <Switch
              checked={enabled}
              aria-label={`启用或停用场景 ${sceneLabel}`}
              onCheckedChange={(checked) =>
                onUpdate({ ...scene, enabled: checked })
              }
            />
          </div>

          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                aria-label={`更多操作 ${sceneLabel}`}
              >
                <MoreHorizontal className="size-4" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuItem
                aria-label={`上移场景 ${sceneLabel}`}
                disabled={index === 0}
                onSelect={() => onMove(-1)}
              >
                <ArrowUp className="size-4" />
                <span>上移</span>
              </DropdownMenuItem>
              <DropdownMenuItem
                aria-label={`下移场景 ${sceneLabel}`}
                disabled={index === total - 1}
                onSelect={() => onMove(1)}
              >
                <ArrowDown className="size-4" />
                <span>下移</span>
              </DropdownMenuItem>
              <DropdownMenuItem
                aria-label={`复制场景 ${sceneLabel}`}
                onSelect={onDuplicate}
              >
                <Copy className="size-4" />
                <span>复制</span>
              </DropdownMenuItem>
              <DropdownMenuSeparator />
              <DropdownMenuItem
                variant="destructive"
                aria-label={`删除场景 ${sceneLabel}`}
                onSelect={onDelete}
              >
                <Trash2 className="size-4" />
                <span>删除</span>
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>

          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={expanded ? "收起场景详情" : "展开场景详情"}
            onClick={onToggleExpand}
          >
            <ChevronDown
              className={cn(
                "size-4 transition-transform duration-200",
                expanded && "rotate-180",
              )}
            />
          </Button>
        </div>
      </div>

      {/* Inline scene validation alerts (always visible when invalid) */}
      {errors.length > 0 && (
        <div
          role="alert"
          className="mx-4 mb-3 flex items-start gap-2 rounded-xl border border-rose-500/30 bg-rose-500/[0.07] px-3.5 py-2.5 text-xs text-rose-700 sm:mx-5 dark:text-rose-300"
        >
          <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
          <ul className="space-y-0.5">
            {errors.map((err) => (
              <li key={err}>{err}</li>
            ))}
          </ul>
        </div>
      )}

      {/* Expanded Editor Body */}
      {expanded && (
        <div className="space-y-5 border-t border-border bg-well/35 px-4 py-5 sm:px-5">
          {/* Row 1: Identity */}
          <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
            <div className="space-y-1.5">
              <label
                htmlFor={`scene-name-${scene.id}`}
                className="text-xs font-medium text-foreground"
              >
                场景名称 <span className="text-rose-500">*</span>
              </label>
              <Input
                id={`scene-name-${scene.id}`}
                value={scene.name}
                placeholder="例如：通用安全拦截"
                onChange={(e) => onUpdate({ ...scene, name: e.target.value })}
                className="h-9 bg-card"
              />
            </div>

            <div className="space-y-1.5">
              <label
                htmlFor={`scene-note-${scene.id}`}
                className="text-xs font-medium text-foreground"
              >
                策略说明（可选）
              </label>
              <Input
                id={`scene-note-${scene.id}`}
                value={scene.note || ""}
                placeholder="记录场景适用背景、变更原因或业务归属"
                onChange={(e) => onUpdate({ ...scene, note: e.target.value })}
                className="h-9 bg-card"
              />
            </div>
          </div>

          {/* Row 2: Execution Mode & Match Logic */}
          <div
            className={cn(
              "grid grid-cols-1 gap-4",
              showSceneDisposition ? "lg:grid-cols-3" : "lg:grid-cols-2",
            )}
          >
            <div className="sael-well space-y-2 rounded-xl p-3.5">
              <div className="flex items-center gap-1.5 text-xs font-medium text-foreground">
                <span>审核执行方式</span>
                <HelpTip content="阻塞审核在转发上游前同步完成分类，支持拦截与会话冻结；非阻塞审核在请求转发后异步执行，零首字延迟，仅记录命中审计。" />
              </div>
              <div className="grid grid-cols-2 gap-1.5">
                <button
                  type="button"
                  onClick={() => patchScene({ review_mode: "blocking" })}
                  className={cn(
                    "cursor-pointer rounded-xl border px-3 py-2 text-left text-xs transition-all",
                    mode === "blocking"
                      ? "border-teal-500/50 bg-teal-500/12 font-semibold text-foreground ring-1 ring-teal-500/25"
                      : "border-border bg-card text-muted-foreground hover:text-foreground",
                  )}
                >
                  <div>阻塞审核</div>
                  <div className="mt-0.5 text-[10px] font-normal text-muted-foreground">
                    可拦截 / 可冻结
                  </div>
                </button>
                <button
                  type="button"
                  onClick={() => patchScene({ review_mode: "non_blocking" })}
                  className={cn(
                    "cursor-pointer rounded-xl border px-3 py-2 text-left text-xs transition-all",
                    mode === "non_blocking"
                      ? "border-teal-500/50 bg-teal-500/12 font-semibold text-foreground ring-1 ring-teal-500/25"
                      : "border-border bg-card text-muted-foreground hover:text-foreground",
                  )}
                >
                  <div>非阻塞审核</div>
                  <div className="mt-0.5 text-[10px] font-normal text-muted-foreground">
                    异步旁路仅记录
                  </div>
                </button>
              </div>
            </div>

            <div className="sael-well space-y-2 rounded-xl p-3.5">
              <div className="flex items-center gap-1.5 text-xs font-medium text-foreground">
                <span>多条件匹配逻辑</span>
                <HelpTip content="命中任意一条即触发支持为每个条件单独设置拦截或仅记录；全部同时满足才触发要求所有条件同时越过阈值后按场景统一处置。" />
              </div>
              <div className="grid grid-cols-2 gap-1.5">
                <button
                  type="button"
                  onClick={() => patchScene({ match: "any" })}
                  className={cn(
                    "cursor-pointer rounded-xl border px-3 py-2 text-left text-xs transition-all",
                    scene.match === "any"
                      ? "border-teal-500/50 bg-teal-500/12 font-semibold text-foreground ring-1 ring-teal-500/25"
                      : "border-border bg-card text-muted-foreground hover:text-foreground",
                  )}
                >
                  <div>命中任意一条即触发</div>
                  <div className="mt-0.5 text-[10px] font-normal text-muted-foreground">
                    OR · 可逐项处置
                  </div>
                </button>
                <button
                  type="button"
                  onClick={() => patchScene({ match: "all" })}
                  className={cn(
                    "cursor-pointer rounded-xl border px-3 py-2 text-left text-xs transition-all",
                    scene.match === "all"
                      ? "border-teal-500/50 bg-teal-500/12 font-semibold text-foreground ring-1 ring-teal-500/25"
                      : "border-border bg-card text-muted-foreground hover:text-foreground",
                  )}
                >
                  <div>全部同时满足才触发</div>
                  <div className="mt-0.5 text-[10px] font-normal text-muted-foreground">
                    AND · 联合判定
                  </div>
                </button>
              </div>
            </div>

            {showSceneDisposition && (
              <div className="sael-well space-y-2 rounded-xl p-3.5">
                <div className="flex items-center gap-1.5 text-xs font-medium text-foreground">
                  <span>场景命中处置</span>
                </div>
                <div className="grid grid-cols-2 gap-1.5">
                  <button
                    type="button"
                    onClick={() => patchScene({ action: "block" })}
                    className={cn(
                      "cursor-pointer rounded-xl border px-3 py-2 text-left text-xs transition-all",
                      scene.action === "block"
                        ? "border-rose-500/50 bg-rose-500/12 font-semibold text-rose-700 dark:text-rose-300"
                        : "border-border bg-card text-muted-foreground hover:text-foreground",
                    )}
                  >
                    <div>拦截请求</div>
                    <div className="mt-0.5 text-[10px] font-normal opacity-80">
                      返回拦截提示
                    </div>
                  </button>
                  <button
                    type="button"
                    onClick={() => patchScene({ action: "allow" })}
                    className={cn(
                      "cursor-pointer rounded-xl border px-3 py-2 text-left text-xs transition-all",
                      scene.action === "allow"
                        ? "border-amber-500/50 bg-amber-500/12 font-semibold text-amber-700 dark:text-amber-300"
                        : "border-border bg-card text-muted-foreground hover:text-foreground",
                    )}
                  >
                    <div>仅记录放行</div>
                    <div className="mt-0.5 text-[10px] font-normal opacity-80">
                      记录命中不拦截
                    </div>
                  </button>
                </div>
              </div>
            )}
          </div>

          {/* Row 3: Endpoint Multi-Select & ModelScope */}
          <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
            <div className="sael-well space-y-2.5 rounded-xl p-4">
              <div className="flex items-center justify-between gap-2">
                <span className="text-xs font-medium text-foreground">
                  适用协议端点
                </span>
                {selectedEndpoints.size > 0 ? (
                  <Button
                    type="button"
                    variant="ghost"
                    size="xs"
                    className="h-6 text-[11px] text-muted-foreground hover:text-foreground"
                    onClick={() =>
                      onUpdate({
                        ...scene,
                        needs_endpoint_selection: false,
                        endpoints: [],
                      })
                    }
                  >
                    恢复为全部端点
                  </Button>
                ) : (
                  <span className="text-[11px] text-muted-foreground">
                    默认覆盖全部端点
                  </span>
                )}
              </div>

              {scene.needs_endpoint_selection && (
                <div className="rounded-lg border border-amber-500/35 bg-amber-500/10 px-3 py-2 text-xs text-amber-700 dark:text-amber-300">
                  旧版图像变体端点已下线，请重新确认下方适用端点后启用场景。
                </div>
              )}

              <div className="flex flex-wrap items-center gap-1.5">
                {SCENE_ENDPOINTS.map((ep) => {
                  const active = selectedEndpoints.has(ep.id);
                  return (
                    <button
                      key={ep.id}
                      type="button"
                      aria-pressed={active}
                      title={`${ep.name} · ${ep.path}`}
                      onClick={() => toggleEndpoint(ep.id)}
                      className={cn(
                        "inline-flex cursor-pointer items-center gap-1.5 rounded-full border px-2.5 py-1 text-xs font-medium transition-all",
                        active
                          ? "border-teal-500/50 bg-teal-500/12 text-foreground ring-1 ring-teal-500/25"
                          : "border-border bg-card text-muted-foreground hover:border-border/80 hover:text-foreground",
                      )}
                    >
                      <img
                        src={ep.icon}
                        alt=""
                        aria-hidden="true"
                        width={14}
                        height={14}
                        className="size-3.5 shrink-0 dark:invert"
                      />
                      <span>{ep.shortName}</span>
                    </button>
                  );
                })}
              </div>
            </div>

            <div className="sael-well rounded-xl p-4">
              <ModelScopePicker
                models={scene.models || []}
                observedModels={observedModels}
                configuredModels={configuredModels}
                loadingObserved={loadingObservedModels}
                onChange={(nextModels) =>
                  onUpdate({ ...scene, models: nextModels })
                }
              />
            </div>
          </div>

          {/* Row 4: Condition Editor */}
          <SceneConditionEditor
            scene={scene}
            questions={questions}
            onChangeConditions={handleConditionsChange}
          />

          {/* Row 5: Multi-turn Session Freeze */}
          <div className="sael-well flex flex-col gap-3 rounded-xl p-4 sm:flex-row sm:items-start sm:justify-between">
            <div className="space-y-1">
              <div className="flex items-center gap-2">
                <Snowflake className="size-4 text-sky-500" />
                <span className="text-xs font-semibold text-foreground">
                  命中后自动冻结当前会话
                </span>
                <HelpTip content="开启后，一旦该场景触发拦截，同一会话（含显式会话标识、对话历史指纹或长连接）在冻结时长内将被快速拒绝，可在「实时风控」一键解冻。" />
              </div>
              <p className="text-xs text-muted-foreground">
                {canReject
                  ? "防止攻击者在单次被拒后通过微调措辞在同一上下文中持续试探。"
                  : "仅支持具备「拦截」能力的阻塞性场景开启会话冻结。"}
              </p>
            </div>

            <div className="flex flex-col gap-2 sm:items-end">
              <div className="flex items-center">
                <Switch
                  checked={Boolean(scene.session_block_enabled && canReject)}
                  disabled={!canReject}
                  aria-label={`为场景 ${scene.name || scene.id} 开启会话冻结`}
                  onCheckedChange={(checked) => {
                    if (checked) {
                      const parsed = parseSessionTtlMinutes(ttlMinutesInput);
                      const nextMinutes = parsed.ok ? parsed.minutes : 15;
                      if (!parsed.ok) onChangeTtlInput(String(nextMinutes));
                      onUpdate({
                        ...scene,
                        session_block_enabled: true,
                        session_block_ttl_seconds: nextMinutes * 60,
                      });
                    } else {
                      onUpdate({
                        ...scene,
                        session_block_enabled: false,
                      });
                    }
                  }}
                />
              </div>

              {scene.session_block_enabled && canReject && (
                <div className="space-y-1.5">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <label
                      htmlFor={`ttl-${scene.id}`}
                      className="text-xs text-muted-foreground"
                    >
                      冻结时长
                    </label>
                    <Input
                      id={`ttl-${scene.id}`}
                      type="text"
                      inputMode="numeric"
                      aria-label={`场景 ${scene.name || scene.id} 会话冻结分钟数`}
                      aria-invalid={ttlValidation ? !ttlValidation.ok : false}
                      value={ttlMinutesInput}
                      onChange={(e) => {
                        const raw = e.target.value;
                        onChangeTtlInput(raw);
                        const parsed = parseSessionTtlMinutes(raw);
                        if (parsed.ok) {
                          onUpdate({
                            ...scene,
                            session_block_ttl_seconds: parsed.seconds,
                          });
                        }
                      }}
                      className={cn(
                        "h-8 w-24 bg-card text-right font-mono text-xs tabular-nums",
                        ttlValidation &&
                          !ttlValidation.ok &&
                          "border-rose-500 focus-visible:ring-rose-500/30",
                      )}
                    />
                    <span className="text-xs text-muted-foreground">分钟</span>
                    <div className="flex items-center gap-1">
                      {TTL_PRESETS.map((preset) => (
                        <button
                          key={preset.minutes}
                          type="button"
                          onClick={() => {
                            onChangeTtlInput(String(preset.minutes));
                            onUpdate({
                              ...scene,
                              session_block_ttl_seconds: preset.minutes * 60,
                            });
                          }}
                          className={cn(
                            "cursor-pointer rounded-md border px-1.5 py-0.5 text-[11px] tabular-nums transition-colors",
                            ttlMinutesInput.trim() === String(preset.minutes)
                              ? "border-teal-500/50 bg-teal-500/15 text-teal-700 dark:text-teal-300"
                              : "border-border bg-card text-muted-foreground hover:text-foreground",
                          )}
                        >
                          {preset.label}
                        </button>
                      ))}
                    </div>
                  </div>
                  {ttlValidation && !ttlValidation.ok && (
                    <p
                      role="alert"
                      className="text-[11px] font-medium text-rose-600 dark:text-rose-400"
                    >
                      {ttlValidation.error}
                    </p>
                  )}
                </div>
              )}
            </div>
          </div>
        </div>
      )}
    </article>
  );
}
