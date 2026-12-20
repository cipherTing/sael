import { Plus, Trash2 } from "lucide-react";
import type { Condition, Question, Scene } from "@/api/types";
import { HelpTip } from "@/components/shared/HelpTip";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Slider } from "@/components/ui/slider";
import { sceneReviewMode } from "@/lib/policy";
import {
  QUESTION_KEYS,
  isGradedQuestion,
  questionDescription,
  questionMax,
  questionName,
} from "@/lib/questionMeta";
import { cn } from "@/lib/utils";

const GRADED_LEVEL_HINTS: Record<string, string[]> = {
  sexual: ["0 非露骨", "1 暗示", "2 露骨", "3 色情目的"],
  gore: ["0 无描写", "1 情节需要", "2 刻意血腥", "3 极端暴力"],
};

export type SceneConditionEditorProps = {
  scene: Scene;
  questions: Question[];
  onChangeConditions: (next: Condition[]) => void;
};

export function SceneConditionEditor({
  scene,
  questions,
  onChangeConditions,
}: SceneConditionEditorProps) {
  const catalog: Question[] =
    questions.length > 0
      ? questions
      : QUESTION_KEYS.map((key) => ({
          key,
          type: isGradedQuestion(key) ? "score" : "noul",
          max: questionMax(key),
        }));

  const mode = sceneReviewMode(scene);
  const perConditionDisposition = mode === "blocking" && scene.match === "any";
  const usedQuestions = new Set(scene.conditions.map((c) => c.question));
  const remainingQuestions = catalog.filter((q) => !usedQuestions.has(q.key));

  function updateCondition(
    questionKey: string,
    patch: Partial<Condition>,
  ) {
    onChangeConditions(
      scene.conditions.map((item) =>
        item.question === questionKey ? { ...item, ...patch } : item,
      ),
    );
  }

  function changeConditionQuestion(oldKey: string, nextKey: string) {
    if (oldKey === nextKey || usedQuestions.has(nextKey)) return;
    const nextGraded = isGradedQuestion(nextKey);
    onChangeConditions(
      scene.conditions.map((item) =>
        item.question === oldKey
          ? {
              ...item,
              question: nextKey,
              threshold: nextGraded ? 1 : 0.7,
            }
          : item,
      ),
    );
  }

  function removeCondition(questionKey: string) {
    onChangeConditions(
      scene.conditions.filter((item) => item.question !== questionKey),
    );
  }

  function addCondition(questionKey: string) {
    if (!questionKey || usedQuestions.has(questionKey)) return;
    const graded = isGradedQuestion(questionKey);
    const defaultRecordOnly =
      mode === "non_blocking" ||
      (scene.match === "all" && scene.action === "allow");
    onChangeConditions([
      ...scene.conditions,
      {
        question: questionKey,
        threshold: graded ? 1 : 0.7,
        record_only: defaultRecordOnly,
      },
    ]);
  }

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <span className="text-xs font-semibold text-foreground">
            审核维度与触发阈值
          </span>
          <span className="rounded-full bg-well px-2 py-0.5 text-[11px] font-medium tabular-nums text-muted-foreground ring-1 ring-border">
            {scene.conditions.length} / {catalog.length}
          </span>
        </div>

        {remainingQuestions.length > 0 && (
          <Select
            value=""
            onValueChange={(nextKey) => addCondition(nextKey)}
          >
            <SelectTrigger
              aria-label={`为场景 ${scene.name || scene.id} 添加审核维度`}
              className="h-8 w-auto min-w-[148px] gap-1.5 rounded-xl text-xs"
            >
              <Plus className="size-3.5 text-primary" />
              <SelectValue placeholder="添加审核维度" />
            </SelectTrigger>
            <SelectContent align="end">
              {remainingQuestions.map((q) => (
                <SelectItem key={q.key} value={q.key}>
                  <span className="font-medium">{questionName(q.key)}</span>
                  <span className="ml-2 text-[11px] text-muted-foreground">
                    {q.type === "score" ? "0–3 级" : "概率 0–1"}
                  </span>
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        )}
      </div>

      {scene.conditions.length === 0 ? (
        <div className="flex flex-col items-center justify-center gap-2 rounded-xl border border-dashed border-rose-500/40 bg-rose-500/[0.04] px-4 py-6 text-center">
          <p className="text-xs font-medium text-rose-600 dark:text-rose-400">
            此场景尚未添加任何触发条件，保存前至少需要 1 个审核维度
          </p>
          {remainingQuestions.length > 0 && (
            <Button
              type="button"
              size="sm"
              variant="outline"
              onClick={() => addCondition(remainingQuestions[0].key)}
            >
              <Plus className="size-3.5" />
              快速添加「{questionName(remainingQuestions[0].key)}」
            </Button>
          )}
        </div>
      ) : (
        <div className="grid grid-cols-1 gap-2.5 xl:grid-cols-2">
          {/* CRITICAL: Strictly keyed by condition.question, NEVER array index! */}
          {scene.conditions.map((condition) => {
            const graded = isGradedQuestion(condition.question);
            const max = questionMax(condition.question);
            const step = graded ? 1 : 0.01;
            const selectableQuestions = catalog.filter(
              (q) =>
                q.key === condition.question || !usedQuestions.has(q.key),
            );
            const pct = Math.round(condition.threshold * 100);

            return (
              <div
                key={condition.question}
                data-testid={`condition-row-${condition.question}`}
                className={cn(
                  "sael-well flex flex-col gap-3 rounded-xl p-3.5 transition-colors",
                  condition.record_only
                    ? "border-border"
                    : "border-teal-500/25 dark:border-teal-500/20",
                )}
              >
                <div className="flex items-center justify-between gap-2">
                  <div className="flex min-w-0 flex-1 items-center gap-1.5">
                    <Select
                      value={condition.question}
                      onValueChange={(nextKey) =>
                        changeConditionQuestion(condition.question, nextKey)
                      }
                    >
                      <SelectTrigger
                        aria-label={`选择审核维度 ${questionName(condition.question)}`}
                        className="h-8 max-w-[180px] rounded-lg bg-card text-xs font-semibold"
                      >
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {selectableQuestions.map((q) => (
                          <SelectItem key={q.key} value={q.key}>
                            {questionName(q.key)}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                    <HelpTip
                      content={questionDescription(condition.question)}
                      label={`${questionName(condition.question)} 说明`}
                    />
                  </div>

                  <div className="flex shrink-0 items-center gap-1.5">
                    {perConditionDisposition && (
                      <div
                        role="group"
                        aria-label={`${questionName(condition.question)} 命中处置`}
                        className="inline-flex rounded-lg border border-border bg-card p-0.5 text-[11px]"
                      >
                        <button
                          type="button"
                          onClick={() =>
                            updateCondition(condition.question, {
                              record_only: false,
                            })
                          }
                          className={cn(
                            "cursor-pointer rounded-md px-2 py-0.5 font-medium transition-colors",
                            !condition.record_only
                              ? "bg-rose-500/15 text-rose-700 dark:text-rose-300"
                              : "text-muted-foreground hover:text-foreground",
                          )}
                        >
                          拦截
                        </button>
                        <button
                          type="button"
                          onClick={() =>
                            updateCondition(condition.question, {
                              record_only: true,
                            })
                          }
                          className={cn(
                            "cursor-pointer rounded-md px-2 py-0.5 font-medium transition-colors",
                            condition.record_only
                              ? "bg-amber-500/15 text-amber-700 dark:text-amber-300"
                              : "text-muted-foreground hover:text-foreground",
                          )}
                        >
                          仅记录
                        </button>
                      </div>
                    )}

                    <Button
                      type="button"
                      variant="ghost"
                      size="icon-xs"
                      aria-label={`删除条件 ${questionName(condition.question)}`}
                      onClick={() => removeCondition(condition.question)}
                      className="text-muted-foreground hover:text-rose-500"
                    >
                      <Trash2 className="size-3.5" />
                    </Button>
                  </div>
                </div>

                {/* Threshold Slider + Editable % / Level Input */}
                <div className="space-y-2">
                  <div className="flex items-center gap-3">
                    <div className="min-w-0 flex-1">
                      <Slider
                        thumbLabel={`${questionName(condition.question)} 阈值滑块`}
                        min={0}
                        max={max}
                        step={step}
                        value={[condition.threshold]}
                        onValueChange={([val]) => {
                          if (val === undefined) return;
                          const rounded = graded
                            ? Math.round(val)
                            : Math.round(val * 100) / 100;
                          updateCondition(condition.question, {
                            threshold: rounded,
                          });
                        }}
                      />
                    </div>
                    <div className="flex shrink-0 items-center gap-1 tabular-nums">
                      <span className="text-xs font-semibold text-muted-foreground">
                        &gt;
                      </span>
                      <Input
                        type="number"
                        aria-label={`${questionName(condition.question)} 阈值数值`}
                        min={0}
                        max={graded ? max : 100}
                        step={1}
                        value={graded ? condition.threshold : pct}
                        onChange={(e) => {
                          const raw = Number(e.target.value);
                          if (!Number.isFinite(raw)) return;
                          if (graded) {
                            const clamped = Math.min(max, Math.max(0, raw));
                            updateCondition(condition.question, {
                              threshold: Math.round(clamped),
                            });
                          } else {
                            const clampedPct = Math.min(100, Math.max(0, raw));
                            updateCondition(condition.question, {
                              threshold: Math.round(clampedPct) / 100,
                            });
                          }
                        }}
                        className="h-7 w-16 bg-card px-2 text-right font-mono text-xs tabular-nums"
                      />
                      <span className="w-6 text-xs font-medium text-muted-foreground">
                        {graded ? `/ ${max}` : "%"}
                      </span>
                    </div>
                  </div>

                  {graded && GRADED_LEVEL_HINTS[condition.question] && (
                    <div className="flex items-center justify-between text-[10px] text-muted-foreground">
                      {GRADED_LEVEL_HINTS[condition.question].map((hint) => (
                        <span key={hint}>{hint}</span>
                      ))}
                    </div>
                  )}
                </div>
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}
