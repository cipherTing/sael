package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPrometheusMetricsExposition(t *testing.T) {
	store := &fullOpsStore{
		testStore:  &testStore{policy: activePolicy()},
		spooling:   true,
		spoolBytes: 8192,
		spoolLines: 14,
		sessionBlocks: map[string]SessionBlockRecord{
			"sb1": {ID: "sb1", ExpiresAt: time.Now().Add(time.Minute)},
			"sb2": {ID: "sb2", ExpiresAt: time.Now().Add(time.Minute)},
		},
		analyticsResult: &Analytics{
			StepSeconds: 3600,
			FoldedTotal: 5,
			Traffic: []TrafficPoint{
				{Outcome: "clean", Count: 200, ClassifierCalls: 200, ClassifierSumMS: 20000},
				{Outcome: "hit_allowed", Count: 12, ClassifierCalls: 12, ClassifierSumMS: 1800},
				{Outcome: "blocked", Count: 8, ClassifierCalls: 8, ClassifierSumMS: 1200},
				{Outcome: "unreviewed", Count: 3},
			},
			Distributions: []DistributionPoint{
				{Metric: "classifier_ms", Upper: 100, Count: 180},
				{Metric: "classifier_ms", Upper: 300, Count: 40},
			},
		},
	}
	s := New(store, &testClassifier{}, "secret")
	s.ReviewCache = &mockReviewCacheAdmin{status: ReviewCacheStatus{Available: true, Entries: 99, Lookups: 500, Hits: 350}}
	s.inFlightBodyBytes.Store(1024)
	s.markClassifier(nil, false)
	defer s.Close()

	// 1. Direct MetricsHandler (unauthenticated Prometheus scrape on admin listener)
	w := httptest.NewRecorder()
	s.MetricsHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", http.NoBody))
	if w.Code != http.StatusOK {
		t.Fatalf("metrics status=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("unexpected content-type: %q", w.Header().Get("Content-Type"))
	}
	body := w.Body.String()
	for _, want := range []string{
		`# TYPE sael_requests_total gauge`,
		`sael_requests_total{outcome="blocked"} 8`,
		`sael_hits_total 20`,
		`sael_blocks_total 8`,
		`sael_folded_total 5`,
		`sael_classifier_failures_total 3`,
		`sael_review_cache_lookups_total 500`,
		`sael_review_cache_hits_total 350`,
		`sael_review_cache_misses_total 150`,
		`sael_review_cache_entries 99`,
		`sael_classifier_latency_ms{quantile="0.5"} 100`,
		`sael_classifier_latency_ms{quantile="0.95"} 300`,
		`sael_in_flight_body_bytes 1024`,
		`sael_active_session_blocks 2`,
		`sael_spool_active 1`,
		`sael_spool_pending_bytes 8192`,
		`sael_spool_pending_lines 14`,
		`sael_classifier_healthy 1`,
		`sael_go_goroutines `,
		`sael_go_heap_alloc_bytes `,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing metric %q in:\n%s", want, body)
		}
	}

	// 2. /metrics routed via s.admin without session cookie
	w2 := httptest.NewRecorder()
	s.admin(w2, httptest.NewRequest(http.MethodGet, "/metrics", http.NoBody))
	if w2.Code != http.StatusOK || !strings.Contains(w2.Body.String(), "sael_go_goroutines") {
		t.Fatalf("s.admin /metrics failed: %d", w2.Code)
	}

	// 3. Authenticated /admin/metrics also serves metrics
	w3 := adminRequest(t, s, http.MethodGet, "/admin/metrics", "")
	if w3.Code != http.StatusOK || !strings.Contains(w3.Body.String(), "sael_requests_total") {
		t.Fatalf("/admin/metrics failed: %d", w3.Code)
	}

	// 4. POST /metrics returns 405
	w4 := httptest.NewRecorder()
	s.MetricsHandler().ServeHTTP(w4, httptest.NewRequest(http.MethodPost, "/metrics", http.NoBody))
	if w4.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /metrics status=%d, want 405", w4.Code)
	}
}
