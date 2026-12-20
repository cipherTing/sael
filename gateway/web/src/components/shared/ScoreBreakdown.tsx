import { useState } from "react";
import { Check, ChevronDown } from "lucide-react";
import type { Answer, Hit } from "@/api/types";
import { formatPercent } from "@/lib/format";
import { isGradedQuestion, questionMeta, questionName } from "@/lib/questionMeta";
import { cn } from "@/lib/utils";
import { StatusBadge } from "./StatusBadge";

export type ScoreComparison = {
  question: string;
  value?: number;
  record_only?: boolean;
  threshold: number;
  matched: boolean;
};

function formatProbability(value: number): string {
  return formatPercent(value * 100, 1);
}

export function ScoreBreakdown({
  scores,
  hits = [],
  comparisons = [],
  className,
}: {
  scores: Answer[];
  hits?: Hit[];
  comparisons?: ScoreComparison[];
  className?: string;
}) {
  const [expanded, setExpanded] = useState(false);

  const samples: Answer[] = [
    ...scores,
    ...hits
      .filter(
        (hit) =>
          hit.value !== undefined &&
          !scores.some((score) => score.question === hit.question),
      )
      .map((hit) => ({
        question: hit.question,
        value: hit.value!,
        type: isGradedQuestion(hit.question) ? "score" : "noul",
      })),
  ];

  const seen = new Set<string>();
  const rows = samples.flatMap((score) => {
    const max = isGradedQuestion(score.question) ? 3 : 1;
    if (
      !questionMeta[score.question] ||
      seen.has(score.question) ||
      !Number.isFinite(score.value) ||
      score.value < 0 ||
      score.value > max
    ) {
      return [];
    }
    seen.add(score.question);
    const hit = hits.find((item) => item.question === score.question);
    const comparison = comparisons.find(
      (item) => item.question === score.question,
    );
    const rawThreshold = comparison?.threshold ?? hit?.threshold;
    const threshold =
      rawThreshold !== undefined &&
      Number.isFinite(rawThreshold) &&
      rawThreshold >= 0 &&
      rawThreshold <= max
        ? rawThreshold
        : undefined;
    if (threshold === undefined) return [];
    return [
      {
        ...score,
        max,
        threshold,
        matched: score.value > threshold,
        recordOnly: comparison?.record_only ?? hit?.record_only,
      },
    ];
  });

  if (!rows.length) {
    const facts = comparisons.length
      ? comparisons
      : hits.map((hit) => ({ ...hit, matched: true }));
    if (!facts.length) return null;
    return (
      <section className={cn("space-y-3", className)}>
        <div className="flex items-center justify-between">
          <h3 className="text-xs font-semibold tracking-wider text-muted-foreground uppercase">
            条件判定
          </h3>
          <span className="text-xs text-muted-foreground">
            缓存判定，无原始分数
          </span>
        </div>
        <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
          {facts.map((fact) => {
            const graded = isGradedQuestion(fact.question);
            return (
              <article
                key={fact.question}
                className={cn(
                  "rounded-xl border p-3 text-xs",
                  fact.matched
                    ? "border-rose-500/35 bg-rose-500/[0.06]"
                    : "border-border bg-well",
                )}
              >
                <div className="flex items-center justify-between gap-2">
                  <strong className="text-foreground">
                    {questionName(fact.question)}
                  </strong>
                  <StatusBadge
                    tone={fact.matched ? "danger" : "muted"}
                    size="xs"
                    dot={false}
                  >
                    {fact.matched ? "已命中" : "未命中"}
                  </StatusBadge>
                </div>
                <p className="mt-1.5 tabular-nums text-muted-foreground">
                  阈值 &gt;{" "}
                  {graded ? fact.threshold : formatProbability(fact.threshold)}
                </p>
                {fact.matched && fact.record_only !== undefined && (
                  <div className="mt-2">
                    <StatusBadge
                      tone={fact.record_only ? "warn" : "danger"}
                      size="xs"
                    >
                      {fact.record_only ? "仅记录" : "拦截"}
                    </StatusBadge>
                  </div>
                )}
              </article>
            );
          })}
        </div>
      </section>
    );
  }

  const reached = rows.filter((row) => row.matched);
  const below = rows.filter((row) => !row.matched);

  const renderCards = (items: typeof rows) => (
    <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
      {items.map((row) => {
        const probability = row.max === 1;
        const name = questionName(row.question);
        const valuePct = Math.min(100, Math.max(0, (100 * row.value) / row.max));
        const thresholdPct = Math.min(
          100,
          Math.max(0, (100 * row.threshold) / row.max),
        );
        return (
          <article
            key={row.question}
            aria-label={`${name}${probability ? (name.endsWith("风险") ? "概率" : "风险概率") : "评分"}`}
            className={cn(
              "rounded-xl border p-3.5 transition-colors",
              row.matched
                ? "border-rose-500/35 bg-rose-500/[0.06]"
                : "border-border bg-well/70",
            )}
          >
            <div className="flex items-center justify-between gap-2 text-xs">
              <strong className="font-semibold text-foreground">{name}</strong>
              <span className="text-[11px] text-muted-foreground">
                {probability ? "风险概率" : "程度分级"}
              </span>
            </div>

            <div className="mt-2 flex items-baseline justify-between gap-2 tabular-nums">
              <div className="flex items-baseline gap-1">
                <b
                  className={cn(
                    "text-lg font-bold",
                    row.matched
                      ? "text-rose-600 dark:text-rose-400"
                      : "text-foreground",
                  )}
                >
                  {probability ? formatProbability(row.value) : row.value}
                </b>
                {!probability && (
                  <span className="text-xs text-muted-foreground">
                    / {row.max}
                  </span>
                )}
              </div>
              <small className="inline-flex items-center gap-1 text-[11px] text-muted-foreground">
                {row.matched && <Check className="size-3 text-rose-500" />}
                {`> ${probability ? formatProbability(row.threshold) : row.threshold}`}
              </small>
            </div>

            <div
              className="relative mt-2.5 h-2 w-full rounded-full bg-slate-200 dark:bg-slate-800"
              role="img"
              aria-label={
                probability
                  ? `${name} ${formatProbability(row.value)}`
                  : `${name} ${row.value}，原始刻度 0 至 ${row.max}`
              }
            >
              {row.max === 3 && (
                <div className="pointer-events-none absolute inset-0 grid grid-cols-3 divide-x divide-background/70">
                  <span />
                  <span />
                  <span />
                </div>
              )}
              <span
                className={cn(
                  "absolute inset-y-0 left-0 rounded-full",
                  row.matched
                    ? "bg-gradient-to-r from-amber-500 to-rose-500"
                    : "bg-gradient-to-r from-teal-500 to-blue-500",
                )}
                style={{ width: `${valuePct}%` }}
              />
              <span
                className="absolute -top-0.5 h-3 w-0.5 -translate-x-1/2 rounded-full bg-foreground/80"
                aria-label={`${name}阈值 ${probability ? formatProbability(row.threshold) : row.threshold}`}
                style={{ left: `${thresholdPct}%` }}
              />
              <span
                className={cn(
                  "absolute top-1/2 size-2.5 -translate-x-1/2 -translate-y-1/2 rounded-full border-2 border-card shadow-xs",
                  row.matched ? "bg-rose-500" : "bg-teal-400",
                )}
                style={{ left: `${valuePct}%` }}
              />
            </div>

            {row.matched && row.recordOnly !== undefined && (
              <div className="mt-2.5">
                <StatusBadge
                  tone={row.recordOnly ? "warn" : "danger"}
                  size="xs"
                >
                  {row.recordOnly ? "仅记录" : "拦截"}
                </StatusBadge>
              </div>
            )}
          </article>
        );
      })}
    </div>
  );

  return (
    <section className={cn("space-y-3", className)}>
      <div className="flex items-center gap-2">
        <h3 className="text-xs font-semibold tracking-wider text-muted-foreground uppercase">
          达到阈值
        </h3>
        <span className="rounded-full bg-rose-500/12 px-2 py-0.5 text-[11px] font-semibold tabular-nums text-rose-600 dark:text-rose-300">
          {reached.length}
        </span>
      </div>
      {reached.length > 0 && renderCards(reached)}
      {below.length > 0 && (
        <details
          open={expanded}
          onToggle={(event) => setExpanded(event.currentTarget.open)}
          className="group rounded-xl border border-border bg-well/40 p-3"
        >
          <summary className="flex cursor-pointer list-none items-center gap-1.5 text-xs font-medium text-muted-foreground select-none hover:text-foreground">
            <ChevronDown className="size-3.5 transition-transform group-open:rotate-180" />
            <span>其余分数</span>
            <span className="rounded-full bg-secondary px-1.5 py-0.5 text-[11px] tabular-nums text-secondary-foreground">
              {below.length}
            </span>
          </summary>
          <div className="mt-3 space-y-2">
            <h4 className="sr-only">未达到阈值</h4>
            {renderCards(below)}
          </div>
        </details>
      )}
    </section>
  );
}
