package gateway

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUnversionedRoutesAreModeratedAndPreserveActualEndpoint(t *testing.T) {
	cases := []struct {
		name     string
		path     string
		body     string
		protocol string
	}{
		{"responses", "/responses", `{"model":"gpt-6.2-sol","input":"danger"}`, "openai_responses"},
		{"codex_responses", "/backend-api/codex/responses", `{"model":"gpt-6.2-sol","input":"danger"}`, "openai_responses"},
		{"chat", "/chat/completions", `{"model":"deepseek-flash","messages":[{"role":"user","content":"danger"}]}`, "openai_chat"},
		{"images_gen", "/images/generations", `{"model":"gpt-image-2","prompt":"danger"}`, "openai_images_generations"},
		{"images_edits", "/images/edits", `{"model":"gpt-image-2","prompt":"danger"}`, "openai_images_edits"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &testClassifier{answers: fullAnswers(map[string]float64{"cyber_abuse": 0.9})}
			s, store, calls := makeServer(t, activePolicy(), c)
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer test-key")
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			s.ServeHTTP(w, req)
			if w.Code != http.StatusForbidden || *calls != 0 || c.calls != 1 {
				t.Fatalf("path=%s status=%d upstream=%d classifier=%d body=%s", tc.path, w.Code, *calls, c.calls, w.Body.String())
			}
			if len(store.events) != 1 || store.events[0].Endpoint != tc.path || store.events[0].Protocol != tc.protocol {
				t.Fatalf("unexpected events: %+v", store.events)
			}
		})
	}
}

func TestUnversionedImagesEditsMultipartModerated(t *testing.T) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("model", "gpt-image-2")
	_ = mw.WriteField("prompt", "danger")
	_ = mw.Close()

	c := &testClassifier{answers: fullAnswers(map[string]float64{"cyber_abuse": 0.9})}
	s, store, calls := makeServer(t, activePolicy(), c)
	req := httptest.NewRequest(http.MethodPost, "/images/edits", bytes.NewReader(body.Bytes()))
	req.Header.Set("Authorization", "Bearer test-key")
	req.Header.Set("Content-Type", mw.FormDataContentType())
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden || *calls != 0 || c.calls != 1 || len(store.events) != 1 || store.events[0].Endpoint != "/images/edits" {
		t.Fatalf("status=%d upstream=%d classifier=%d events=%+v", w.Code, *calls, c.calls, store.events)
	}
}

func TestWSMonitoredProtocolSupportsUnversionedAliases(t *testing.T) {
	for _, p := range []string{"/v1/responses", "/responses", "/backend-api/codex/responses"} {
		if got := wsMonitoredProtocol(p); got != "openai_responses" {
			t.Fatalf("wsMonitoredProtocol(%q) = %q, want openai_responses", p, got)
		}
	}
	if got := wsMonitoredProtocol("/v1/chat/completions"); got != "" {
		t.Fatalf("wsMonitoredProtocol(/v1/chat/completions) = %q, want empty", got)
	}
}

func TestGeminiGoogleAuthModelRoutingAndBlockEnvelope(t *testing.T) {
	p := activePolicy()
	p.Scenes[0].Models = []string{"gemini-4-neon"}

	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"candidates":[]}`))
	}))
	defer upstream.Close()

	c := &testClassifier{answers: fullAnswers(map[string]float64{"cyber_abuse": 0.9})}
	store := &securityTestStore{
		testStore: &testStore{policy: p, upstream: UpstreamConfig{BaseURL: upstream.URL}},
		keys:      map[string]bool{},
	}
	s := New(store, c, "test")
	defer s.Close()

	const geminiPath = "/v1beta/models/gemini-4-neon:streamGenerateContent?alt=sse"
	const payload = `{"contents":[{"role":"user","parts":[{"text":"danger"}]}]}`

	// 1. Cold turn with x-goog-api-key learns trusted credential.
	r1 := httptest.NewRequest(http.MethodPost, geminiPath, strings.NewReader(payload))
	r1.Header.Set("Content-Type", "application/json")
	r1.Header.Set("x-goog-api-key", "sk-gemini-test")
	w1 := httptest.NewRecorder()
	s.ServeHTTP(w1, r1)
	if w1.Code != http.StatusOK || upstreamCalls != 1 || c.calls != 0 {
		t.Fatalf("cold turn status=%d upstream=%d clf=%d", w1.Code, upstreamCalls, c.calls)
	}

	// 2. Second turn with x-goog-api-key matches model "gemini-4-neon" and blocks with Google error envelope.
	r2 := httptest.NewRequest(http.MethodPost, geminiPath, strings.NewReader(payload))
	r2.Header.Set("Content-Type", "application/json")
	r2.Header.Set("x-goog-api-key", "sk-gemini-test")
	w2 := httptest.NewRecorder()
	s.ServeHTTP(w2, r2)
	if w2.Code != http.StatusForbidden || upstreamCalls != 1 || c.calls != 1 {
		t.Fatalf("second turn status=%d upstream=%d clf=%d body=%s", w2.Code, upstreamCalls, c.calls, w2.Body.String())
	}
	if w2.Header().Get("X-Sael-Blocked") != "prompt_guard" {
		t.Fatalf("missing X-Sael-Blocked header: %v", w2.Header())
	}
	var env struct {
		Error struct {
			Code    int    `json:"code"`
			Status  string `json:"status"`
			Message string `json:"message"`
			Details []struct {
				Reason string `json:"reason"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w2.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal google error: %v body=%s", err, w2.Body.String())
	}
	if env.Error.Code != 403 || env.Error.Status != "PERMISSION_DENIED" || len(env.Error.Details) == 0 || env.Error.Details[0].Reason != "prompt_guard_blocked" {
		t.Fatalf("unexpected google block envelope: %+v", env)
	}

	// 3. Query ?key= also extracts the same learned credential on Gemini path.
	r3 := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-4-neon:generateContent?key=sk-gemini-test", strings.NewReader(payload))
	r3.Header.Set("Content-Type", "application/json")
	w3 := httptest.NewRecorder()
	s.ServeHTTP(w3, r3)
	if w3.Code != http.StatusForbidden || upstreamCalls != 1 || c.calls != 2 {
		t.Fatalf("query key turn status=%d upstream=%d clf=%d", w3.Code, upstreamCalls, c.calls)
	}

	// 4. Non-generation :countTokens passes straight through without moderation.
	r4 := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-4-neon:countTokens", strings.NewReader(payload))
	r4.Header.Set("Content-Type", "application/json")
	r4.Header.Set("x-goog-api-key", "sk-gemini-test")
	w4 := httptest.NewRecorder()
	s.ServeHTTP(w4, r4)
	if w4.Code != http.StatusOK || upstreamCalls != 2 || c.calls != 2 {
		t.Fatalf("countTokens status=%d upstream=%d clf=%d", w4.Code, upstreamCalls, c.calls)
	}
}
