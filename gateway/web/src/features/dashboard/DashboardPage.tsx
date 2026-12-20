import { useCallback, useMemo } from "react";
import { useSearchParams } from "react-router";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import {
  getAnalytics,
  getObservedModels,
  getReviewAPIOverview,
  getRiskSources,
  listAlertEvents,
  queryKeys,
} from "@/api/endpoints";
import {
  ErrorState,
  rangeFromQuery,
  rangeQuery,
  requestRange,
  type TimeRangeValue,
} from "@/components/shared";
import { useConsole } from "@/layout/ConsoleContext";
import { groupTraffic, summarize } from "@/lib/analytics";
import { useAutoRefresh } from "@/lib/useAutoRefresh";
import { AnalyticsWidgetsRow } from "./AnalyticsWidgetsRow";
import { DashboardFooterStrip } from "./DashboardFooterStrip";
import { HeroCockpitCard } from "./HeroCockpitCard";
import { RuntimeHealthPanel } from "./RuntimeHealthPanel";
import { ThroughputChart } from "./ThroughputChart";
import {
  deriveAnalyticsGranularity,
  resolveBrowserTimezone,
} from "./dashboardUtils";

export default function DashboardPage() {
  const { policy, runtime, reloadRuntime } = useConsole();
  const [searchParams, setSearchParams] = useSearchParams();

  const endpoint = searchParams.get("endpoint") || "";
  const model = searchParams.get("model") || "";
  const range = useMemo(() => rangeFromQuery(searchParams), [searchParams]);

  // Derive stable serialized query string once so analytics & risk-sources share exact range without double-polling.
  const apiParamsString = useMemo(() => {
    const base = new URLSearchParams();
    for (const key of ["range", "minutes", "start", "end", "endpoint", "model"]) {
      const val = searchParams.get(key);
      if (val) base.set(key, val);
    }
    return requestRange(base).toString();
  }, [searchParams]);

  const analyticsParamsString = useMemo(() => {
    const next = new URLSearchParams(apiParamsString);
    next.set("granularity", deriveAnalyticsGranularity(range.hours));
    next.set("timezone", resolveBrowserTimezone());
    return next.toString();
  }, [apiParamsString, range.hours]);

  const reviewApiParamsString = useMemo(() => {
    const base = new URLSearchParams();
    for (const key of ["range", "minutes", "start", "end"]) {
      const val = searchParams.get(key);
      if (val) base.set(key, val);
    }
    return requestRange(base).toString();
  }, [searchParams]);

  const analyticsQuery = useQuery({
    queryKey: queryKeys.analytics(analyticsParamsString),
    queryFn: ({ signal }) =>
      getAnalytics(new URLSearchParams(analyticsParamsString), { signal }),
    placeholderData: keepPreviousData,
  });

  const riskSourcesQuery = useQuery({
    queryKey: queryKeys.riskSources(apiParamsString),
    queryFn: ({ signal }) =>
      getRiskSources(new URLSearchParams(apiParamsString), { signal }),
    placeholderData: keepPreviousData,
  });

  const observedModelsQuery = useQuery({
    queryKey: queryKeys.models,
    queryFn: ({ signal }) => getObservedModels({ signal }),
    staleTime: 60_000,
  });

  const alertEventsQuery = useQuery({
    queryKey: queryKeys.alertEvents,
    queryFn: ({ signal }) => listAlertEvents({ signal }),
    staleTime: 30_000,
  });

  const reviewApiEnabled = Boolean(policy.review_api_enabled);
  const reviewApiOverviewQuery = useQuery({
    queryKey: queryKeys.reviewAPIOverview(reviewApiParamsString),
    queryFn: ({ signal }) =>
      getReviewAPIOverview(new URLSearchParams(reviewApiParamsString), {
        signal,
      }),
    enabled: reviewApiEnabled,
    placeholderData: keepPreviousData,
  });

  // Single unified auto-refresh trigger for the entire Dashboard.
  const handleRefresh = useCallback(async () => {
    const tasks: Promise<unknown>[] = [
      analyticsQuery.refetch(),
      riskSourcesQuery.refetch(),
      reloadRuntime(),
      alertEventsQuery.refetch(),
    ];
    if (reviewApiEnabled) {
      tasks.push(reviewApiOverviewQuery.refetch());
    }
    await Promise.allSettled(tasks);
  }, [
    analyticsQuery,
    riskSourcesQuery,
    reloadRuntime,
    alertEventsQuery,
    reviewApiEnabled,
    reviewApiOverviewQuery,
  ]);

  const refresh = useAutoRefresh({
    onRefresh: handleRefresh,
    intervalSec: 30,
    storageKey: "sael-dashboard-refresh-sec",
  });

  const analytics = analyticsQuery.data;
  const summary = useMemo(
    () => summarize(analytics?.traffic ?? []),
    [analytics?.traffic],
  );
  const buckets = useMemo(
    () => (analytics ? groupTraffic(analytics) : []),
    [analytics],
  );

  const modelOptions = useMemo(() => {
    const set = new Set<string>();
    for (const m of observedModelsQuery.data?.models ?? []) {
      if (m) set.add(m);
    }
    for (const m of analytics?.models ?? []) {
      if (m) set.add(m);
    }
    if (model) set.add(model);
    return [...set].sort((a, b) => a.localeCompare(b));
  }, [observedModelsQuery.data?.models, analytics?.models, model]);

  const alertEvents = alertEventsQuery.data?.items ?? [];

  const handleRangeChange = useCallback(
    (next: TimeRangeValue) => {
      setSearchParams((prev) => rangeQuery(prev, next), { replace: true });
    },
    [setSearchParams],
  );

  const handleEndpointChange = useCallback(
    (next: string) => {
      setSearchParams(
        (prev) => {
          const updated = new URLSearchParams(prev);
          if (next) updated.set("endpoint", next);
          else updated.delete("endpoint");
          return updated;
        },
        { replace: true },
      );
    },
    [setSearchParams],
  );

  const handleModelChange = useCallback(
    (next: string) => {
      setSearchParams(
        (prev) => {
          const updated = new URLSearchParams(prev);
          if (next) updated.set("model", next);
          else updated.delete("model");
          return updated;
        },
        { replace: true },
      );
    },
    [setSearchParams],
  );

  const isFetching =
    analyticsQuery.isFetching ||
    riskSourcesQuery.isFetching ||
    refresh.isRefreshing;
  const isInitialLoading = analyticsQuery.isPending && !analytics;

  return (
    <div className="space-y-5">
      {/* Row 1: Top Hero Command Cockpit Card */}
      <HeroCockpitCard
        analytics={analytics}
        summary={summary}
        runtime={runtime}
        range={range}
        endpoint={endpoint}
        model={model}
        modelOptions={modelOptions}
        searchParams={searchParams}
        refresh={refresh}
        isFetching={isFetching}
        isLoading={isInitialLoading}
        onRangeChange={handleRangeChange}
        onEndpointChange={handleEndpointChange}
        onModelChange={handleModelChange}
      />

      {analyticsQuery.isError && !analytics && (
        <ErrorState
          error={analyticsQuery.error}
          title="监控统计数据加载失败"
          onRetry={() => void analyticsQuery.refetch()}
        />
      )}

      {/* Row 2: Dependencies & Guardrails (4 cols) + Primary Throughput Trend (8 cols) */}
      <div className="grid grid-cols-1 gap-4 lg:grid-cols-12">
        <div className="lg:col-span-4">
          <RuntimeHealthPanel
            runtime={runtime}
            loading={!runtime && isInitialLoading}
          />
        </div>
        <div className="lg:col-span-8">
          <ThroughputChart
            analytics={analytics}
            buckets={buckets}
            summary={summary}
            searchParams={searchParams}
            loading={isInitialLoading}
          />
        </div>
      </div>

      {/* Row 3: 3-Up Visual Analytics Grid */}
      <AnalyticsWidgetsRow
        analytics={analytics}
        buckets={buckets}
        riskSources={riskSourcesQuery.data}
        searchParams={searchParams}
        loading={isInitialLoading}
      />

      {/* Row 4: Compact Footer Strip (Recent Alerts + Review API Summary) */}
      <DashboardFooterStrip
        alertEvents={alertEvents}
        reviewApiEnabled={reviewApiEnabled}
        reviewApiOverview={reviewApiOverviewQuery.data}
      />
    </div>
  );
}
