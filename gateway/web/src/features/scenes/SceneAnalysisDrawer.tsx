import { useEffect, useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { BarChart3, SlidersHorizontal } from "lucide-react";
import { getAnalytics, queryKeys } from "@/api/endpoints";
import type { DistributionPoint, Scene } from "@/api/types";
import { EChart } from "@/components/shared/EChart";
import { EmptyState } from "@/components/shared/EmptyState";
import { ErrorState } from "@/components/shared/ErrorState";
import { StatusBadge } from "@/components/shared/StatusBadge";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet";
import { endpointGroup, sceneStats } from "@/lib/analytics";
import { formatCount, formatPercent } from "@/lib/format";
import { isGradedQuestion, questionName } from "@/lib/questionMeta";
import { cn } from "@/lib/utils";

type WindowOption = "1440" | "10080";

export type SceneAnalysisDrawerProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  scenes: Scene[];
  initialSceneId: string | null;
};

type HistogramBucket = {
  upper: number;
  label: string;
  count: number;
  aboveThreshold: boolean;
};

function buildConditionHistogram(
  points: DistributionPoint[],
  question: string,
  threshold: number,
  sceneEndpoints: Set<string>,
  sceneModels: Set<string>,
): { buckets: HistogramBucket[]; total: number; aboveCount: number } {
  const graded = isGradedQuestion(question);
  const aggregated = new Map<number, number>();

  for (const p of points) {
    if (
      p.metric !== `hit_score:${question}` &&
      p.metric !== `score:${question}` &&
      p.metric !== question
    ) {
      continue;
    }
    if (
      sceneEndpoints.size > 0 &&
      !sceneEndpoints.has(endpointGroup(p.endpoint))
    ) {
      continue;
    }
    if (sceneModels.size > 0 && p.model && !sceneModels.has(p.model)) {
      continue;
    }
    aggregated.set(p.upper, (aggregated.get(p.upper) || 0) + p.count);
  }

  const uppers = Array.from(aggregated.keys()).sort((a, b) => a - b);
  let total = 0;
  let aboveCount = 0;

  const buckets: HistogramBucket[] = uppers.map((upper) => {
    const count = aggregated.get(upper) || 0;
    const aboveThreshold = upper > threshold;
    total += count;
    if (aboveThreshold) aboveCount += count;
    return {
      upper,
      label: graded ? `${upper.toFixed(1)}` : `${Math.round(upper * 100)}%`,
      count,
      aboveThreshold,
    };
  });

  return { buckets, total, aboveCount };
}

export function SceneAnalysisDrawer({
  open,
  onOpenChange,
  scenes,
  initialSceneId,
}: SceneAnalysisDrawerProps) {
  const [selectedId, setSelectedId] = useState<string>(
    initialSceneId || scenes[0]?.id || "",
  );
  const [minutes, setMinutes] = useState<WindowOption>("1440");

  useEffect(() => {
    if (initialSceneId && scenes.some((s) => s.id === initialSceneId)) {
      setSelectedId(initialSceneId);
    } else if (!scenes.some((s) => s.id === selectedId)) {
      setSelectedId(scenes[0]?.id || "");
    }
  }, [initialSceneId, scenes, selectedId]);

  const activeScene = useMemo(
    () => scenes.find((s) => s.id === selectedId) || scenes[0] || null,
    [scenes, selectedId],
  );

  const queryParams = useMemo(() => {
    const qs = new URLSearchParams();
    qs.set("minutes", minutes);
    return qs;
  }, [minutes]);

  const analyticsQuery = useQuery({
    queryKey: queryKeys.analytics(queryParams.toString()),
    queryFn: ({ signal }) => getAnalytics(queryParams, { signal }),
    enabled: open && Boolean(activeScene && activeScene.conditions.length > 0),
    staleTime: 30_000,
  });

  const sceneStat = useMemo(() => {
    if (!analyticsQuery.data || !activeScene) return null;
    return (
      sceneStats(analyticsQuery.data).find((s) => s.id === activeScene.id) ||
      null
    );
  }, [analyticsQuery.data, activeScene]);

  const sceneEndpoints = useMemo(
    () =>
      new Set((activeScene?.endpoints || []).map((ep) => endpointGroup(ep))),
    [activeScene?.endpoints],
  );
  const sceneModels = useMemo(
    () => new Set(activeScene?.models || []),
    [activeScene?.models],
  );

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent
        side="right"
        className="flex flex-col gap-0 overflow-hidden p-0 sm:max-w-2xl"
      >
        <SheetHeader className="border-b border-border bg-well/60 px-6 py-4">
          <div className="flex items-center gap-2">
            <span className="inline-flex size-8 items-center justify-center rounded-xl bg-teal-500/12 text-teal-600 ring-1 ring-teal-500/25 dark:text-teal-300">
              <BarChart3 className="size-4" />
            </span>
            <div>
              <SheetTitle>场景分数分布与阈值分析</SheetTitle>
              <SheetDescription>
                结合历史命中分布样本，辅助评估各维度阈值的拦截敏感度与误杀边界。
              </SheetDescription>
            </div>
          </div>

          {/* Scene switcher + time range */}
          {scenes.length > 0 && (
            <div className="mt-3 flex flex-wrap items-center gap-2 pt-1">
              <Select
                value={activeScene?.id || ""}
                onValueChange={setSelectedId}
              >
                <SelectTrigger
                  aria-label="切换分析场景"
                  className="h-9 min-w-[200px] flex-1 bg-card text-xs font-medium"
                >
                  <SelectValue placeholder="选择场景" />
                </SelectTrigger>
                <SelectContent>
                  {scenes.map((scene, idx) => (
                    <SelectItem key={scene.id} value={scene.id}>
                      #{idx + 1} {scene.name.trim() || "未命名场景"}（
                      {scene.conditions.length} 条件）
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>

              <div className="inline-flex rounded-xl border border-border bg-card p-1 text-xs">
                {(
                  [
                    { value: "1440", label: "近 24 小时" },
                    { value: "10080", label: "近 7 天" },
                  ] as const
                ).map((item) => (
                  <button
                    key={item.value}
                    type="button"
                    onClick={() => setMinutes(item.value)}
                    className={cn(
                      "cursor-pointer rounded-lg px-2.5 py-1 font-medium transition-colors",
                      minutes === item.value
                        ? "bg-primary text-primary-foreground"
                        : "text-muted-foreground hover:text-foreground",
                    )}
                  >
                    {item.label}
                  </button>
                ))}
              </div>
            </div>
          )}
        </SheetHeader>

        <div className="flex-1 space-y-5 overflow-y-auto px-6 py-5">
          {!activeScene ? (
            <EmptyState
              title="尚未配置任何策略场景"
              description="请先创建一个策略场景并添加触发条件后再进行阈值分布分析。"
            />
          ) : activeScene.conditions.length === 0 ? (
            <EmptyState
              icon={<SlidersHorizontal className="size-5" />}
              title="当前场景尚未配置触发条件"
              description={`场景「${activeScene.name.trim() || "未命名场景"}」目前包含 0 个审核维度条件。请先在编辑器中为其添加至少 1 个条件，再查看分布与阈值分析。`}
            />
          ) : analyticsQuery.isError ? (
            <ErrorState
              error={analyticsQuery.error}
              title="分析数据加载失败"
              onRetry={() => void analyticsQuery.refetch()}
            />
          ) : analyticsQuery.isPending ? (
            <div className="space-y-4" role="status" aria-label="加载分析数据">
              <div className="grid grid-cols-3 gap-3">
                <div className="sael-skeleton h-20 rounded-xl" />
                <div className="sael-skeleton h-20 rounded-xl" />
                <div className="sael-skeleton h-20 rounded-xl" />
              </div>
              <div className="sael-skeleton h-52 rounded-2xl" />
            </div>
          ) : (
            <>
              {/* Scene Hit Summary */}
              <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
                <div className="sael-well rounded-xl p-3">
                  <div className="text-[11px] text-muted-foreground">
                    历史匹配
                  </div>
                  <div className="mt-1 text-lg font-bold tabular-nums text-foreground">
                    {formatCount(sceneStat?.matched ?? 0)}
                  </div>
                </div>
                <div className="sael-well rounded-xl p-3">
                  <div className="text-[11px] text-muted-foreground">
                    实际生效
                  </div>
                  <div className="mt-1 text-lg font-bold tabular-nums text-teal-600 dark:text-teal-300">
                    {formatCount(sceneStat?.effective ?? 0)}
                  </div>
                </div>
                <div className="sael-well rounded-xl p-3">
                  <div className="text-[11px] text-muted-foreground">
                    触发拦截
                  </div>
                  <div className="mt-1 text-lg font-bold tabular-nums text-rose-600 dark:text-rose-400">
                    {formatCount(sceneStat?.blocked ?? 0)}
                  </div>
                </div>
                <div className="sael-well rounded-xl p-3">
                  <div className="text-[11px] text-muted-foreground">
                    高优遮蔽
                  </div>
                  <div className="mt-1 text-lg font-bold tabular-nums text-amber-600 dark:text-amber-300">
                    {formatCount(sceneStat?.shadowed ?? 0)}
                  </div>
                </div>
              </div>

              {/* Per-condition distribution charts */}
              <div className="space-y-4">
                {activeScene.conditions.map((condition) => {
                  const graded = isGradedQuestion(condition.question);
                  const { buckets, total, aboveCount } =
                    buildConditionHistogram(
                      analyticsQuery.data?.distributions || [],
                      condition.question,
                      condition.threshold,
                      sceneEndpoints,
                      sceneModels,
                    );
                  const aboveRatio = total > 0 ? (aboveCount / total) * 100 : 0;

                  return (
                    <section
                      key={condition.question}
                      className="sael-card rounded-2xl p-4"
                    >
                      <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
                        <div className="flex items-center gap-2">
                          <h4 className="text-sm font-semibold text-foreground">
                            {questionName(condition.question)}
                          </h4>
                          <StatusBadge tone="teal" dot={false} size="xs">
                            当前阈值 &gt;{" "}
                            {graded
                              ? `${condition.threshold} 级`
                              : `${Math.round(condition.threshold * 100)}%`}
                          </StatusBadge>
                        </div>
                        <span className="text-xs tabular-nums text-muted-foreground">
                          样本 {formatCount(total)} · 超过当前阈值{" "}
                          <strong className="text-foreground">
                            {formatCount(aboveCount)}
                          </strong>{" "}
                          ({formatPercent(aboveRatio, 1)})
                        </span>
                      </div>

                      {total === 0 ? (
                        <EmptyState
                          compact
                          title="暂无该维度的命中分数样本"
                          description="所选时间窗口及场景范围内尚未产生该审核维度的命中分数分布。"
                        />
                      ) : (
                        <EChart
                          height={190}
                          label={`${questionName(condition.question)} 分数分布直方图`}
                          option={(palette) => ({
                            animationDuration: 260,
                            grid: {
                              top: 18,
                              left: 12,
                              right: 16,
                              bottom: 24,
                              containLabel: true,
                            },
                            tooltip: {
                              trigger: "axis",
                              axisPointer: { type: "shadow" },
                            },
                            xAxis: {
                              type: "category",
                              data: buckets.map((b) => `≤${b.label}`),
                              axisTick: { show: false },
                              axisLine: {
                                lineStyle: { color: palette.axisLine },
                              },
                              axisLabel: {
                                color: palette.textMuted,
                                fontSize: 10,
                              },
                            },
                            yAxis: {
                              type: "value",
                              minInterval: 1,
                              axisLine: { show: false },
                              axisLabel: {
                                color: palette.textMuted,
                                fontSize: 10,
                              },
                              splitLine: {
                                lineStyle: {
                                  color: palette.splitLine,
                                  type: "dashed",
                                },
                              },
                            },
                            series: [
                              {
                                name: "样本数",
                                type: "bar",
                                barMaxWidth: 22,
                                data: buckets.map((b) => ({
                                  value: b.count,
                                  itemStyle: {
                                    color: b.aboveThreshold
                                      ? palette.series.rose
                                      : palette.series.teal,
                                    borderRadius: [5, 5, 0, 0],
                                  },
                                })),
                              },
                            ],
                          })}
                        />
                      )}
                    </section>
                  );
                })}
              </div>
            </>
          )}
        </div>
      </SheetContent>
    </Sheet>
  );
}
