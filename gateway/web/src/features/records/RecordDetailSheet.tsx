import { useEffect, useMemo, useRef, useState } from "react";
import { Link } from "react-router";
import { useQuery } from "@tanstack/react-query";
import {
  ArrowUpRight,
  ChevronDown,
  ChevronUp,
  FileText,
  Filter,
  FlaskConical,
  Image as ImageIcon,
  Layers,
  Loader2,
  Scissors,
  Snowflake,
  X,
} from "lucide-react";
import { getEvent, getEventFullText, queryKeys } from "@/api/endpoints";
import type { Answer, Event, PolicyTraceItem } from "@/api/types";
import { Button } from "@/components/ui/button";
import {
  Sheet,
  SheetClose,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet";
import {
  ActionBadge,
  CopyButton,
  EndpointLabel,
  ScoreBreakdown,
  StatusBadge,
  type ScoreComparison,
} from "@/components/shared";
import { errorNames } from "@/lib/analytics";
import {
  formatBytes,
  formatCount,
  formatDuration,
  formatPercent,
  formatTime,
  runeCount,
} from "@/lib/format";
import {
  isGradedQuestion,
  questionMeta,
  questionName,
} from "@/lib/questionMeta";
import { cn } from "@/lib/utils";
import {
  buildSimulatorLink,
  eventKindMeta,
  extractParameterRows,
  formatEndpointFallback,
  traceStatusMeta,
  type RecordsFilterState,
} from "./recordsUtils";

type RecordDetailSheetProps = {
  eventId: string | null;
  initialEvent?: Event;
  returnPath: string;
  currentIndex?: number;
  totalCount?: number;
  onPrev?: () => void;
  onNext?: () => void;
  onClose: () => void;
  onDismiss?: () => void;
  onApplyFilter: (patch: Partial<RecordsFilterState>) => void;
};

function RawScoreCard({ score }: { score: Answer }) {
  const graded = isGradedQuestion(score.question);
  const max = graded ? 3 : 1;
  const pct = Math.min(100, Math.max(0, (score.value / max) * 100));
  return (
    <article className="rounded-xl border border-border bg-well/70 p-3 text-xs">
      <div className="flex items-center justify-between gap-2">
        <strong className="font-semibold text-foreground">
          {questionName(score.question)}
        </strong>
        <span className="text-[11px] text-muted-foreground">
          {graded ? "程度分级" : "原始概率"}
        </span>
      </div>
      <div className="mt-1.5 flex items-baseline gap-1 tabular-nums">
        <b className="text-base font-bold text-foreground">
          {graded ? score.value : formatPercent(score.value * 100, 1)}
        </b>
        {graded && (
          <span className="text-[11px] text-muted-foreground">/ {max}</span>
        )}
      </div>
      <div className="mt-2 h-1.5 w-full overflow-hidden rounded-full bg-slate-200 dark:bg-slate-800">
        <div
          className="h-full rounded-full bg-gradient-to-r from-teal-500 to-blue-500"
          style={{ width: `${pct}%` }}
        />
      </div>
    </article>
  );
}

function formatImageOperation(op: string): string {
  switch (op.toLowerCase()) {
    case "generation":
    case "generate":
      return "生图";
    case "edit":
      return "编辑";
    default:
      return op;
  }
}

function EventDecisionAndScoresSection({ event }: { event: Event }) {
  const scores = event.scores ?? [];
  const hits = event.decision?.hits ?? [];
  const trace = event.trace ?? [];

  // Gather threshold comparisons from effective trace item first, then all trace conditions.
  const comparisons = useMemo<ScoreComparison[]>(() => {
    const map = new Map<string, ScoreComparison>();
    const ordered: PolicyTraceItem[] = [
      ...trace.filter((t) => t.status === "effective"),
      ...trace.filter((t) => t.status !== "effective"),
    ];
    for (const item of ordered) {
      for (const cond of item.conditions ?? []) {
        if (!map.has(cond.question)) {
          map.set(cond.question, {
            question: cond.question,
            value: cond.value,
            threshold: cond.threshold,
            matched: cond.matched,
            record_only: cond.record_only,
          });
        }
      }
    }
    return [...map.values()];
  }, [trace]);

  const thresholdQuestions = useMemo(() => {
    const set = new Set<string>();
    for (const c of comparisons) set.add(c.question);
    for (const h of hits) set.add(h.question);
    return set;
  }, [comparisons, hits]);

  const rawScoresWithThreshold = useMemo(
    () =>
      scores.filter(
        (s) =>
          Boolean(questionMeta[s.question]) &&
          thresholdQuestions.has(s.question),
      ),
    [scores, thresholdQuestions],
  );

  const extraRawScores = useMemo(
    () =>
      scores.filter(
        (s) =>
          !thresholdQuestions.has(s.question) || !questionMeta[s.question],
      ),
    [scores, thresholdQuestions],
  );

  const matchedScores = useMemo(
    () =>
      scores.filter((s) => {
        if (!questionMeta[s.question]) return false;
        const max = isGradedQuestion(s.question) ? 3 : 1;
        if (!Number.isFinite(s.value) || s.value < 0 || s.value > max) {
          return false;
        }
        const hit = hits.find((h) => h.question === s.question);
        const comp = comparisons.find((c) => c.question === s.question);
        const rawThreshold = comp?.threshold ?? hit?.threshold;
        if (
          rawThreshold === undefined ||
          !Number.isFinite(rawThreshold) ||
          rawThreshold < 0 ||
          rawThreshold > max
        ) {
          return false;
        }
        return s.value > rawThreshold;
      }),
    [scores, hits, comparisons],
  );

  const matchedQuestions = useMemo(() => {
    const set = new Set<string>();
    for (const s of matchedScores) set.add(s.question);
    for (const h of hits) set.add(h.question);
    return set;
  }, [matchedScores, hits]);

  const matchedComparisons = useMemo(
    () => comparisons.filter((c) => matchedQuestions.has(c.question)),
    [comparisons, matchedQuestions],
  );

  const effectiveTraces = useMemo(
    () =>
      trace.filter(
        (t) => t.status === "effective" || t.status === "matched",
      ),
    [trace],
  );

  const otherTraces = useMemo(
    () =>
      trace.filter(
        (t) => t.status !== "effective" && t.status !== "matched",
      ),
    [trace],
  );

  const isCacheFactsOnly = scores.length === 0 && event.review_source === "cache";
  const hasScoreBreakdown =
    isCacheFactsOnly || matchedScores.length > 0 || hits.length > 0;
  const hasRawOnly = rawScoresWithThreshold.length === 0 && scores.length > 0;
  const hasFoldedDetails =
    otherTraces.length > 0 || (!hasRawOnly && extraRawScores.length > 0);

  if (
    scores.length === 0 &&
    hits.length === 0 &&
    comparisons.length === 0 &&
    trace.length === 0
  ) {
    return null;
  }

  // Questions already displayed inside ScoreBreakdown so effective scene rows don't duplicate them.
  const breakdownQuestions = new Set<string>();
  if (hasScoreBreakdown) {
    for (const s of matchedScores) breakdownQuestions.add(s.question);
    for (const h of hits) breakdownQuestions.add(h.question);
    if (isCacheFactsOnly) {
      for (const c of comparisons) breakdownQuestions.add(c.question);
    }
  }

  const foldedSummaryParts: string[] = [];
  if (otherTraces.length > 0) {
    foldedSummaryParts.push(`${otherTraces.length} 个场景`);
  }
  if (!hasRawOnly && extraRawScores.length > 0) {
    foldedSummaryParts.push(`${extraRawScores.length} 项原始评分`);
  }
  const foldedTitle =
    otherTraces.length > 0 && !hasRawOnly && extraRawScores.length > 0
      ? "未命中场景与其余原始评分"
      : otherTraces.length > 0
        ? "未命中与跳过场景"
        : "其余未配置阈值的原始评分";

  return (
    <section className="space-y-3" aria-label="命中评分与场景判定">
      <div className="flex items-center justify-between gap-2">
        <div className="flex items-center gap-1.5">
          <Layers className="size-3.5 text-violet-500" />
          <h3 className="text-xs font-semibold tracking-wider text-muted-foreground uppercase">
            命中评分与场景判定
          </h3>
        </div>
        {trace.length > 0 && (
          <span className="text-xs tabular-nums text-muted-foreground">
            共评估 {trace.length} 个场景
          </span>
        )}
      </div>

      {/* Effective / Matched Scenes (without duplicating ScoreBreakdown condition scores) */}
      {effectiveTraces.length > 0 && (
        <div className="space-y-2">
          {effectiveTraces.map((item, idx) => {
            const statusInfo = traceStatusMeta(item.status);
            const isEffective = item.status === "effective";
            const extraConditions = (item.conditions ?? []).filter(
              (c) => !breakdownQuestions.has(c.question),
            );
            return (
              <div
                key={`${item.id}-${idx}`}
                className={cn(
                  "rounded-xl border px-3 py-2.5 text-xs",
                  isEffective
                    ? "border-rose-500/35 bg-rose-500/[0.05]"
                    : "border-border bg-well/60",
                )}
              >
                <div className="flex items-center justify-between gap-2">
                  <strong className="truncate font-semibold text-foreground">
                    {item.name || item.id}
                  </strong>
                  <StatusBadge tone={statusInfo.tone} size="xs" dot={false}>
                    {statusInfo.label}
                  </StatusBadge>
                </div>
                {extraConditions.length > 0 && (
                  <div className="mt-2 space-y-1.5 border-t border-border/70 pt-2">
                    {extraConditions.map((cond, cIdx) => {
                      const graded = isGradedQuestion(cond.question);
                      const valStr =
                        cond.value !== undefined
                          ? graded
                            ? `${cond.value} / 3`
                            : formatPercent(cond.value * 100, 1)
                          : "—";
                      const thrStr = graded
                        ? String(cond.threshold)
                        : formatPercent(cond.threshold * 100, 1);
                      return (
                        <div
                          key={`${cond.question}-${cIdx}`}
                          className="flex flex-wrap items-center justify-between gap-2 rounded-lg bg-card/75 px-2.5 py-1.5 tabular-nums"
                        >
                          <span className="font-medium text-foreground">
                            {questionName(cond.question)}
                          </span>
                          <div className="flex items-center gap-2">
                            <span className="text-muted-foreground">
                              {`当前 ${valStr} / 阈值 > ${thrStr}`}
                            </span>
                            <StatusBadge
                              tone={cond.matched ? "danger" : "muted"}
                              size="xs"
                              dot={false}
                            >
                              {cond.matched
                                ? cond.record_only
                                  ? "命中·仅记录"
                                  : "命中"
                                : "未命中"}
                            </StatusBadge>
                          </div>
                        </div>
                      );
                    })}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}

      {/* Score Breakdown (Cache or matched thresholded scores only; unmet scores live on trace cards) */}
      {hasScoreBreakdown && (
        <ScoreBreakdown
          scores={isCacheFactsOnly ? [] : matchedScores}
          hits={hits}
          comparisons={isCacheFactsOnly ? comparisons : matchedComparisons}
        />
      )}

      {/* Raw-only scores (when NO threshold matched; never mislabeled as cache) */}
      {hasRawOnly && (
        <div className="space-y-2">
          <div className="flex items-center justify-between gap-2 text-xs">
            <span className="font-medium text-muted-foreground">
              全部原始分类器评分
            </span>
            <span className="tabular-nums text-muted-foreground">
              共 {scores.length} 项
            </span>
          </div>
          <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
            {scores.map((s) => (
              <RawScoreCard key={s.question} score={s} />
            ))}
          </div>
        </div>
      )}

      {/* Single collapsed details for non-hit scenes + unconfigured raw Jev scores */}
      {hasFoldedDetails && (
        <details className="group rounded-xl border border-border bg-well/40 p-3">
          <summary className="flex cursor-pointer list-none items-center justify-between gap-2 text-xs font-medium text-muted-foreground select-none hover:text-foreground">
            <span className="inline-flex items-center gap-1.5">
              <ChevronDown className="size-3.5 transition-transform group-open:rotate-180" />
              {foldedTitle}
            </span>
            <span className="rounded-full bg-secondary px-2 py-0.5 text-[11px] tabular-nums text-secondary-foreground">
              {foldedSummaryParts.join(" · ")}
            </span>
          </summary>

          <div className="mt-3 space-y-3">
            {otherTraces.length > 0 && (
              <div className="space-y-2">
                {otherTraces.map((item, idx) => {
                  const statusInfo = traceStatusMeta(item.status);
                  return (
                    <div
                      key={`${item.id}-${idx}`}
                      className="rounded-lg border border-border/80 bg-card/65 p-2.5 text-xs"
                    >
                      <div className="flex items-center justify-between gap-2">
                        <strong className="truncate font-medium text-foreground">
                          {item.name || item.id}
                        </strong>
                        <StatusBadge
                          tone={statusInfo.tone}
                          size="xs"
                          dot={false}
                        >
                          {statusInfo.label}
                        </StatusBadge>
                      </div>
                      {item.conditions && item.conditions.length > 0 && (
                        <div className="mt-2 space-y-1 border-t border-border/60 pt-2">
                          {item.conditions.map((cond, cIdx) => {
                            const graded = isGradedQuestion(cond.question);
                            const valStr =
                              cond.value !== undefined
                                ? graded
                                  ? `${cond.value} / 3`
                                  : formatPercent(cond.value * 100, 1)
                                : "—";
                            const thrStr = graded
                              ? String(cond.threshold)
                              : formatPercent(cond.threshold * 100, 1);
                            return (
                              <div
                                key={`${cond.question}-${cIdx}`}
                                className="flex flex-wrap items-center justify-between gap-2 tabular-nums"
                              >
                                <span className="text-foreground">
                                  {questionName(cond.question)}
                                </span>
                                <div className="flex items-center gap-2">
                                  <span className="text-muted-foreground">
                                    {`当前 ${valStr} / 阈值 > ${thrStr}`}
                                  </span>
                                  <StatusBadge
                                    tone={cond.matched ? "danger" : "muted"}
                                    size="xs"
                                    dot={false}
                                  >
                                    {cond.matched
                                      ? cond.record_only
                                        ? "命中·仅记录"
                                        : "命中"
                                      : "未命中"}
                                  </StatusBadge>
                                </div>
                              </div>
                            );
                          })}
                        </div>
                      )}
                    </div>
                  );
                })}
              </div>
            )}

            {!hasRawOnly && extraRawScores.length > 0 && (
              <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
                {extraRawScores.map((s) => (
                  <RawScoreCard key={s.question} score={s} />
                ))}
              </div>
            )}
          </div>
        </details>
      )}
    </section>
  );
}

export function RecordDetailSheet({
  eventId,
  initialEvent,
  returnPath,
  currentIndex,
  totalCount,
  onPrev,
  onNext,
  onClose,
  onDismiss,
  onApplyFilter,
}: RecordDetailSheetProps) {
  const [textExpanded, setTextExpanded] = useState(false);
  const scrollBodyRef = useRef<HTMLDivElement | null>(null);

  // Reset full-text expansion and scroll position cleanly whenever stepping to a different record.
  useEffect(() => {
    setTextExpanded(false);
    if (scrollBodyRef.current) {
      scrollBodyRef.current.scrollTop = 0;
    }
  }, [eventId]);

  const hasStepping =
    typeof currentIndex === "number" &&
    typeof totalCount === "number" &&
    currentIndex >= 0 &&
    totalCount > 0;
  const canPrev = Boolean(hasStepping && currentIndex! > 0 && onPrev);
  const canNext = Boolean(
    hasStepping && currentIndex! < totalCount! - 1 && onNext,
  );

  // Bind ArrowUp / ArrowDown stepping while the detail sheet is open.
  useEffect(() => {
    if (!eventId || !hasStepping) return;
    const handleKeyDown = (e: KeyboardEvent) => {
      if (e.metaKey || e.ctrlKey || e.altKey) return;
      const target = e.target as HTMLElement | null;
      if (
        target &&
        (target.tagName === "INPUT" ||
          target.tagName === "TEXTAREA" ||
          target.tagName === "SELECT" ||
          target.isContentEditable)
      ) {
        return;
      }
      if (e.key === "ArrowUp") {
        if (canPrev && onPrev) {
          e.preventDefault();
          onPrev();
        }
      } else if (e.key === "ArrowDown") {
        if (canNext && onNext) {
          e.preventDefault();
          onNext();
        }
      }
    };
    window.addEventListener("keydown", handleKeyDown);
    return () => window.removeEventListener("keydown", handleKeyDown);
  }, [eventId, hasStepping, canPrev, canNext, onPrev, onNext]);

  const detailQuery = useQuery({
    queryKey: queryKeys.event(eventId || ""),
    queryFn: ({ signal }) => getEvent(eventId!, { signal }),
    enabled: Boolean(eventId),
    initialData: initialEvent,
  });

  const event = detailQuery.data ?? initialEvent;
  const shouldFetchFullText = Boolean(
    eventId && event && event.text_available && !event.text,
  );

  const fullTextQuery = useQuery({
    queryKey: queryKeys.eventText(eventId || ""),
    queryFn: ({ signal }) => getEventFullText(eventId!, { signal }),
    enabled: shouldFetchFullText,
    staleTime: 60_000,
  });

  const resolvedText =
    fullTextQuery.data?.text ?? event?.text ?? event?.text_preview ?? "";
  const parameterRows = useMemo(
    () =>
      extractParameterRows(event?.parameters, {
        sessionId: event?.session_id,
      }),
    [event?.parameters, event?.session_id],
  );

  function filterAndClose(patch: Partial<RecordsFilterState>) {
    onApplyFilter(patch);
    onClose();
  }

  function handleNavigateLink() {
    if (onDismiss) {
      onDismiss();
    } else {
      onClose();
    }
  }

  const kindMeta = event ? eventKindMeta(event.kind) : null;
  const simulatorHref = event ? buildSimulatorLink(event, returnPath) : "/scenes";
  const unfreezeQuery = event
    ? event.session_id || event.credential_id || event.session_ref || ""
    : "";
  const unfreezeHref = unfreezeQuery
    ? `/controls?tab=sessions&q=${encodeURIComponent(unfreezeQuery)}`
    : "/controls?tab=sessions";

  return (
    <Sheet open={Boolean(eventId)} onOpenChange={(open) => !open && onClose()}>
      <SheetContent
        side="right"
        showCloseButton={false}
        className="flex h-full w-full flex-col gap-0 overflow-hidden p-0 sm:max-w-2xl"
      >
        {!event ? (
          <div className="relative flex flex-1 items-center justify-center gap-2 text-sm text-muted-foreground">
            <SheetClose
              aria-label="关闭"
              className="absolute top-4 right-4 inline-flex size-8 cursor-pointer items-center justify-center rounded-lg text-muted-foreground transition-colors hover:bg-accent hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
            >
              <X className="size-4" />
              <span className="sr-only">关闭</span>
            </SheetClose>
            <Loader2 className="size-5 animate-spin text-primary" />
            <span>正在加载事件详情…</span>
          </div>
        ) : (
          <div className="flex min-h-0 flex-1 flex-col">
            {/* Pinned Non-Scrolling Header (stepper + close button stay visible at all scroll offsets) */}
            <SheetHeader className="shrink-0 border-b border-border bg-card/95 backdrop-blur-md">
              <div className="flex items-start justify-between gap-2">
                <div className="flex flex-wrap items-center gap-2">
                  {kindMeta && (
                    <StatusBadge tone={kindMeta.tone} size="xs">
                      {kindMeta.label}
                    </StatusBadge>
                  )}
                  {event.kind === "hit" && event.decision && (
                    <ActionBadge
                      action={event.decision.action}
                      reason={event.decision.reason}
                    />
                  )}
                  {event.transport === "ws" ? (
                    <StatusBadge tone="blue" size="xs" dot={false}>
                      WS
                    </StatusBadge>
                  ) : (
                    <span className="text-[11px] text-muted-foreground">
                      HTTP
                    </span>
                  )}
                  {event.request_source === "review_api" ? (
                    <StatusBadge tone="teal" size="xs" dot={false}>
                      审核 API
                    </StatusBadge>
                  ) : (
                    <span className="text-[11px] text-muted-foreground">
                      网关
                    </span>
                  )}
                </div>

                <div className="flex shrink-0 items-center gap-1.5">
                  {hasStepping && (
                    <div
                      role="group"
                      aria-label="切换相邻记录"
                      className="inline-flex shrink-0 items-center gap-0.5 rounded-lg border border-border bg-well/80 p-0.5"
                    >
                      <Button
                        type="button"
                        size="icon-xs"
                        variant="ghost"
                        disabled={!canPrev}
                        onClick={onPrev}
                        aria-label="上一条记录"
                        title="上一条记录 (↑)"
                        className="size-6 rounded-md text-muted-foreground hover:text-foreground disabled:opacity-35"
                      >
                        <ChevronUp className="size-3.5" />
                      </Button>
                      <span
                        aria-label={`当前第 ${currentIndex! + 1} 条，共 ${totalCount} 条`}
                        className="px-1.5 font-mono text-[11px] font-medium tabular-nums text-muted-foreground"
                      >
                        {currentIndex! + 1} / {totalCount}
                      </span>
                      <Button
                        type="button"
                        size="icon-xs"
                        variant="ghost"
                        disabled={!canNext}
                        onClick={onNext}
                        aria-label="下一条记录"
                        title="下一条记录 (↓)"
                        className="size-6 rounded-md text-muted-foreground hover:text-foreground disabled:opacity-35"
                      >
                        <ChevronDown className="size-3.5" />
                      </Button>
                    </div>
                  )}
                  <SheetClose
                    aria-label="关闭"
                    className="inline-flex size-7 cursor-pointer items-center justify-center rounded-lg text-muted-foreground transition-colors hover:bg-accent hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
                  >
                    <X className="size-4" />
                    <span className="sr-only">关闭</span>
                  </SheetClose>
                </div>
              </div>

              <SheetTitle className="mt-1 flex flex-wrap items-center justify-between gap-2 text-base">
                <span className="truncate">
                  {event.decision?.scene_name ||
                    (event.error_kind
                      ? errorNames[event.error_kind] || event.error_kind
                      : "审计事件取证详情")}
                </span>
              </SheetTitle>

              <SheetDescription className="flex flex-wrap items-center justify-between gap-2 text-xs">
                <span className="tabular-nums">
                  {formatTime(event.time, { seconds: true })}
                  {event.classifier_ms !== undefined
                    ? ` · 审核耗时 ${formatDuration(event.classifier_ms)}`
                    : ""}
                </span>
                <Button
                  size="xs"
                  variant="outline"
                  asChild
                  className="border-primary/40 text-primary hover:bg-primary/10"
                >
                  <Link to={simulatorHref}>
                    <FlaskConical className="size-3" />
                    去仿真页复现 →
                  </Link>
                </Button>
              </SheetDescription>
            </SheetHeader>

            <div
              ref={scrollBodyRef}
              data-testid="record-detail-scroll-body"
              className="min-h-0 flex-1 overflow-y-auto"
            >
              <div className="space-y-5 p-5">
              {/* Session Blocked Quick Unfreeze Banner (when no session_id well is rendered) */}
              {event.error_kind === "session_blocked" && !event.session_id && (
                <div
                  role="note"
                  className="flex flex-wrap items-center justify-between gap-2.5 rounded-2xl border border-rose-500/35 bg-rose-500/[0.08] px-3.5 py-2.5 text-xs text-rose-800 dark:text-rose-200"
                >
                  <div className="flex items-center gap-2 font-medium">
                    <Snowflake className="size-4 shrink-0 text-rose-500" />
                    <span>该请求因多轮会话冻结被直接拦截</span>
                  </div>
                  <Button
                    size="xs"
                    variant="outline"
                    asChild
                    className="h-6.5 border-rose-500/40 bg-card/70 px-2 text-[11px] text-rose-700 hover:bg-rose-500/12 dark:text-rose-300"
                  >
                    <Link to={unfreezeHref} onClick={handleNavigateLink}>
                      去解冻
                      <ArrowUpRight className="size-3" />
                    </Link>
                  </Button>
                </div>
              )}

              {/* 1. Compact Identity Strip */}
              <section
                aria-label="请求身份摘要"
                className="sael-well flex flex-wrap items-center gap-x-3 gap-y-1.5 rounded-xl px-3 py-2 text-xs"
              >
                <span className="inline-flex min-w-0 items-center gap-1">
                  <span className="font-medium text-foreground">
                    {event.model || "未指定模型"}
                  </span>
                  {event.model && (
                    <Button
                      type="button"
                      size="xs"
                      variant="ghost"
                      aria-label="按此模型筛选"
                      onClick={() => filterAndClose({ model: event.model })}
                      className="h-5 px-1 text-[11px] text-primary"
                    >
                      <Filter className="size-3" />
                      筛选
                    </Button>
                  )}
                </span>

                <span className="text-border" aria-hidden>
                  ·
                </span>

                <span className="inline-flex min-w-0 items-center gap-1.5 font-medium text-foreground">
                  {event.endpoint_group || event.protocol || event.endpoint ? (
                    <EndpointLabel
                      id={
                        event.endpoint_group ||
                        event.protocol ||
                        event.endpoint
                      }
                    />
                  ) : (
                    formatEndpointFallback(event.endpoint)
                  )}
                  {event.stream && (
                    <StatusBadge tone="info" size="xs" dot={false}>
                      流式
                    </StatusBadge>
                  )}
                </span>

                {(event.masked_key || event.credential_id) && (
                  <>
                    <span className="text-border" aria-hidden>
                      ·
                    </span>
                    <span className="inline-flex min-w-0 items-center gap-1">
                      <span className="text-muted-foreground">凭证</span>
                      <code
                        className="max-w-[140px] truncate font-mono text-foreground"
                        title={event.masked_key || event.credential_id}
                      >
                        {event.masked_key || event.credential_id}
                      </code>
                      {event.credential_id && (
                        <>
                          <Button
                            type="button"
                            size="xs"
                            variant="ghost"
                            aria-label="按此凭证筛选"
                            onClick={() =>
                              filterAndClose({
                                credential_id: event.credential_id,
                              })
                            }
                            className="h-5 px-1 text-[11px] text-primary"
                          >
                            <Filter className="size-3" />
                            筛选
                          </Button>
                          {event.request_source !== "review_api" && (
                            <Button
                              size="xs"
                              variant="ghost"
                              asChild
                              className="h-5 px-1 text-[11px] text-teal-600 hover:bg-teal-500/10 hover:text-teal-700 dark:text-teal-400 dark:hover:text-teal-300"
                            >
                              <Link
                                to={`/controls?tab=keys&credential_id=${encodeURIComponent(event.credential_id)}`}
                                onClick={handleNavigateLink}
                                title="前往可信凭证调整此凭证抽样率"
                              >
                                调抽样
                                <ArrowUpRight className="size-3" />
                              </Link>
                            </Button>
                          )}
                        </>
                      )}
                    </span>
                  </>
                )}

                {event.review_api_key_id && (
                  <>
                    <span className="text-border" aria-hidden>
                      ·
                    </span>
                    <Link
                      to={`/events?request_source=review_api&review_api_key_id=${encodeURIComponent(event.review_api_key_id)}`}
                      onClick={handleNavigateLink}
                      title="按此审核 API 密钥筛选审计记录"
                      className="inline-flex items-center gap-1 rounded-md border border-teal-500/30 bg-teal-500/10 px-1.5 py-0.5 font-mono text-[11px] text-teal-700 transition-colors hover:bg-teal-500/20 dark:text-teal-300"
                    >
                      <Filter className="size-3 shrink-0" />
                      <span>审核 API Key: {event.review_api_key_id}</span>
                    </Link>
                  </>
                )}

                {event.client_ip && (
                  <>
                    <span className="text-border" aria-hidden>
                      ·
                    </span>
                    <span className="inline-flex min-w-0 items-center gap-1">
                      <span className="text-muted-foreground">IP</span>
                      <code className="font-mono text-foreground">
                        {event.client_ip}
                      </code>
                      <Button
                        type="button"
                        size="xs"
                        variant="ghost"
                        aria-label="按此 IP 筛选"
                        onClick={() =>
                          filterAndClose({ client_ip: event.client_ip })
                        }
                        className="h-5 px-1 text-[11px] text-primary"
                      >
                        <Filter className="size-3" />
                        筛选
                      </Button>
                    </span>
                  </>
                )}

                {event.session_id && (
                  <>
                    <span className="text-border" aria-hidden>
                      ·
                    </span>
                    <span className="inline-flex min-w-0 items-center gap-1">
                      <span className="text-muted-foreground">会话</span>
                      <code
                        className="max-w-[140px] truncate font-mono text-foreground"
                        title={event.session_id}
                      >
                        {event.session_id}
                      </code>
                      <CopyButton
                        value={event.session_id}
                        label="复制会话 ID"
                        size="icon-xs"
                      />
                      <Button
                        type="button"
                        size="xs"
                        variant="ghost"
                        aria-label="按此会话筛选"
                        onClick={() =>
                          filterAndClose({ session_id: event.session_id })
                        }
                        className="h-5 px-1 text-[11px] text-primary"
                      >
                        <Filter className="size-3" />
                        筛选
                      </Button>
                      <Button
                        size="xs"
                        variant="ghost"
                        asChild
                        className={cn(
                          "h-5 px-1 text-[11px]",
                          event.error_kind === "session_blocked"
                            ? "text-rose-600 hover:bg-rose-500/10 hover:text-rose-700 dark:text-rose-400 dark:hover:text-rose-300"
                            : "text-teal-600 hover:bg-teal-500/10 hover:text-teal-700 dark:text-teal-400 dark:hover:text-teal-300",
                        )}
                      >
                        <Link
                          to={unfreezeHref}
                          onClick={handleNavigateLink}
                          title="前往实时风控解冻此会话"
                        >
                          去解冻
                          <ArrowUpRight className="size-3" />
                        </Link>
                      </Button>
                    </span>
                  </>
                )}
              </section>

              {/* Head-Tail Folding Amber Banner */}
              {event.text_folded && (
                <div
                  role="note"
                  className="flex items-start gap-2.5 rounded-2xl border border-amber-500/35 bg-amber-500/[0.09] p-3.5 text-xs text-amber-800 dark:text-amber-300"
                >
                  <Scissors className="mt-0.5 size-4 shrink-0 text-amber-500" />
                  <p className="leading-relaxed font-medium tabular-nums">
                    原文 {formatCount(event.input_chars ?? event.text_chars ?? 0)}{" "}
                    字超过上限 {formatCount(event.jev_input_limit ?? 0)} 字，已按
                    40%/60% 首尾折叠送审（省略{" "}
                    {formatCount(event.omitted_chars ?? 0)} 字）
                  </p>
                </div>
              )}

              {/* 2. Full Text Viewer (Immediately visible above the fold) */}
              <section className="space-y-2.5" aria-label="送审文本内容">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-1.5">
                    <FileText className="size-3.5 text-blue-500" />
                    <h3 className="text-xs font-semibold tracking-wider text-muted-foreground uppercase">
                      送审文本内容
                    </h3>
                    <span className="rounded-full bg-well px-2 py-0.5 text-[11px] tabular-nums text-muted-foreground ring-1 ring-border">
                      {formatCount(runeCount(resolvedText))} 字
                    </span>
                  </div>

                  {resolvedText && (
                    <CopyButton
                      value={resolvedText}
                      text="复制文本"
                      variant="outline"
                      size="xs"
                    />
                  )}
                </div>

                {fullTextQuery.isFetching && !fullTextQuery.data ? (
                  <div className="sael-well flex items-center gap-2 rounded-xl p-4 text-xs text-muted-foreground">
                    <Loader2 className="size-4 animate-spin text-primary" />
                    <span>正在加载完整文本…</span>
                  </div>
                ) : resolvedText ? (
                  <div className="sael-well overflow-hidden rounded-xl">
                    <pre
                      className={cn(
                        "overflow-x-auto p-3.5 font-mono text-xs leading-relaxed whitespace-pre-wrap break-words text-foreground",
                        !textExpanded && "max-h-64 overflow-y-auto",
                      )}
                    >
                      {resolvedText}
                    </pre>
                    {resolvedText.length > 420 && (
                      <div className="border-t border-border bg-card/50 px-3 py-1.5 text-right">
                        <button
                          type="button"
                          onClick={() => setTextExpanded((v) => !v)}
                          className="cursor-pointer text-xs font-medium text-primary hover:underline"
                        >
                          {textExpanded ? "收起全文" : "展开查看全部文本"}
                        </button>
                      </div>
                    )}
                  </div>
                ) : (
                  <div className="sael-well rounded-xl p-3.5 text-xs text-muted-foreground">
                    当前记录未留存文本内容。
                  </div>
                )}
              </section>

              {/* 3. Merged Score Breakdown & Scene Decisions */}
              <EventDecisionAndScoresSection event={event} />

              {/* 4. Collapsed Technical Metadata */}
              <details className="group rounded-xl border border-border bg-well/40 p-3">
                <summary className="flex cursor-pointer list-none items-center justify-between gap-2 text-xs font-semibold text-muted-foreground select-none hover:text-foreground">
                  <span className="inline-flex items-center gap-1.5">
                    <ChevronDown className="size-3.5 transition-transform group-open:rotate-180" />
                    技术元数据
                  </span>
                </summary>

                <div className="mt-3 space-y-3">
                  <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
                    <div className="flex items-center justify-between gap-2 rounded-lg border border-border/80 bg-card/70 px-3 py-2 text-xs">
                      <div className="min-w-0">
                        <div className="text-[11px] text-muted-foreground">
                          事件 ID
                        </div>
                        <code className="block truncate font-mono text-foreground">
                          {event.id}
                        </code>
                      </div>
                      <CopyButton
                        value={event.id}
                        label="复制事件 ID"
                        size="icon-xs"
                      />
                    </div>

                    <div className="flex items-center justify-between gap-2 rounded-lg border border-border/80 bg-card/70 px-3 py-2 text-xs">
                      <div className="min-w-0">
                        <div className="text-[11px] text-muted-foreground">
                          请求 ID
                        </div>
                        <code className="block truncate font-mono text-foreground">
                          {event.request_id || "—"}
                        </code>
                      </div>
                      {event.request_id && (
                        <CopyButton
                          value={event.request_id}
                          label="复制请求 ID"
                          size="icon-xs"
                        />
                      )}
                    </div>

                    {event.client_request_id && (
                      <div className="flex items-center justify-between gap-2 rounded-lg border border-border/80 bg-card/70 px-3 py-2 text-xs">
                        <div className="min-w-0">
                          <div className="text-[11px] text-muted-foreground">
                            客户端追踪 ID
                          </div>
                          <code className="block truncate font-mono text-foreground">
                            {event.client_request_id}
                          </code>
                        </div>
                        <CopyButton
                          value={event.client_request_id}
                          label="复制客户端追踪 ID"
                          size="icon-xs"
                        />
                      </div>
                    )}

                    {event.credential_id && (
                      <div className="flex items-center justify-between gap-2 rounded-lg border border-border/80 bg-card/70 px-3 py-2 text-xs">
                        <div className="min-w-0">
                          <div className="text-[11px] text-muted-foreground">
                            凭证指纹
                          </div>
                          <code
                            className="block truncate font-mono text-foreground"
                            title={event.credential_id}
                          >
                            {event.credential_id}
                          </code>
                        </div>
                        <CopyButton
                          value={event.credential_id}
                          label="复制凭证指纹"
                          size="icon-xs"
                        />
                      </div>
                    )}

                    {event.session_source && (
                      <div className="rounded-lg border border-border/80 bg-card/70 px-3 py-2 text-xs">
                        <div className="text-[11px] text-muted-foreground">
                          会话来源
                        </div>
                        <div className="text-foreground">
                          {event.session_source === "explicit"
                            ? "显式"
                            : "历史指纹"}
                        </div>
                      </div>
                    )}

                    {event.endpoint?.startsWith("/") && (
                      <div className="flex items-center justify-between gap-2 rounded-lg border border-border/80 bg-card/70 px-3 py-2 text-xs">
                        <div className="min-w-0">
                          <div className="text-[11px] text-muted-foreground">
                            请求路径
                          </div>
                          <code className="block truncate font-mono text-foreground">
                            {event.endpoint}
                          </code>
                        </div>
                      </div>
                    )}

                    {event.review_source && (
                      <div className="rounded-lg border border-border/80 bg-card/70 px-3 py-2 text-xs">
                        <div className="text-[11px] text-muted-foreground">
                          判定来源
                        </div>
                        <div className="text-foreground">
                          {event.review_source === "cache"
                            ? "审核缓存"
                            : "Jev 分类器"}
                        </div>
                      </div>
                    )}

                    {event.execution_mode && (
                      <div className="rounded-lg border border-border/80 bg-card/70 px-3 py-2 text-xs">
                        <div className="text-[11px] text-muted-foreground">
                          执行模式
                        </div>
                        <div className="text-foreground">
                          {event.execution_mode === "blocking"
                            ? "阻塞性审核"
                            : "非阻塞异步"}
                        </div>
                      </div>
                    )}

                    {event.image_operation && (
                      <div className="rounded-lg border border-border/80 bg-card/70 px-3 py-2 text-xs">
                        <div className="text-[11px] text-muted-foreground">
                          图像操作
                        </div>
                        <div className="text-foreground">
                          {formatImageOperation(event.image_operation)}
                        </div>
                      </div>
                    )}

                    {event.request_bytes !== undefined &&
                      event.request_bytes > 0 && (
                        <div className="rounded-lg border border-border/80 bg-card/70 px-3 py-2 text-xs">
                          <div className="text-[11px] text-muted-foreground">
                            请求体大小
                          </div>
                          <div className="tabular-nums text-foreground">
                            {formatBytes(event.request_bytes)}
                          </div>
                        </div>
                      )}

                    {event.content_type && (
                      <div className="rounded-lg border border-border/80 bg-card/70 px-3 py-2 text-xs">
                        <div className="text-[11px] text-muted-foreground">
                          内容类型
                        </div>
                        <code className="block truncate font-mono text-foreground">
                          {event.content_type}
                        </code>
                      </div>
                    )}

                    {parameterRows.map((row) => (
                      <div
                        key={row.key}
                        className="flex items-center justify-between gap-2 rounded-lg border border-border/80 bg-card/70 px-3 py-2 text-xs"
                      >
                        <div className="min-w-0">
                          <div className="text-[11px] text-muted-foreground">
                            {row.label}
                          </div>
                          <code className="block truncate font-mono text-foreground">
                            {row.value}
                          </code>
                        </div>
                        {row.copyable && (
                          <CopyButton
                            value={row.value}
                            label={`复制${row.label}`}
                            size="icon-xs"
                          />
                        )}
                      </div>
                    ))}
                  </div>

                  {event.user_agent && (
                    <div className="rounded-lg border border-border/80 bg-card/70 px-3 py-2 text-xs">
                      <div className="text-[11px] text-muted-foreground">
                        客户端 UA
                      </div>
                      <code className="block break-all font-mono text-[11px] text-foreground">
                        {event.user_agent}
                      </code>
                    </div>
                  )}

                  {event.has_non_text_input && (
                    <div className="flex items-center gap-1.5 text-xs text-amber-700 dark:text-amber-300">
                      <ImageIcon className="size-3.5" />
                      含多模态/非文本输入
                    </div>
                  )}
                </div>
              </details>
              </div>
            </div>
          </div>
        )}
      </SheetContent>
    </Sheet>
  );
}
