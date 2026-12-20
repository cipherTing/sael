package gateway

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"time"
)

// MetricsHandler returns an HTTP handler serving Prometheus text exposition metrics.
func (s *Server) MetricsHandler() http.Handler {
	return http.HandlerFunc(s.serveMetrics)
}

func (s *Server) serveMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	var buf bytes.Buffer
	writeMetric := func(name, mtype, help string, lines ...string) {
		fmt.Fprintf(&buf, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, mtype)
		for _, line := range lines {
			buf.WriteString(line)
			buf.WriteByte('\n')
		}
	}

	// 1. Traffic, hits, blocks, folded, failures, and latency from rolling 24h analytics
	var totalReqs, hitsTotal, blocksTotal, foldedTotal, failuresTotal int64
	outcomeCounts := map[string]int64{}
	var latencyPct LatencyPercentiles
	now := time.Now().UTC()
	if s.Store != nil {
		if analytics, err := s.Store.Analytics(ctx, AnalyticsFilter{
			Since:       now.Add(-24 * time.Hour),
			Until:       now,
			Granularity: "1h",
			Timezone:    "UTC",
		}); err == nil {
			enrichAnalytics(&analytics)
			foldedTotal = analytics.FoldedTotal
			if analytics.LatencyPercentiles != nil {
				latencyPct = *analytics.LatencyPercentiles
			}
			for _, p := range analytics.Traffic {
				totalReqs += p.Count
				outcomeCounts[p.Outcome] += p.Count
				switch p.Outcome {
				case "hit_allowed":
					hitsTotal += p.Count
				case "blocked":
					hitsTotal += p.Count
					blocksTotal += p.Count
				case "session_blocked":
					blocksTotal += p.Count
				case "unreviewed":
					failuresTotal += p.Count
				}
			}
			for _, e := range analytics.Errors {
				if failuresTotal == 0 {
					failuresTotal += e.Count
				}
			}
		}
	}

	reqLines := make([]string, 0, len(outcomeCounts)+1)
	if len(outcomeCounts) == 0 {
		reqLines = append(reqLines, `sael_requests_total{outcome="none"} 0`)
	} else {
		outcomes := make([]string, 0, len(outcomeCounts))
		for k := range outcomeCounts {
			outcomes = append(outcomes, k)
		}
		slices.Sort(outcomes)
		for _, outcome := range outcomes {
			reqLines = append(reqLines, fmt.Sprintf(`sael_requests_total{outcome="%s"} %d`, promEscapeLabel(outcome), outcomeCounts[outcome]))
		}
	}
	writeMetric("sael_requests_total", "gauge", "Gateway monitored requests over the last 24h by outcome.", reqLines...)
	writeMetric("sael_requests_24h_total", "gauge", "Total monitored requests over the last 24h.", fmt.Sprintf("sael_requests_24h_total %d", totalReqs))
	writeMetric("sael_hits_total", "gauge", "Policy hit requests over the last 24h.", fmt.Sprintf("sael_hits_total %d", hitsTotal))
	writeMetric("sael_blocks_total", "gauge", "Blocked requests over the last 24h.", fmt.Sprintf("sael_blocks_total %d", blocksTotal))
	writeMetric("sael_folded_total", "gauge", "Head-tail folded over-length requests over the last 24h.", fmt.Sprintf("sael_folded_total %d", foldedTotal))
	writeMetric("sael_classifier_failures_total", "gauge", "Classifier failure/unreviewed requests over the last 24h.", fmt.Sprintf("sael_classifier_failures_total %d", failuresTotal))

	writeMetric("sael_classifier_latency_ms", "gauge", "Classifier latency quantiles in milliseconds over the last 24h.",
		fmt.Sprintf(`sael_classifier_latency_ms{quantile="0.5"} %d`, latencyPct.P50),
		fmt.Sprintf(`sael_classifier_latency_ms{quantile="0.95"} %d`, latencyPct.P95),
		fmt.Sprintf(`sael_classifier_latency_ms{quantile="0.99"} %d`, latencyPct.P99),
	)
	writeMetric("sael_classifier_latency_avg_ms", "gauge", "Average classifier latency in milliseconds over the last 24h.", fmt.Sprintf("sael_classifier_latency_avg_ms %d", latencyPct.Avg))
	writeMetric("sael_classifier_latency_max_ms", "gauge", "Maximum classifier latency bucket in milliseconds over the last 24h.", fmt.Sprintf("sael_classifier_latency_max_ms %d", latencyPct.Max))

	// 2. Review cache metrics
	var cacheLookups, cacheHits, cacheMisses, cacheEntries int64
	if admin, ok := s.ReviewCache.(ReviewCacheAdmin); ok {
		if status, err := admin.Status(ctx); err == nil {
			cacheLookups = status.Lookups
			cacheHits = status.Hits
			if cacheLookups >= cacheHits {
				cacheMisses = cacheLookups - cacheHits
			}
			cacheEntries = status.Entries
		}
	}
	writeMetric("sael_review_cache_lookups_total", "counter", "Total review cache lookups.", fmt.Sprintf("sael_review_cache_lookups_total %d", cacheLookups))
	writeMetric("sael_review_cache_hits_total", "counter", "Total review cache hits.", fmt.Sprintf("sael_review_cache_hits_total %d", cacheHits))
	writeMetric("sael_review_cache_misses_total", "counter", "Total review cache misses.", fmt.Sprintf("sael_review_cache_misses_total %d", cacheMisses))
	writeMetric("sael_review_cache_entries", "gauge", "Current number of keys in the review cache.", fmt.Sprintf("sael_review_cache_entries %d", cacheEntries))

	// 3. Guardrails, WebSocket, in-flight bytes
	g := s.collectGuardrails()
	writeMetric("sael_ws_active_connections", "gauge", "Active proxied WebSocket connections.", fmt.Sprintf("sael_ws_active_connections %d", g.WSActiveConns))
	writeMetric("sael_in_flight_body_bytes", "gauge", "Currently reserved in-flight request body bytes.", fmt.Sprintf("sael_in_flight_body_bytes %d", g.InFlightBodyBytes))
	writeMetric("sael_max_in_flight_body_bytes", "gauge", "Maximum allowed in-flight request body bytes.", fmt.Sprintf("sael_max_in_flight_body_bytes %d", g.MaxInFlightBodyBytes))
	writeMetric("sael_async_review_active", "gauge", "Currently running asynchronous non-blocking review workers.", fmt.Sprintf("sael_async_review_active %d", g.ReviewActive))
	writeMetric("sael_review_api_active", "gauge", "Currently active /v1/moderations requests.", fmt.Sprintf("sael_review_api_active %d", g.ReviewAPIActive))

	// 4. Session blocks
	var activeBlocks int
	if counter, ok := s.Store.(SessionBlockCounter); ok {
		if n, err := counter.CountSessionBlocks(ctx); err == nil {
			activeBlocks = n
		}
	} else if sb, ok := s.Store.(SessionBlockAdminStore); ok {
		if items, err := sb.ListSessionBlocks(ctx); err == nil {
			activeBlocks = len(items)
		}
	}
	writeMetric("sael_active_session_blocks", "gauge", "Number of currently frozen sessions.", fmt.Sprintf("sael_active_session_blocks %d", activeBlocks))

	// 5. Outage spool metrics
	var spoolActive int
	var spoolBytes, spoolLines int64
	if sp, ok := s.Store.(SpoolStatusProvider); ok {
		spooling, b, l := sp.SpoolStatus()
		if spooling {
			spoolActive = 1
		}
		spoolBytes = b
		spoolLines = l
	}
	writeMetric("sael_spool_active", "gauge", "Whether local outage spool fallback is active (1=yes, 0=no).", fmt.Sprintf("sael_spool_active %d", spoolActive))
	writeMetric("sael_spool_pending_bytes", "gauge", "Pending bytes in local outage spool files.", fmt.Sprintf("sael_spool_pending_bytes %d", spoolBytes))
	writeMetric("sael_spool_pending_lines", "gauge", "Pending lines in local outage spool files.", fmt.Sprintf("sael_spool_pending_lines %d", spoolLines))

	// 6. Classifier runtime state
	s.statusMu.Lock()
	clsState := s.classifierState
	s.statusMu.Unlock()
	clsHealthy := -1
	switch clsState {
	case "ok":
		clsHealthy = 1
	case "error":
		clsHealthy = 0
	}
	writeMetric("sael_classifier_healthy", "gauge", "Classifier health status (1=ok, 0=error, -1=not_checked).", fmt.Sprintf("sael_classifier_healthy %d", clsHealthy))

	// 7. Go runtime goroutines & heap stats
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	writeMetric("sael_go_goroutines", "gauge", "Current number of Go goroutines.", fmt.Sprintf("sael_go_goroutines %d", runtime.NumGoroutine()))
	writeMetric("sael_go_heap_alloc_bytes", "gauge", "Bytes of allocated heap objects.", fmt.Sprintf("sael_go_heap_alloc_bytes %d", ms.HeapAlloc))
	writeMetric("sael_go_heap_inuse_bytes", "gauge", "Bytes in in-use heap spans.", fmt.Sprintf("sael_go_heap_inuse_bytes %d", ms.HeapInuse))
	writeMetric("sael_go_mem_limit_bytes", "gauge", "Configured Go memory limit in bytes (0 if unset).", fmt.Sprintf("sael_go_mem_limit_bytes %d", g.GoMemLimitBytes))

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(buf.Bytes())
}

func promEscapeLabel(v string) string {
	r := strings.NewReplacer(`\`, `\\`, "\n", `\n`, `"`, `\"`)
	return r.Replace(v)
}
