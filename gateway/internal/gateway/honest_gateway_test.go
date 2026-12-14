package gateway

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cipherTing/sael/gateway/internal/policy"
)

type errBodyReader struct {
	err error
}

func (e errBodyReader) Read([]byte) (int, error) { return 0, e.err }
func (e errBodyReader) Close() error             { return nil }

type timeoutError struct{ msg string }

func (e timeoutError) Error() string   { return e.msg }
func (e timeoutError) Timeout() bool   { return true }
func (e timeoutError) Temporary() bool { return true }

type blockingClassifier struct {
	started chan struct{}
	release chan struct{}
	calls   int
}

func (c *blockingClassifier) Check(ctx context.Context, _ string) ([]policy.Answer, error) {
	c.calls++
	close(c.started)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.release:
		return fullAnswers(nil), nil
	}
}

type cancelObservingStore struct {
	*testStore
	onSampleRate func()
	eventMu      sync.Mutex
	eventCtxErrs []error
}

func (s *cancelObservingStore) KeySampleRate(ctx context.Context, id string) (int, error) {
	if s.onSampleRate != nil {
		s.onSampleRate()
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	return s.testStore.KeySampleRate(ctx, id)
}

func (s *cancelObservingStore) WriteEvent(ctx context.Context, e Event) error {
	s.eventMu.Lock()
	s.eventCtxErrs = append(s.eventCtxErrs, ctx.Err())
	s.eventMu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return s.testStore.WriteEvent(ctx, e)
}

func TestForwardErrorHandlerHonestAttribution(t *testing.T) {
	t.Run("client_truncated_body_returns_400_not_502", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
		}))
		defer up.Close()
		s := New(&testStore{policy: policy.Policy{}, upstream: UpstreamConfig{BaseURL: up.URL}}, nil, "secret")
		defer s.Close()

		req := httptest.NewRequest(http.MethodPost, "/v1/files", errBodyReader{err: io.ErrUnexpectedEOF})
		req.ContentLength = 1024
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status=%d body=%q, want 400 (not 502)", w.Code, w.Body.String())
		}
	})

	t.Run("client_body_timeout_returns_408_not_502", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
		}))
		defer up.Close()
		s := New(&testStore{policy: policy.Policy{}, upstream: UpstreamConfig{BaseURL: up.URL}}, nil, "secret")
		defer s.Close()

		req := httptest.NewRequest(http.MethodPost, "/v1/files", errBodyReader{err: timeoutError{"read timeout"}})
		req.ContentLength = 1024
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusRequestTimeout {
			t.Fatalf("status=%d body=%q, want 408", w.Code, w.Body.String())
		}
	})

	t.Run("upstream_eof_returns_502", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hj, ok := w.(http.Hijacker)
			if !ok {
				return
			}
			conn, _, err := hj.Hijack()
			if err == nil {
				_ = conn.Close()
			}
		}))
		defer up.Close()
		s := New(&testStore{policy: policy.Policy{}, upstream: UpstreamConfig{BaseURL: up.URL}}, nil, "secret")
		defer s.Close()

		req := httptest.NewRequest(http.MethodPost, "/v1/files", strings.NewReader("ok"))
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusBadGateway {
			t.Fatalf("status=%d body=%q, want 502", w.Code, w.Body.String())
		}
	})

	t.Run("upstream_timeout_returns_504", func(t *testing.T) {
		release := make(chan struct{})
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-release
		}))
		defer func() {
			close(release)
			up.Close()
		}()
		s := New(&testStore{policy: policy.Policy{}, upstream: UpstreamConfig{BaseURL: up.URL}}, nil, "secret")
		s.transport.ResponseHeaderTimeout = 40 * time.Millisecond
		defer s.Close()

		req := httptest.NewRequest(http.MethodGet, "/v1/models", http.NoBody)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusGatewayTimeout {
			t.Fatalf("status=%d body=%q, want 504", w.Code, w.Body.String())
		}
	})

	t.Run("client_cancel_returns_499_outside_http_server_not_502_or_200", func(t *testing.T) {
		release := make(chan struct{})
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-release
		}))
		defer func() {
			close(release)
			up.Close()
		}()
		s := New(&testStore{policy: policy.Policy{}, upstream: UpstreamConfig{BaseURL: up.URL}}, nil, "secret")
		defer s.Close()

		ctx, cancel := context.WithCancel(context.Background())
		req := httptest.NewRequest(http.MethodGet, "/v1/models", http.NoBody).WithContext(ctx)
		go func() {
			time.Sleep(25 * time.Millisecond)
			cancel()
		}()
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != statusClientClosedRequest {
			t.Fatalf("status=%d body=%q, want %d (not 200 or 502)", w.Code, w.Body.String(), statusClientClosedRequest)
		}
	})

	t.Run("client_cancel_under_http_server_aborts_without_implicit_200", func(t *testing.T) {
		clf := &blockingClassifier{started: make(chan struct{}), release: make(chan struct{})}
		defer close(clf.release)
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(201) }))
		defer up.Close()
		s := New(&testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}}, clf, "secret")
		defer s.Close()

		ctx, cancel := context.WithCancel(context.Background())
		req := authorizedRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hello"}]}`))
		req = req.WithContext(context.WithValue(ctx, http.ServerContextKey, &http.Server{}))
		go func() {
			<-clf.started
			cancel()
		}()

		w := httptest.NewRecorder()
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			s.ServeHTTP(w, req)
		}()
		recoveredErr, ok := recovered.(error)
		if !ok || !errors.Is(recoveredErr, http.ErrAbortHandler) {
			t.Fatalf("expected panic(http.ErrAbortHandler), got recovered=%v status=%d", recovered, w.Code)
		}
	})
}

func TestNonBlockingCancelSkipsAsyncJevAndWriteEventDetachesCancel(t *testing.T) {
	t.Run("non_blocking_client_cancel_does_not_spawn_jev", func(t *testing.T) {
		p := activePolicy()
		p.Scenes[0].Action = policy.Allow
		p.Scenes[0].ReviewMode = policy.NonBlocking
		p.Scenes[0].Conditions[0].RecordOnly = true

		ctx, cancel := context.WithCancel(context.Background())
		c := &testClassifier{answers: fullAnswers(nil)}
		base := &testStore{policy: p}
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
		defer up.Close()
		base.upstream = UpstreamConfig{BaseURL: up.URL}

		st := &cancelObservingStore{
			testStore:    base,
			onSampleRate: cancel,
		}
		s := New(st, c, "secret")
		defer s.Close()

		req := authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-6.3-astra","input":"hello"}`)).WithContext(ctx)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		s.reviewWG.Wait()

		if w.Code != statusClientClosedRequest {
			t.Fatalf("status=%d, want %d", w.Code, statusClientClosedRequest)
		}
		if c.calls != 0 {
			t.Fatalf("dead client spawned async Jev review: calls=%d", c.calls)
		}
		if len(base.counts) != 0 {
			t.Fatalf("dead client recorded bogus counts: %+v", base.counts)
		}
	})

	t.Run("writeEvent_detaches_canceled_request_context", func(t *testing.T) {
		base := &testStore{policy: activePolicy()}
		st := &cancelObservingStore{testStore: base}
		s := New(st, nil, "secret")
		defer s.Close()

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		s.writeEvent(ctx, Event{ID: "ev-1", RequestID: "req-1", Kind: "hit"})
		if len(base.events) != 1 {
			t.Fatalf("expected audit event persisted despite canceled ctx, got %d (ctxErrs=%v)", len(base.events), st.eventCtxErrs)
		}
	})
}

func TestMultipartInvalidRequestReturnsHonestError(t *testing.T) {
	s, _, calls := makeServer(t, activePolicy(), &testClassifier{})
	req := authorizedRequest(http.MethodPost, "/v1/images/edits", strings.NewReader("not-multipart"))
	req.Header.Set("Content-Type", "multipart/form-data")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest || *calls != 0 {
		t.Fatalf("status=%d calls=%d body=%q", w.Code, *calls, w.Body.String())
	}
	if !strings.Contains(strings.ToLower(w.Body.String()), "multipart") || strings.Contains(w.Body.String(), "JSON") {
		t.Fatalf("expected honest multipart error, got %q", w.Body.String())
	}
}

func TestWSHandshakeDialTimeoutAndCancelHonestStatus(t *testing.T) {
	t.Run("dial_timeout_returns_504", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		// Accept TCP connection and stall without responding.
		go func() {
			conn, err := ln.Accept()
			if err == nil {
				time.Sleep(500 * time.Millisecond)
				_ = conn.Close()
			}
		}()

		s := New(&testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: "http://" + ln.Addr().String()}}, &testClassifier{}, "secret")
		s.wsDialTimeout = 40 * time.Millisecond
		defer s.Close()

		req := httptest.NewRequest(http.MethodGet, "/v1/responses", http.NoBody)
		req.Header.Set("Authorization", "Bearer test-key")
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Version", "13")
		req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusGatewayTimeout {
			t.Fatalf("status=%d body=%q, want 504", w.Code, w.Body.String())
		}
	})

	t.Run("client_cancel_during_dial_returns_499_not_502", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		go func() {
			conn, err := ln.Accept()
			if err == nil {
				time.Sleep(500 * time.Millisecond)
				_ = conn.Close()
			}
		}()

		s := New(&testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: "http://" + ln.Addr().String()}}, &testClassifier{}, "secret")
		s.wsDialTimeout = 2 * time.Second
		defer s.Close()

		ctx, cancel := context.WithCancel(context.Background())
		req := httptest.NewRequest(http.MethodGet, "/v1/responses", http.NoBody).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer test-key")
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Version", "13")
		req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		go func() {
			time.Sleep(30 * time.Millisecond)
			cancel()
		}()
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != statusClientClosedRequest {
			t.Fatalf("status=%d body=%q, want %d", w.Code, w.Body.String(), statusClientClosedRequest)
		}
	})
}

func TestMultiHeaderXForwardedFor(t *testing.T) {
	s := New(&testStore{}, nil, "secret")
	defer s.Close()
	s.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	r := httptest.NewRequest(http.MethodGet, "/v1/models", http.NoBody)
	r.RemoteAddr = "10.0.0.2:1234"
	r.Header.Add("X-Forwarded-For", "1.1.1.1")
	r.Header.Add("X-Forwarded-For", "203.0.113.9")
	if got := s.clientIP(r); got != "203.0.113.9" {
		t.Fatalf("clientIP = %q, want 203.0.113.9", got)
	}
}

func TestAdminMaxBytesReturns413(t *testing.T) {
	st := &testStore{
		policy:        activePolicy(),
		adminSessions: map[string]time.Time{},
	}
	s := New(st, &testClassifier{}, "secret")
	st.adminSessions[s.adminSessionID("tok")] = time.Now().Add(time.Hour)
	s.MaxBodyBytes = 16
	defer s.Close()

	// Use chunked body (ContentLength = -1) so limitBody relies on MaxBytesReader during json.Decode.
	big := strings.Repeat("a", 64)
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodPut, "/admin/upstream", `{"base_url":"https://` + big + `"}`},
		{http.MethodPut, "/admin/jev", `{"base_url":"https://` + big + `"}`},
		{http.MethodPatch, "/admin/policy", `{"block_message":"` + big + `"}`},
		{http.MethodPost, "/admin/policy/test", `{"text":"` + big + `"}`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.ContentLength = -1
			req.AddCookie(&http.Cookie{Name: "sael_session", Value: "tok"})
			w := httptest.NewRecorder()
			s.AdminHandler().ServeHTTP(w, req)
			if w.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("%s %s status=%d body=%q, want 413", tc.method, tc.path, w.Code, w.Body.String())
			}
		})
	}
}

func TestXRequestIDNoDuplicationAndSaelHeader(t *testing.T) {
	t.Run("forwarded_preserves_single_upstream_id_and_sets_sael_id", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Request-Id", "up-uuid-123")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer up.Close()
		s := New(&testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}}, &testClassifier{answers: fullAnswers(nil)}, "secret")
		defer s.Close()

		w := httptest.NewRecorder()
		s.ServeHTTP(w, authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"m","input":"hello"}`)))
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d", w.Code)
		}
		if vals := w.Header().Values("X-Request-Id"); len(vals) != 1 || vals[0] != "up-uuid-123" {
			t.Fatalf("X-Request-Id values=%v, want [up-uuid-123]", vals)
		}
		if saelID := w.Header().Get("X-Sael-Request-Id"); saelID == "" || saelID == "up-uuid-123" {
			t.Fatalf("X-Sael-Request-Id=%q, want non-empty sael id", saelID)
		}
	})

	t.Run("forwarded_without_upstream_id_falls_back_to_single_sael_id", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer up.Close()
		s := New(&testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}}, &testClassifier{answers: fullAnswers(nil)}, "secret")
		defer s.Close()

		w := httptest.NewRecorder()
		s.ServeHTTP(w, authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"m","input":"hello"}`)))
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d", w.Code)
		}
		vals := w.Header().Values("X-Request-Id")
		saelID := w.Header().Get("X-Sael-Request-Id")
		if len(vals) != 1 || vals[0] == "" || vals[0] != saelID {
			t.Fatalf("X-Request-Id=%v X-Sael-Request-Id=%q", vals, saelID)
		}
	})

	t.Run("blocked_and_local_error_return_single_sael_id", func(t *testing.T) {
		s, _, _ := makeServer(t, activePolicy(), &testClassifier{answers: fullAnswers(map[string]float64{"cyber_abuse": 0.9})})
		w1 := httptest.NewRecorder()
		s.ServeHTTP(w1, authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"m","input":"danger"}`)))
		if w1.Code != http.StatusForbidden || len(w1.Header().Values("X-Request-Id")) != 1 {
			t.Fatalf("blocked status=%d xrids=%v", w1.Code, w1.Header().Values("X-Request-Id"))
		}
		w2 := httptest.NewRecorder()
		s.ServeHTTP(w2, authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"broken`)))
		if w2.Code != http.StatusBadRequest || len(w2.Header().Values("X-Request-Id")) != 1 {
			t.Fatalf("invalid status=%d xrids=%v", w2.Code, w2.Header().Values("X-Request-Id"))
		}
	})
}
