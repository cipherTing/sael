package classifier

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cipherTing/sael/gateway/internal/gateway"
	"github.com/cipherTing/sael/gateway/internal/policy"
	"github.com/cipherTing/sael/sdk"
)

func TestModerationCatalogMatchesPolicyQuestions(t *testing.T) {
	keys := make([]string, 0, len(policy.Questions))
	for _, q := range policy.Questions {
		keys = append(keys, q.Key)
	}
	selected, err := selectModerationQuestions(keys)
	if err != nil {
		t.Fatalf("selectModerationQuestions failed: %v", err)
	}
	if err := sdk.ValidateQuestions(selected); err != nil {
		t.Fatalf("sdk.ValidateQuestions failed: %v", err)
	}
	if len(selected) != len(policy.Questions) {
		t.Fatalf("catalog size=%d, want %d", len(selected), len(policy.Questions))
	}
	for _, q := range policy.Questions {
		sq, ok := selected[q.Key]
		if !ok {
			t.Fatalf("missing question %q", q.Key)
		}
		if sq.QuestionType() != q.Type {
			t.Fatalf("question %q type=%q, want %q", q.Key, sq.QuestionType(), q.Type)
		}
	}
	if _, err := selectModerationQuestions(nil); err == nil {
		t.Fatal("empty question slice must fail")
	}
	if _, err := selectModerationQuestions([]string{"unknown_key"}); err == nil {
		t.Fatal("unknown question key must fail")
	}
	if _, err := selectModerationQuestions([]string{"cyber_abuse", "cyber_abuse"}); err == nil {
		t.Fatal("duplicate question key must fail")
	}
}

func TestInProcessCheckConfiguredEvaluatesSubsetAndMapsAnswers(t *testing.T) {
	var gotAuth string
	var gotBody struct {
		Model     string                     `json:"model"`
		State     string                     `json:"state"`
		Questions map[string]json.RawMessage `json:"questions"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/systemone" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"model": "jev-2026-01",
			"answers": {
				"cyber_abuse": {"type": "noul", "noul": 0.91},
				"gore": {"type": "score", "score": 2.25, "confidence": 0.88}
			}
		}`))
	}))
	defer srv.Close()

	c := NewInProcess()
	defer c.Close()
	if c.Mode() != "in_process" {
		t.Fatalf("Mode()=%q, want in_process", c.Mode())
	}
	if _, err := c.Check(context.Background(), "hello"); err == nil {
		t.Fatal("unconfigured Check must require saved settings")
	}

	cfg := gateway.JevConfig{
		BaseURL:   srv.URL,
		APIKey:    "sk-prod-secret",
		Model:     "jev-latest",
		TimeoutMS: 2000,
	}
	answers, err := c.CheckConfigured(context.Background(), "check this text", cfg, []string{"cyber_abuse", "gore"})
	if err != nil {
		t.Fatalf("CheckConfigured failed: %v", err)
	}
	if gotAuth != "Bearer sk-prod-secret" || gotBody.Model != "jev-latest" || gotBody.State != "check this text" || len(gotBody.Questions) != 2 {
		t.Fatalf("unexpected request: auth=%q body=%+v", gotAuth, gotBody)
	}
	byKey := map[string]policy.Answer{}
	for _, a := range answers {
		byKey[a.Question] = a
	}
	if byKey["cyber_abuse"].Value != 0.91 || byKey["cyber_abuse"].Type != "noul" || byKey["gore"].Value != 2.25 || byKey["gore"].Type != "score" {
		t.Fatalf("unexpected answers: %+v", answers)
	}
}

func TestInProcessClientPoolIsolatesDraftTestsFromProduction(t *testing.T) {
	c := NewInProcess()
	defer c.Close()

	prodCfg := gateway.JevConfig{
		BaseURL:   "https://prod.jev.example/v1",
		APIKey:    "sk-prod",
		Model:     "jev-prod",
		TimeoutMS: 5000,
	}
	prodClient, err := c.clientFor(prodCfg, 5*time.Second)
	if err != nil {
		t.Fatalf("prod clientFor: %v", err)
	}
	sameProd, err := c.clientFor(prodCfg, 5*time.Second)
	if err != nil || sameProd != prodClient {
		t.Fatal("same (baseURL, apiKey, model, timeout) did not reuse pooled client")
	}

	// Changing timeout creates a distinct pooled client without evicting production.
	diffTimeout, err := c.clientFor(prodCfg, 9*time.Second)
	if err != nil || diffTimeout == prodClient {
		t.Fatal("different timeout must use a distinct pool key")
	}

	// Simulate many /admin/jev/test draft connections while production stays active.
	for i := 0; i < maxInProcessClientPool+20; i++ {
		if i%10 == 0 {
			// Touch production client so LRU keeps it hot.
			got, err := c.clientFor(prodCfg, 5*time.Second)
			if err != nil || got != prodClient {
				t.Fatalf("iteration %d: draft test evicted production client", i)
			}
		}
		draft := gateway.JevConfig{
			BaseURL:   "https://draft.example/v1",
			APIKey:    "sk-draft-" + string(rune('a'+i%26)) + "-" + time.Duration(i).String(),
			Model:     "jev-draft",
			TimeoutMS: 2000,
		}
		if _, err := c.clientFor(draft, 2*time.Second); err != nil {
			t.Fatalf("draft %d clientFor failed: %v", i, err)
		}
	}

	// Production client must still be in the pool untouched, and pool must remain bounded.
	gotProd, err := c.clientFor(prodCfg, 5*time.Second)
	if err != nil || gotProd != prodClient {
		t.Fatal("production client was evicted by draft test connections")
	}
	c.mu.RLock()
	poolSize := len(c.pool)
	c.mu.RUnlock()
	if poolSize > maxInProcessClientPool {
		t.Fatalf("pool size %d exceeded bound %d", poolSize, maxInProcessClientPool)
	}
}

func TestInProcessHotPathDisablesRetries(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				if status == http.StatusTooManyRequests {
					w.Header().Set("Retry-After", "0")
				}
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":{"message":"overloaded"}}`))
			}))
			defer srv.Close()

			c := NewInProcess()
			defer c.Close()
			_, err := c.CheckConfigured(context.Background(), "prompt", gateway.JevConfig{
				BaseURL:   srv.URL,
				APIKey:    "sk-test",
				Model:     "jev-latest",
				TimeoutMS: 2000,
			}, []string{"cyber_abuse"})
			if err == nil {
				t.Fatalf("status %d must return error", status)
			}
			if got := hits.Load(); got != 1 {
				t.Fatalf("status %d triggered %d requests, want exactly 1 (MaxRetries=0)", status, got)
			}
		})
	}
}

func TestInProcessMapsTimeoutCancelDecodeAndUnavailableErrors(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(500 * time.Millisecond):
			case <-r.Context().Done():
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		c := NewInProcess()
		defer c.Close()
		_, err := c.CheckConfigured(context.Background(), "slow", gateway.JevConfig{
			BaseURL: srv.URL, APIKey: "sk-test", Model: "jev", TimeoutMS: 60,
		}, []string{"cyber_abuse"})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded, got %v", err)
		}
	})

	t.Run("canceled", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		defer srv.Close()

		c := NewInProcess()
		defer c.Close()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := c.CheckConfigured(ctx, "canceled", gateway.JevConfig{
			BaseURL: srv.URL, APIKey: "sk-test", Model: "jev", TimeoutMS: 1000,
		}, []string{"cyber_abuse"})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	})

	t.Run("invalid_response", func(t *testing.T) {
		for _, body := range []string{`not-json`, `{"answers":{}}`, `{"answers":{"cyber_abuse":{"type":"score","score":1.0}}}`} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(body))
			}))
			c := NewInProcess()
			_, err := c.CheckConfigured(context.Background(), "bad", gateway.JevConfig{
				BaseURL: srv.URL, APIKey: "sk-test", Model: "jev", TimeoutMS: 1000,
			}, []string{"cyber_abuse"})
			c.Close()
			srv.Close()
			if !errors.Is(err, gateway.ErrInvalidClassifierResponse) {
				t.Fatalf("body=%q: expected ErrInvalidClassifierResponse, got %v", body, err)
			}
		}
	})
}

func TestInProcessConcurrentSafety(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"answers":{"cyber_abuse":{"type":"noul","noul":0.1}}}`))
	}))
	defer srv.Close()

	c := NewInProcess()
	defer c.Close()

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			key := "sk-prod"
			if id%4 == 0 {
				key = "sk-draft-" + string(rune('A'+id))
			}
			answers, err := c.CheckConfigured(context.Background(), "concurrent", gateway.JevConfig{
				BaseURL: srv.URL, APIKey: key, Model: "jev", TimeoutMS: 2000,
			}, []string{"cyber_abuse"})
			if err != nil || len(answers) != 1 || answers[0].Value != 0.1 {
				t.Errorf("worker %d failed: answers=%+v err=%v", id, answers, err)
			}
		}(i)
	}
	wg.Wait()
}
