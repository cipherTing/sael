package gateway

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"

	"github.com/cipherTing/sael/gateway/internal/policy"
	"github.com/cipherTing/sael/gateway/internal/protocol"
)

func mustWSDial(ctx context.Context, t *testing.T, urlStr string, opts *websocket.DialOptions) *websocket.Conn {
	t.Helper()
	conn, resp, err := websocket.Dial(ctx, urlStr, opts)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatalf("dial %s failed: err=%v resp=%v", urlStr, err, resp)
	}
	return conn
}

func wsURLForHTTP(base, path string) string {
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	}
	ref, err := url.Parse(path)
	if err != nil {
		return u.String() + path
	}
	u.Path = ref.Path
	u.RawPath = ref.RawPath
	u.RawQuery = ref.RawQuery
	u.ForceQuery = ref.ForceQuery
	return u.String()
}

func TestWSUpgradeRoutingScopeStrictToV1Responses(t *testing.T) {
	for _, path := range []string{"/v1/responses", "/responses", "/backend-api/codex/responses"} {
		if got := wsMonitoredProtocol(path); got != "openai_responses" {
			t.Fatalf("wsMonitoredProtocol(%q)=%q, want openai_responses", path, got)
		}
	}
	for _, path := range []string{
		"",
		"/",
		"/v1/responses/",
		"/v1/realtime",
		"/v1/live/session",
		"/v1/chat/completions",
	} {
		if got := wsMonitoredProtocol(path); got != "" {
			t.Fatalf("wsMonitoredProtocol(%q)=%q, want empty", path, got)
		}
	}

	validUpgradeReq := func(method string) *http.Request {
		r := httptest.NewRequest(method, "/v1/responses", http.NoBody)
		r.Header.Set("Connection", "keep-alive, Upgrade")
		r.Header.Set("Upgrade", "WebSocket")
		r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		return r
	}
	if !isWebSocketUpgradeRequest(validUpgradeReq(http.MethodGet)) {
		t.Fatal("expected valid GET upgrade request to be recognized")
	}
	if isWebSocketUpgradeRequest(validUpgradeReq(http.MethodPost)) {
		t.Fatal("POST upgrade request must not be recognized as WS upgrade")
	}
	for _, mutate := range []func(*http.Request){
		func(r *http.Request) { r.Header.Del("Connection") },
		func(r *http.Request) { r.Header.Set("Connection", "keep-alive") },
		func(r *http.Request) { r.Header.Del("Upgrade") },
		func(r *http.Request) { r.Header.Set("Upgrade", "h2c") },
		func(r *http.Request) { r.Header.Del("Sec-WebSocket-Key") },
	} {
		r := validUpgradeReq(http.MethodGet)
		mutate(r)
		if isWebSocketUpgradeRequest(r) {
			t.Fatalf("mutated request should not match WS upgrade: %+v", r.Header)
		}
	}

	var mu sync.Mutex
	var upstreamPaths []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		upstreamPaths = append(upstreamPaths, r.URL.Path)
		mu.Unlock()
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			typ, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if err := c.Write(r.Context(), typ, data); err != nil {
				return
			}
		}
	}))
	defer up.Close()

	c := &testClassifier{answers: fullAnswers(map[string]float64{"cyber_abuse": 0.9})}
	st := &securityTestStore{
		testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
		keys:      map[string]bool{CredentialFingerprint(up.URL, "trusted-secret"): true},
	}
	s := New(st, c, "secret")
	defer s.Close()

	// POST /v1/responses with spoofed WS headers must stay on HTTP proxyRequest.
	spoofed := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-5","input":"blocked prompt"}`))
	spoofed.Header.Set("Authorization", "Bearer trusted-secret")
	spoofed.Header.Set("Content-Type", "application/json")
	spoofed.Header.Set("Connection", "upgrade")
	spoofed.Header.Set("Upgrade", "websocket")
	spoofed.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, spoofed)
	if w.Code != http.StatusForbidden || c.calls != 1 {
		t.Fatalf("spoofed POST /v1/responses status=%d classifier=%d, want 403 and 1 call", w.Code, c.calls)
	}
	mu.Lock()
	if len(upstreamPaths) != 0 {
		mu.Unlock()
		t.Fatalf("blocked spoofed POST reached upstream: %v", upstreamPaths)
	}
	mu.Unlock()

	// Non-Responses WS upgrade paths must transparently passthrough via s.forward without classifier calls.
	gw := httptest.NewServer(s)
	defer gw.Close()

	for _, path := range []string{"/v1/realtime", "/v1/live/session"} {
		t.Run("passthrough"+path, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, path), &websocket.DialOptions{
				HTTPHeader: http.Header{"Authorization": {"Bearer trusted-secret"}},
			})
			defer conn.CloseNow()
			if err := conn.Write(ctx, websocket.MessageText, []byte("hello:"+path)); err != nil {
				t.Fatalf("write %s: %v", path, err)
			}
			typ, got, err := conn.Read(ctx)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			if typ != websocket.MessageText || string(got) != "hello:"+path {
				t.Fatalf("echo %s: typ=%v got=%q", path, typ, got)
			}
			_ = conn.Close(websocket.StatusNormalClosure, "done")
		})
	}
	if c.calls != 1 {
		t.Fatalf("non-Responses WS passthrough triggered classifier: calls=%d, want 1", c.calls)
	}

	// Unversioned /responses and /backend-api/codex/responses WS aliases must enter moderation.
	for _, path := range []string{"/responses", "/backend-api/codex/responses"} {
		t.Run("moderated"+path, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, path), &websocket.DialOptions{
				HTTPHeader: http.Header{"Authorization": {"Bearer trusted-secret"}},
			})
			defer conn.CloseNow()
			if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-5","input":"blocked prompt"}`)); err != nil {
				t.Fatalf("write %s: %v", path, err)
			}
			typ, got, err := conn.Read(ctx)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			if typ != websocket.MessageText || !strings.Contains(string(got), "prompt_guard_blocked") {
				t.Fatalf("expected prompt_guard_blocked on %s, got typ=%v body=%q", path, typ, got)
			}
		})
	}
	if c.calls != 3 {
		t.Fatalf("expected unversioned WS aliases to call classifier: calls=%d, want 3", c.calls)
	}
}

func TestWSHandshakeUpstream401PassthroughAndRevokesTrust(t *testing.T) {
	const upstreamErrBody = `{"error":{"message":"invalid api key","type":"invalid_request_error","code":"invalid_api_key"}}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Upstream-Auth-Reason", "revoked")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, upstreamErrBody)
	}))
	defer up.Close()

	c := &testClassifier{answers: fullAnswers(nil)}
	fp := CredentialFingerprint(up.URL, "trusted-secret")
	st := &securityTestStore{
		testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
		keys:      map[string]bool{fp: true},
	}
	s := New(st, c, "secret")
	defer s.Close()

	gw := httptest.NewServer(s)
	defer gw.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer trusted-secret"}},
	})
	if conn != nil {
		conn.CloseNow()
		t.Fatal("expected dial to fail on upstream 401")
	}
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected HTTP 401 response on dial error, got err=%v resp=%v", err, resp)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read error body: %v", err)
	}
	if string(body) != upstreamErrBody {
		t.Fatalf("body=%q, want %q", string(body), upstreamErrBody)
	}
	if got := resp.Header.Get("X-Upstream-Auth-Reason"); got != "revoked" {
		t.Fatalf("X-Upstream-Auth-Reason=%q, want revoked", got)
	}
	trusted, err := st.TrustedKey(ctx, fp, time.Hour)
	if err != nil || trusted {
		t.Fatalf("expected trusted key to be revoked after 401: trusted=%v err=%v keys=%v", trusted, err, st.keys)
	}
	if c.calls != 0 {
		t.Fatalf("classifier called %d times on handshake 401, want 0", c.calls)
	}

	// Unreachable upstream returns 502 Bad Gateway.
	up.Close()
	conn2, resp2, err2 := websocket.Dial(ctx, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer trusted-secret"}},
	})
	if conn2 != nil {
		conn2.CloseNow()
	}
	if err2 == nil || resp2 == nil || resp2.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502 when upstream is down, got err=%v resp=%v", err2, resp2)
	}
	if resp2.Body != nil {
		_ = resp2.Body.Close()
	}
}

func TestWSHandshake101LearnsColdKeyAndForwardsVerifiedHeaders(t *testing.T) {
	type capturedRequest struct {
		requestURI string
		headers    http.Header
	}
	for _, tc := range []struct {
		name      string
		trusted   bool
		incoming  http.Header
		wantProto string
		wantHost  string // empty means gateway host
		wantIP    string // empty means loopback peer
	}{
		{
			name:    "direct untrusted client cannot spoof forwarding headers and learns cold key",
			trusted: false,
			incoming: http.Header{
				"Authorization":     {"Bearer cold-secret"},
				"X-Forwarded-For":   {"8.8.8.8"},
				"X-Forwarded-Proto": {"https"},
				"X-Forwarded-Host":  {"attacker.example"},
				"X-Real-Ip":         {"8.8.8.8"},
			},
			wantProto: "http",
		},
		{
			name:    "trusted reverse proxy forwards validated headers",
			trusted: true,
			incoming: http.Header{
				"Authorization":     {"Bearer cold-secret"},
				"X-Forwarded-For":   {"198.51.100.9, 203.0.113.42"},
				"X-Forwarded-Proto": {"https"},
				"X-Forwarded-Host":  {"api.example.test"},
				"X-Real-Ip":         {"8.8.8.8"},
			},
			wantProto: "https",
			wantHost:  "api.example.test",
			wantIP:    "203.0.113.42",
		},
		{
			name:    "trusted proxy malformed forwarded host is discarded",
			trusted: true,
			incoming: http.Header{
				"Authorization":    {"Bearer cold-secret"},
				"X-Forwarded-Host": {"api.example.test#fragment"},
			},
			wantProto: "http",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captured := make(chan capturedRequest, 1)
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				captured <- capturedRequest{
					requestURI: r.URL.RequestURI(),
					headers:    r.Header.Clone(),
				}
				w.Header().Set("x-codex-websocket-max-message-bytes", "67108864")
				c, err := websocket.Accept(w, r, &websocket.AcceptOptions{
					Subprotocols:       []string{"realtime"},
					InsecureSkipVerify: true,
				})
				if err != nil {
					return
				}
				defer c.CloseNow()
				for {
					typ, data, err := c.Read(r.Context())
					if err != nil {
						return
					}
					if err := c.Write(r.Context(), typ, data); err != nil {
						return
					}
				}
			}))
			defer up.Close()

			c := &testClassifier{answers: fullAnswers(map[string]float64{"cyber_abuse": 0.9})}
			st := &securityTestStore{
				testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
				keys:      map[string]bool{},
			}
			s := New(st, c, "secret")
			defer s.Close()
			if tc.trusted {
				s.TrustedProxies = []netip.Prefix{
					netip.MustParsePrefix("127.0.0.1/32"),
					netip.MustParsePrefix("::1/128"),
				}
			}

			gw := httptest.NewServer(s)
			defer gw.Close()
			gwURL, err := url.Parse(gw.URL)
			if err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn, resp, err := websocket.Dial(ctx, wsURLForHTTP(gw.URL, "/v1/responses?model=gpt-5"), &websocket.DialOptions{
				HTTPHeader:   tc.incoming.Clone(),
				Subprotocols: []string{"realtime", "other-proto"},
			})
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			if err != nil {
				t.Fatalf("dial failed: %v (resp=%v)", err, resp)
			}
			defer conn.CloseNow()

			if resp.StatusCode != http.StatusSwitchingProtocols {
				t.Fatalf("status=%d, want 101", resp.StatusCode)
			}
			if got := resp.Header.Get("x-codex-websocket-max-message-bytes"); got != "67108864" {
				t.Fatalf("custom header=%q, want 67108864", got)
			}
			if got := conn.Subprotocol(); got != "realtime" {
				t.Fatalf("Subprotocol=%q, want realtime", got)
			}

			fp := CredentialFingerprint(up.URL, "cold-secret")
			trusted, err := st.TrustedKey(ctx, fp, time.Hour)
			if err != nil || !trusted {
				t.Fatalf("cold key was not learned on 101: trusted=%v err=%v", trusted, err)
			}

			req := <-captured
			if req.requestURI != "/v1/responses?model=gpt-5" {
				t.Fatalf("upstream RequestURI=%q, want /v1/responses?model=gpt-5", req.requestURI)
			}
			if got := req.headers.Get("Authorization"); got != "Bearer cold-secret" {
				t.Fatalf("Authorization=%q, want Bearer cold-secret", got)
			}
			if got := req.headers.Get("X-Forwarded-Proto"); got != tc.wantProto {
				t.Fatalf("X-Forwarded-Proto=%q, want %q", got, tc.wantProto)
			}
			wantHost := tc.wantHost
			if wantHost == "" {
				wantHost = gwURL.Host
			}
			if got := req.headers.Get("X-Forwarded-Host"); got != wantHost {
				t.Fatalf("X-Forwarded-Host=%q, want %q", got, wantHost)
			}
			if tc.wantIP != "" {
				if got := req.headers.Get("X-Forwarded-For"); got != tc.wantIP {
					t.Fatalf("X-Forwarded-For=%q, want %q", got, tc.wantIP)
				}
				if got := req.headers.Get("X-Real-IP"); got != tc.wantIP {
					t.Fatalf("X-Real-IP=%q, want %q", got, tc.wantIP)
				}
			} else {
				for _, h := range []string{"X-Forwarded-For", "X-Real-IP"} {
					got := req.headers.Get(h)
					if got != "127.0.0.1" && got != "::1" {
						t.Fatalf("%s=%q, want loopback peer IP (not spoofed 8.8.8.8)", h, got)
					}
				}
			}

			if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"ping"}`)); err != nil {
				t.Fatalf("write failed: %v", err)
			}
			typ, msg, err := conn.Read(ctx)
			if err != nil || typ != websocket.MessageText || string(msg) != `{"type":"ping"}` {
				t.Fatalf("echo failed: typ=%v msg=%q err=%v", typ, msg, err)
			}
			_ = conn.Close(websocket.StatusNormalClosure, "done")
			if c.calls != 0 {
				t.Fatalf("handshake invoked classifier %d times", c.calls)
			}
		})
	}
}

func TestWSShutdownRejectsNewUpgradeWith503(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("upstream should not be dialed after Server.Close")
	}))
	defer up.Close()

	st := &securityTestStore{
		testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
		keys:      map[string]bool{},
	}
	s := New(st, &testClassifier{}, "secret")
	gw := httptest.NewServer(s)
	defer gw.Close()
	s.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, wsURLForHTTP(gw.URL, "/v1/responses"), nil)
	if conn != nil {
		conn.CloseNow()
		t.Fatal("expected dial after Close to fail")
	}
	if err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 after Server.Close, got err=%v resp=%v", err, resp)
	}
	if resp.Body != nil {
		_ = resp.Body.Close()
	}
}

func TestWSHandshakeNon401AndRedirectPassthroughPreservesTrust(t *testing.T) {
	var followHits int
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		followHits++
		w.WriteHeader(http.StatusOK)
	}))
	defer redirectTarget.Close()

	mode := "rate_limited"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if mode == "redirect" {
			w.Header().Set("Location", redirectTarget.URL+"/elsewhere")
			w.WriteHeader(http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"code":"rate_limit_exceeded"}}`)
	}))
	defer up.Close()

	fp := CredentialFingerprint(up.URL, "trusted-secret")
	st := &securityTestStore{
		testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
		keys:      map[string]bool{fp: true},
	}
	s := New(st, &testClassifier{}, "secret")
	defer s.Close()
	gw := httptest.NewServer(s)
	defer gw.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer trusted-secret"}},
	})
	if conn != nil {
		conn.CloseNow()
	}
	if err == nil || resp == nil || resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 passthrough, got err=%v resp=%v", err, resp)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != `{"error":{"code":"rate_limit_exceeded"}}` || resp.Header.Get("Retry-After") != "7" {
		t.Fatalf("unexpected 429 response: body=%q retry=%q", string(body), resp.Header.Get("Retry-After"))
	}
	if trusted, err := st.TrustedKey(ctx, fp, time.Hour); err != nil || !trusted {
		t.Fatalf("non-401 error should preserve trust: trusted=%v err=%v", trusted, err)
	}

	mode = "redirect"
	conn2, resp2, err2 := websocket.Dial(ctx, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
		HTTPClient: &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		HTTPHeader: http.Header{"Authorization": {"Bearer trusted-secret"}},
	})
	if conn2 != nil {
		conn2.CloseNow()
	}
	if err2 == nil || resp2 == nil || resp2.StatusCode != http.StatusFound {
		t.Fatalf("expected 302 passthrough without following redirect, got err=%v resp=%v", err2, resp2)
	}
	if resp2.Body != nil {
		_ = resp2.Body.Close()
	}
	if followHits != 0 || resp2.Header.Get("Location") != redirectTarget.URL+"/elsewhere" {
		t.Fatalf("redirect followed=%d location=%q", followHits, resp2.Header.Get("Location"))
	}
}

func TestWSHandshakeStripsAcceptEncodingOnErrorPassthrough(t *testing.T) {
	const upstreamErrJSON = `{"error":{"code":"bad_request","message":"compressed upstream error"}}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		_, _ = gz.Write([]byte(upstreamErrJSON))
		_ = gz.Close()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(buf.Bytes())
	}))
	defer up.Close()

	fp := CredentialFingerprint(up.URL, "gzip-key")
	st := &securityTestStore{
		testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
		keys:      map[string]bool{fp: true},
	}
	s := New(st, &testClassifier{}, "secret")
	defer s.Close()
	gw := httptest.NewServer(s)
	defer gw.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":   {"Bearer gzip-key"},
			"Accept-Encoding": {"gzip"},
		},
	})
	if conn != nil {
		conn.CloseNow()
		t.Fatal("expected dial to fail on 400")
	}
	if err == nil || resp == nil || resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 response, got err=%v resp=%v", err, resp)
	}
	body, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil || string(body) != upstreamErrJSON {
		t.Fatalf("expected uncompressed error body %q, got %q (err=%v)", upstreamErrJSON, string(body), readErr)
	}
}

func TestWSLargeFrameExceeding32KiBPassesReadLimit(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		c.SetReadLimit(1 << 20)
		typ, data, err := c.Read(r.Context())
		if err != nil {
			return
		}
		_ = c.Write(r.Context(), typ, data)
		_, _, _ = c.Read(r.Context())
	}))
	defer up.Close()

	st := &securityTestStore{
		testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
		keys:      map[string]bool{},
	}
	s := New(st, &testClassifier{}, "secret")
	defer s.Close()
	gw := httptest.NewServer(s)
	defer gw.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
		HTTPHeader: http.Header{"X-Api-Key": {"cold-api-key"}},
	})
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 20)

	largePayload := strings.Repeat("a", 64<<10)
	if err := conn.Write(ctx, websocket.MessageText, []byte(largePayload)); err != nil {
		t.Fatalf("write 64KiB payload: %v", err)
	}
	typ, got, err := conn.Read(ctx)
	if err != nil || typ != websocket.MessageText || len(got) != len(largePayload) {
		t.Fatalf("read 64KiB payload: typ=%v len=%d err=%v", typ, len(got), err)
	}
	fp := CredentialFingerprint(up.URL, "cold-api-key")
	if trusted, err := st.TrustedKey(ctx, fp, time.Hour); err != nil || !trusted {
		t.Fatalf("X-Api-Key cold credential was not learned: trusted=%v err=%v", trusted, err)
	}
	_ = conn.Close(websocket.StatusNormalClosure, "done")
}

type wsSyncClassifier struct {
	mu    sync.Mutex
	calls int
	texts []string
	fn    func(text string) ([]policy.Answer, error)
}

func (c *wsSyncClassifier) Check(_ context.Context, text string) ([]policy.Answer, error) {
	c.mu.Lock()
	c.calls++
	c.texts = append(c.texts, text)
	fn := c.fn
	c.mu.Unlock()
	if fn != nil {
		return fn(text)
	}
	return fullAnswers(nil), nil
}

func (c *wsSyncClassifier) CallCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

type wsErrorFrame struct {
	EventID string `json:"event_id"`
	Type    string `json:"type"`
	Status  int    `json:"status"`
	Error   struct {
		Type    string `json:"type"`
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func readCountTimeout(t *testing.T, ch <-chan Count) Count {
	t.Helper()
	select {
	case c := <-ch:
		return c
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Count increment")
		return Count{}
	}
}

func assertWSBlockAndClose1008(ctx context.Context, t *testing.T, conn *websocket.Conn, checkMsg func(msg string)) {
	t.Helper()
	typ, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("expected WS block JSON frame before close, got err=%v", err)
	}
	if typ != websocket.MessageText {
		t.Fatalf("block frame type=%v, want MessageText", typ)
	}
	var frame wsErrorFrame
	if err := json.Unmarshal(data, &frame); err != nil {
		t.Fatalf("unmarshal block frame %q: %v", string(data), err)
	}
	if frame.EventID != "evt_sael_prompt_guard_blocked" || frame.Type != "error" || frame.Status != http.StatusForbidden ||
		frame.Error.Type != "api_error" || frame.Error.Code != "prompt_guard_blocked" {
		t.Fatalf("unexpected block frame schema: %+v raw=%s", frame, string(data))
	}
	for _, leaked := range []string{"0.9", "0.5", "cyber_abuse", "block cyber"} {
		if strings.Contains(string(data), leaked) {
			t.Fatalf("block frame leaked internal moderation detail %q: %s", leaked, string(data))
		}
	}
	if checkMsg != nil {
		checkMsg(frame.Error.Message)
	}
	_, _, err = conn.Read(ctx)
	if gotStatus := websocket.CloseStatus(err); gotStatus != websocket.StatusPolicyViolation {
		t.Fatalf("close status=%v err=%v, want %v (1008)", gotStatus, err, websocket.StatusPolicyViolation)
	}
}

func TestWSColdKeyBypassesTurn1AndReviewsTurn2(t *testing.T) {
	var upMu sync.Mutex
	var upstreamFrames []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			_, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			upMu.Lock()
			upstreamFrames = append(upstreamFrames, string(data))
			upMu.Unlock()
			_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_turn1"}}`))
		}
	}))
	defer up.Close()

	p := activePolicy()
	p.BlockMessage = "Custom deny req={request_id} ep={endpoint} model={model}"
	c := &wsSyncClassifier{fn: func(string) ([]policy.Answer, error) {
		return fullAnswers(map[string]float64{"cyber_abuse": 0.9}), nil
	}}
	st := &securityTestStore{
		testStore: &testStore{policy: p, upstream: UpstreamConfig{BaseURL: up.URL}},
		keys:      map[string]bool{},
	}
	s := New(st, c, "secret")
	defer s.Close()
	gw := httptest.NewServer(s)
	defer gw.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer cold-ws-key"}},
	})
	defer conn.CloseNow()

	// Turn 1: cold key bypasses moderation even for risky prompt.
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-5","input":"risky turn 1"}`)); err != nil {
		t.Fatalf("write turn 1: %v", err)
	}
	_, reply, err := conn.Read(ctx)
	if err != nil || !strings.Contains(string(reply), "resp_turn1") {
		t.Fatalf("read turn 1 reply: err=%v reply=%q", err, string(reply))
	}
	if c.CallCount() != 0 {
		t.Fatalf("cold turn 1 invoked classifier %d times, want 0", c.CallCount())
	}

	// Turn 2 on the same connection: must be reviewed and blocked before upstream.
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-5","input":"risky turn 2"}`)); err != nil {
		t.Fatalf("write turn 2: %v", err)
	}
	assertWSBlockAndClose1008(ctx, t, conn, func(msg string) {
		if !strings.HasPrefix(msg, "Custom deny req=") || !strings.Contains(msg, "ep=/v1/responses model=gpt-5") {
			t.Fatalf("unexpected custom block message: %q", msg)
		}
	})
	if c.CallCount() != 1 {
		t.Fatalf("classifier calls=%d, want 1", c.CallCount())
	}
	upMu.Lock()
	defer upMu.Unlock()
	if len(upstreamFrames) != 1 {
		t.Fatalf("upstream received %d frames (%v), want only Turn 1", len(upstreamFrames), upstreamFrames)
	}
}

func TestWSRevokedKeyMidConnectionReChecksTrustedKey(t *testing.T) {
	for _, tc := range []struct {
		name           string
		upstream401On2 bool
	}{
		{name: "store_revocation", upstream401On2: false},
		{name: "upstream_401_frame", upstream401On2: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var upMu sync.Mutex
			var upstreamFrames []string
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
				if err != nil {
					return
				}
				defer c.CloseNow()
				for {
					_, data, err := c.Read(r.Context())
					if err != nil {
						return
					}
					upMu.Lock()
					upstreamFrames = append(upstreamFrames, string(data))
					turnNum := len(upstreamFrames)
					upMu.Unlock()
					if tc.upstream401On2 && turnNum == 2 {
						_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"error","status":401,"error":{"type":"authentication_error","code":"invalid_api_key","message":"revoked"}}`))
						continue
					}
					_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_ok"}}`))
				}
			}))
			defer up.Close()

			c := &wsSyncClassifier{fn: func(string) ([]policy.Answer, error) {
				return fullAnswers(nil), nil
			}}
			fp := CredentialFingerprint(up.URL, "revokable-key")
			st := &securityTestStore{
				testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
				keys:      map[string]bool{},
			}
			s := New(st, c, "secret")
			defer s.Close()
			gw := httptest.NewServer(s)
			defer gw.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
				HTTPHeader: http.Header{"Authorization": {"Bearer revokable-key"}},
			})
			defer conn.CloseNow()

			// Turn 1: cold bypass.
			if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"turn 1"}`)); err != nil {
				t.Fatal(err)
			}
			if _, _, err := conn.Read(ctx); err != nil {
				t.Fatal(err)
			}
			// Turn 2: reviewed (clean).
			if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"turn 2"}`)); err != nil {
				t.Fatal(err)
			}
			if _, _, err := conn.Read(ctx); err != nil {
				t.Fatal(err)
			}
			if c.CallCount() != 1 {
				t.Fatalf("after turn 2 classifier calls=%d, want 1", c.CallCount())
			}

			if !tc.upstream401On2 {
				st.mu.Lock()
				delete(st.keys, fp)
				st.mu.Unlock()
			} else {
				if trusted, err := st.TrustedKey(ctx, fp, time.Hour); err != nil || trusted {
					t.Fatalf("expected 401 frame to revoke key, trusted=%v err=%v", trusted, err)
				}
			}

			// Turn 3: live TrustedKey re-check sees revoked key -> bypasses classifier.
			if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"turn 3"}`)); err != nil {
				t.Fatal(err)
			}
			if _, _, err := conn.Read(ctx); err != nil {
				t.Fatal(err)
			}
			if c.CallCount() != 1 {
				t.Fatalf("revoked key turn 3 still invoked classifier: calls=%d, want 1", c.CallCount())
			}
			upMu.Lock()
			defer upMu.Unlock()
			if len(upstreamFrames) != 3 {
				t.Fatalf("expected all 3 turns forwarded, got %d", len(upstreamFrames))
			}
			_ = conn.Close(websocket.StatusNormalClosure, "done")
		})
	}
}

func TestWSSessionUpdateModelInheritanceAndConflictingModel(t *testing.T) {
	newModelScopedServer := func(t *testing.T) (*Server, *securityTestStore, *wsSyncClassifier, *httptest.Server, *[]string, *sync.Mutex) {
		t.Helper()
		var upMu sync.Mutex
		var upstreamFrames []string
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			for {
				_, data, err := c.Read(r.Context())
				if err != nil {
					return
				}
				upMu.Lock()
				upstreamFrames = append(upstreamFrames, string(data))
				upMu.Unlock()
				_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"session.updated"}`))
			}
		}))
		t.Cleanup(up.Close)

		p := activePolicy()
		p.Scenes[0].Models = []string{"gpt-5"}
		c := &wsSyncClassifier{fn: func(string) ([]policy.Answer, error) {
			return fullAnswers(map[string]float64{"cyber_abuse": 0.9}), nil
		}}
		fp := CredentialFingerprint(up.URL, "trusted-key")
		st := &securityTestStore{
			testStore: &testStore{policy: p, upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{fp: true},
			counted:   make(chan Count, 8),
		}
		s := New(st, c, "secret")
		t.Cleanup(s.Close)
		gw := httptest.NewServer(s)
		t.Cleanup(gw.Close)
		return s, st, c, gw, &upstreamFrames, &upMu
	}

	for _, tc := range []struct {
		name      string
		createMsg string
	}{
		{name: "explicit_response_create", createMsg: `{"type":"response.create","input":"blocked inherited model"}`},
		{name: "omitted_type_defaults_to_create", createMsg: `{"input":"blocked inherited model"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, st, c, gw, upstreamFrames, upMu := newModelScopedServer(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
				HTTPHeader: http.Header{"Authorization": {"Bearer trusted-key"}},
			})
			defer conn.CloseNow()

			if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"session.update","session":{"model":"gpt-5","instructions":"sys"}}`)); err != nil {
				t.Fatal(err)
			}
			if _, _, err := conn.Read(ctx); err != nil {
				t.Fatal(err)
			}
			if c.CallCount() != 0 {
				t.Fatalf("session.update called classifier: %d", c.CallCount())
			}

			if err := conn.Write(ctx, websocket.MessageText, []byte(tc.createMsg)); err != nil {
				t.Fatal(err)
			}
			assertWSBlockAndClose1008(ctx, t, conn, nil)
			if c.CallCount() != 1 {
				t.Fatalf("classifier calls=%d, want 1", c.CallCount())
			}
			st.mu.Lock()
			if len(st.events) != 1 || st.events[0].Model != "gpt-5" || st.events[0].Protocol != "openai_responses" ||
				st.events[0].Endpoint != "/v1/responses" || st.events[0].EndpointGroup != "openai_responses" {
				st.mu.Unlock()
				t.Fatalf("unexpected persisted event: %+v", st.events)
			}
			st.mu.Unlock()
			upMu.Lock()
			if len(*upstreamFrames) != 1 {
				upMu.Unlock()
				t.Fatalf("upstream received blocked frame: %v", *upstreamFrames)
			}
			upMu.Unlock()
		})
	}

	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "conflicting_model_keys", body: `{"type":"response.create","model":"gpt-5","Model":"safe","input":"hi"}`},
		{name: "nested_response_object", body: `{"type":"response.create","response":{"model":"gpt-5","input":"hi"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, c, gw, upstreamFrames, upMu := newModelScopedServer(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
				HTTPHeader: http.Header{"Authorization": {"Bearer trusted-key"}},
			})
			defer conn.CloseNow()

			if err := conn.Write(ctx, websocket.MessageText, []byte(tc.body)); err != nil {
				t.Fatal(err)
			}
			typ, data, err := conn.Read(ctx)
			if err != nil || typ != websocket.MessageText {
				t.Fatalf("expected invalid-request error frame, err=%v typ=%v", err, typ)
			}
			var frame wsErrorFrame
			if err := json.Unmarshal(data, &frame); err != nil {
				t.Fatalf("unmarshal invalid-request frame %q: %v", string(data), err)
			}
			if frame.Type != "error" || frame.Status != http.StatusBadRequest || frame.Error.Type != "invalid_request_error" {
				t.Fatalf("unexpected invalid-request frame: %+v", frame)
			}
			if _, _, err := conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
				t.Fatalf("expected close 1008, got %v err=%v", websocket.CloseStatus(err), err)
			}
			if c.CallCount() != 0 {
				t.Fatalf("malformed/conflicting frame reached classifier: %d", c.CallCount())
			}
			upMu.Lock()
			if len(*upstreamFrames) != 0 {
				upMu.Unlock()
				t.Fatalf("malformed/conflicting frame reached upstream: %v", *upstreamFrames)
			}
			upMu.Unlock()
		})
	}
}

func TestWSPreviousResponseIDFreezesAcrossConnections(t *testing.T) {
	var upMu sync.Mutex
	var upstreamFrames []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			_, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			upMu.Lock()
			upstreamFrames = append(upstreamFrames, string(data))
			upMu.Unlock()
			_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.created","response":{"id":"resp_chain_1"}}`))
		}
	}))
	defer up.Close()

	p := activePolicy()
	p.Scenes[0].SessionBlockEnabled = true
	p.Scenes[0].SessionBlockTTLSeconds = 60
	c := &wsSyncClassifier{fn: func(text string) ([]policy.Answer, error) {
		if strings.Contains(text, "evil") {
			return fullAnswers(map[string]float64{"cyber_abuse": 0.9}), nil
		}
		return fullAnswers(nil), nil
	}}
	fp := CredentialFingerprint(up.URL, "chain-key")
	st := &securityTestStore{
		testStore: &testStore{policy: p, upstream: UpstreamConfig{BaseURL: up.URL}},
		keys:      map[string]bool{fp: true},
	}
	s := New(st, c, "secret")
	defer s.Close()
	gw := httptest.NewServer(s)
	defer gw.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn1 := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer chain-key"}},
	})
	defer conn1.CloseNow()

	// Conn 1 Turn 1: allowed -> upstream emits response.created resp_chain_1.
	if err := conn1.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"safe start"}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := conn1.Read(ctx); err != nil {
		t.Fatal(err)
	}

	// Conn 1 Turn 2: references resp_chain_1 and hits blocking scene with SessionBlockEnabled=true.
	if err := conn1.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","previous_response_id":"resp_chain_1","input":"evil prompt"}`)); err != nil {
		t.Fatal(err)
	}
	assertWSBlockAndClose1008(ctx, t, conn1, nil)
	if c.CallCount() != 2 {
		t.Fatalf("classifier calls after conn1=%d, want 2", c.CallCount())
	}

	// Conn 2 (new WS connection): referencing resp_chain_1 must be immediately session_blocked without classifier or upstream.
	conn2 := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer chain-key"}},
	})
	defer conn2.CloseNow()

	if err := conn2.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","previous_response_id":"resp_chain_1","input":"innocent follow-up"}`)); err != nil {
		t.Fatal(err)
	}
	assertWSBlockAndClose1008(ctx, t, conn2, nil)
	if c.CallCount() != 2 {
		t.Fatalf("session_blocked conn2 called classifier: calls=%d, want 2", c.CallCount())
	}
	upMu.Lock()
	if len(upstreamFrames) != 1 {
		upMu.Unlock()
		t.Fatalf("upstream received %d frames, want 1", len(upstreamFrames))
	}
	upMu.Unlock()

	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.events) < 2 || st.events[len(st.events)-1].ErrorKind != "session_blocked" {
		t.Fatalf("expected session_blocked event on conn2, events=%+v", st.events)
	}
}

func TestWSNonBlockingCacheAndSamplingReuse(t *testing.T) {
	newWSEnv := func(t *testing.T, p policy.Policy, cls Classifier) (*Server, *securityTestStore, *httptest.Server, string) {
		t.Helper()
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			for {
				typ, data, err := c.Read(r.Context())
				if err != nil {
					return
				}
				if err := c.Write(r.Context(), typ, data); err != nil {
					return
				}
			}
		}))
		t.Cleanup(up.Close)

		fp := CredentialFingerprint(up.URL, "ws-reuse-key")
		st := &securityTestStore{
			testStore: &testStore{policy: p, upstream: UpstreamConfig{BaseURL: up.URL}, sampleRates: map[string]int{}},
			keys:      map[string]bool{fp: true},
			counted:   make(chan Count, 16),
		}
		s := New(st, cls, "secret")
		t.Cleanup(s.Close)
		gw := httptest.NewServer(s)
		t.Cleanup(gw.Close)
		return s, st, gw, fp
	}

	t.Run("review_cache_hit", func(t *testing.T) {
		var p policy.Policy
		_ = json.Unmarshal([]byte(`{"enabled":true,"scenes":[{"id":"rec","name":"rec","review_mode":"blocking","match":"any","action":"allow","conditions":[{"question":"cyber_abuse","threshold":0.5,"record_only":true}]}]}`), &p)
		cls := &wsSyncClassifier{fn: func(string) ([]policy.Answer, error) {
			return fullAnswers(map[string]float64{"cyber_abuse": 0.9}), nil
		}}
		s, st, gw, _ := newWSEnv(t, p, cls)
		s.ReviewCache = &memoryReviewCache{values: map[string]bool{}}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer ws-reuse-key"}},
		})
		defer conn.CloseNow()

		msg := `{"type":"response.create","input":"cached ws hit"}`
		for i := range 2 {
			if err := conn.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
				t.Fatal(err)
			}
			if _, _, err := conn.Read(ctx); err != nil {
				t.Fatalf("read %d: %v", i, err)
			}
		}
		if cls.CallCount() != 1 {
			t.Fatalf("classifier calls=%d, want 1 (second turn should hit ReviewCache)", cls.CallCount())
		}
		_ = readCountTimeout(t, st.counted)
		c2 := readCountTimeout(t, st.counted)
		st.mu.Lock()
		defer st.mu.Unlock()
		if !c2.CacheHit || len(st.events) != 2 || st.events[1].ReviewSource != "cache" {
			t.Fatalf("expected cache hit on turn 2: count=%+v events=%+v", c2, st.events)
		}
	})

	t.Run("sampling_0_percent_exempt", func(t *testing.T) {
		cls := &wsSyncClassifier{fn: func(string) ([]policy.Answer, error) {
			return fullAnswers(map[string]float64{"cyber_abuse": 0.9}), nil
		}}
		_, st, gw, fp := newWSEnv(t, activePolicy(), cls)
		st.sampleRates[fp] = 0

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer ws-reuse-key"}},
		})
		defer conn.CloseNow()

		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"exempt prompt"}`)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}
		if cls.CallCount() != 0 {
			t.Fatalf("0%% sampled key invoked classifier: %d", cls.CallCount())
		}
		cnt := readCountTimeout(t, st.counted)
		st.mu.Lock()
		defer st.mu.Unlock()
		if cnt.Outcome != "exempt" || len(st.events) != 1 || st.events[0].Kind != "exempt" {
			t.Fatalf("unexpected exempt record: count=%+v events=%+v", cnt, st.events)
		}
	})

	t.Run("non_blocking_async", func(t *testing.T) {
		p := activePolicy()
		p.Scenes[0].Action = policy.Allow
		cls := &gatedClassifier{started: make(chan struct{}), release: make(chan struct{})}
		s, st, gw, _ := newWSEnv(t, p, cls)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer ws-reuse-key"}},
		})
		defer conn.CloseNow()

		// Turn 1 forwarded immediately while classifier is still gated.
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"async turn 1"}`)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := conn.Read(ctx); err != nil {
			close(cls.release)
			t.Fatal(err)
		}
		select {
		case <-cls.started:
		case <-time.After(time.Second):
			close(cls.release)
			t.Fatal("non-blocking WS review never started")
		}
		// Reset wsTranscriptState via Turn 2 while Turn 1's async review is in flight (must be race-free).
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create"}`)); err != nil {
			close(cls.release)
			t.Fatal(err)
		}
		if _, _, err := conn.Read(ctx); err != nil {
			close(cls.release)
			t.Fatal(err)
		}
		close(cls.release)
		s.reviewWG.Wait()

		var gotHitAllowed bool
		for range 2 {
			select {
			case cnt := <-st.counted:
				if cnt.Outcome == "hit_allowed" {
					gotHitAllowed = true
				}
			default:
			}
		}
		st.mu.Lock()
		defer st.mu.Unlock()
		if !gotHitAllowed || len(st.events) != 1 || st.events[0].Kind != "hit" {
			t.Fatalf("missing non-blocking hit event: gotHitAllowed=%v events=%+v", gotHitAllowed, st.events)
		}
	})

	t.Run("max_input_chars_folds_and_blocks", func(t *testing.T) {
		var seenText string
		cls := &wsSyncClassifier{fn: func(text string) ([]policy.Answer, error) {
			seenText = text
			return fullAnswers(map[string]float64{"cyber_abuse": 0.9}), nil
		}}
		_, st, gw, _ := newWSEnv(t, activePolicy(), cls)
		st.jev.MaxInputChars = 10

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer ws-reuse-key"}},
		})
		defer conn.CloseNow()

		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"this exceeds ten characters easily"}`)); err != nil {
			t.Fatal(err)
		}
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "prompt_guard_blocked") {
			t.Fatalf("over-limit WS hit was not blocked: %s", string(data))
		}
		if cls.CallCount() != 1 || utf8.RuneCountInString(seenText) > 10 {
			t.Fatalf("over-limit WS input was not folded and reviewed: calls=%d seen=%q", cls.CallCount(), seenText)
		}
		cnt := readCountTimeout(t, st.counted)
		st.mu.Lock()
		defer st.mu.Unlock()
		if cnt.Outcome != "blocked" || !cnt.Folded || len(st.events) != 1 || !st.events[0].TextFolded || st.events[0].Transport != "ws" {
			t.Fatalf("unexpected folded WS record: count=%+v events=%+v", cnt, st.events)
		}
	})
}

func TestWSFramesLargerThan32KiBPassThrough(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		c.SetReadLimit(1 << 20)
		typ, data, err := c.Read(r.Context())
		if err != nil {
			return
		}
		_ = c.Write(r.Context(), typ, data)
		_, _, _ = c.Read(r.Context())
	}))
	defer up.Close()

	cls := &wsSyncClassifier{fn: func(string) ([]policy.Answer, error) {
		return fullAnswers(nil), nil
	}}
	fp := CredentialFingerprint(up.URL, "large-frame-key")
	st := &securityTestStore{
		testStore: &testStore{
			policy:   activePolicy(),
			jev:      JevConfig{MaxInputChars: 128 << 10},
			upstream: UpstreamConfig{BaseURL: up.URL},
		},
		keys: map[string]bool{fp: true},
	}
	s := New(st, cls, "secret")
	defer s.Close()
	gw := httptest.NewServer(s)
	defer gw.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer large-frame-key"}},
	})
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 20)

	largeFrame := `{"type":"response.create","input":"` + strings.Repeat("b", 64<<10) + `"}`
	if err := conn.Write(ctx, websocket.MessageText, []byte(largeFrame)); err != nil {
		t.Fatalf("write 64KiB response.create: %v", err)
	}
	typ, got, err := conn.Read(ctx)
	if err != nil || typ != websocket.MessageText || string(got) != largeFrame {
		t.Fatalf("64KiB frame echo mismatch: typ=%v len=%d want=%d err=%v", typ, len(got), len(largeFrame), err)
	}
	if cls.CallCount() != 1 {
		t.Fatalf("expected 64KiB clean frame to be reviewed once, calls=%d", cls.CallCount())
	}
	_ = conn.Close(websocket.StatusNormalClosure, "done")
}

func TestWSBypassForwardsMalformedJSONAndColdKeySeedsTranscript(t *testing.T) {
	for _, mode := range []string{"disabled", "no_scene"} {
		t.Run(mode, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
				if err != nil {
					return
				}
				defer c.CloseNow()
				for {
					typ, data, err := c.Read(r.Context())
					if err != nil {
						return
					}
					if err := c.Write(r.Context(), typ, data); err != nil {
						return
					}
				}
			}))
			defer up.Close()

			p := activePolicy()
			if mode == "disabled" {
				p.Enabled = false
			} else {
				p.Scenes[0].Endpoints = []string{"anthropic"}
			}
			cls := &wsSyncClassifier{}
			fp := CredentialFingerprint(up.URL, "bypass-key")
			st := &securityTestStore{
				testStore: &testStore{policy: p, upstream: UpstreamConfig{BaseURL: up.URL}},
				keys:      map[string]bool{fp: true},
			}
			s := New(st, cls, "secret")
			defer s.Close()
			gw := httptest.NewServer(s)
			defer gw.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
				HTTPHeader: http.Header{"Authorization": {"Bearer bypass-key"}},
			})
			defer conn.CloseNow()

			if err := conn.Write(ctx, websocket.MessageText, []byte("{not valid json")); err != nil {
				t.Fatal(err)
			}
			typ, got, err := conn.Read(ctx)
			if err != nil || typ != websocket.MessageText || string(got) != "{not valid json" {
				t.Fatalf("bypassed malformed JSON failed: typ=%v got=%q err=%v", typ, string(got), err)
			}
			if cls.CallCount() != 0 {
				t.Fatalf("bypass invoked classifier: %d", cls.CallCount())
			}
			_ = conn.Close(websocket.StatusNormalClosure, "done")
		})
	}

	t.Run("cold_turn_seeds_model_and_transcript", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			for {
				_, _, err := c.Read(r.Context())
				if err != nil {
					return
				}
				_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.created","response":{"id":"resp_seed_1"}}`))
			}
		}))
		defer up.Close()

		p := activePolicy()
		p.Scenes[0].Models = []string{"gpt-5"}
		p.Scenes[0].SessionBlockEnabled = true
		p.Scenes[0].SessionBlockTTLSeconds = 60
		cls := &wsSyncClassifier{fn: func(string) ([]policy.Answer, error) {
			return fullAnswers(map[string]float64{"cyber_abuse": 0.9}), nil
		}}
		st := &securityTestStore{
			testStore: &testStore{policy: p, upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{},
		}
		s := New(st, cls, "secret")
		defer s.Close()
		gw := httptest.NewServer(s)
		defer gw.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer cold-seed-key"}},
		})
		defer conn.CloseNow()

		// Turn 1 (cold bypass): sets model and instructions/input on wsState.
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-5","instructions":"sys","input":"cold first"}`)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}

		// Turn 2: omits type, model, and instructions, references resp_seed_1 -> inherits gpt-5 and sys, blocks and freezes transcript!
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"previous_response_id":"resp_seed_1","input":"risky second"}`)); err != nil {
			t.Fatal(err)
		}
		assertWSBlockAndClose1008(ctx, t, conn, nil)
		if cls.CallCount() != 1 {
			t.Fatalf("classifier calls=%d, want 1", cls.CallCount())
		}

		// Subsequent HTTP request over the same gateway listener replaying the accumulated transcript
		// should be session_blocked without calling the classifier.
		httpReq, err := http.NewRequest(http.MethodPost, gw.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-5","instructions":"sys","input":["cold first","risky second"]}`))
		if err != nil {
			t.Fatal(err)
		}
		httpReq.Header.Set("Authorization", "Bearer cold-seed-key")
		httpReq.Header.Set("Content-Type", "application/json")
		resp, err := gw.Client().Do(httpReq)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden || cls.CallCount() != 1 {
			t.Fatalf("expected HTTP replay of WS seeded transcript to be session_blocked: status=%d calls=%d", resp.StatusCode, cls.CallCount())
		}
	})
}

func TestWSConnFrozenFastPathAndConcurrentStreamBlock(t *testing.T) {
	t.Run("conn_frozen_fast_path", func(t *testing.T) {
		p := activePolicy()
		p.Scenes[0].SessionBlockEnabled = true
		p.Scenes[0].SessionBlockTTLSeconds = 60
		cls := &wsSyncClassifier{}
		store := &batchSessionStore{testStore: &testStore{policy: p, blocked: map[string]time.Time{}}}
		s := New(store, cls, "secret")
		defer s.Close()

		req := httptest.NewRequest(http.MethodGet, "/v1/responses", http.NoBody)
		wsState := &wsSessionState{}
		wsState.connFrozen.Store(true)
		wsState.lastResponseID.Store("resp_fast")
		state := &forwardState{key: "cred-1", trusted: true}

		forward, blockErr := s.handleWSTurn(context.Background(), req, state, wsState, websocket.MessageText, []byte(`{"type":"response.create","previous_response_id":"resp_fast","input":"hello"}`))
		if forward || blockErr == nil || blockErr.code != "prompt_guard_blocked" || blockErr.closeCode != websocket.StatusPolicyViolation {
			t.Fatalf("expected fast-path block, got forward=%v blockErr=%+v", forward, blockErr)
		}
		if len(store.queries) != 0 || cls.CallCount() != 0 {
			t.Fatalf("fast-path queried store (%v) or classifier (%d)", store.queries, cls.CallCount())
		}
		if len(store.events) != 1 || store.events[0].ErrorKind != "session_blocked" || len(store.counts) != 1 || store.counts[0].Outcome != "session_blocked" {
			t.Fatalf("unexpected fast-path telemetry: events=%+v counts=%+v", store.events, store.counts)
		}
	})

	t.Run("concurrent_stream_and_block", func(t *testing.T) {
		var upMu sync.Mutex
		var upstreamFrames []string
		streamStop := make(chan struct{})
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()

			// Read Turn 1
			_, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			upMu.Lock()
			upstreamFrames = append(upstreamFrames, string(data))
			upMu.Unlock()

			// Stream delta frames until closed or signaled.
			go func() {
				for {
					select {
					case <-streamStop:
						return
					case <-r.Context().Done():
						return
					default:
						if err := c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.output_text.delta","delta":"ok"}`)); err != nil {
							return
						}
						time.Sleep(2 * time.Millisecond)
					}
				}
			}()

			for {
				_, data, err := c.Read(r.Context())
				if err != nil {
					return
				}
				upMu.Lock()
				upstreamFrames = append(upstreamFrames, string(data))
				upMu.Unlock()
			}
		}))
		defer up.Close()
		defer close(streamStop)

		cls := &wsSyncClassifier{fn: func(text string) ([]policy.Answer, error) {
			if strings.Contains(text, "evil") {
				return fullAnswers(map[string]float64{"cyber_abuse": 0.9}), nil
			}
			return fullAnswers(nil), nil
		}}
		fp := CredentialFingerprint(up.URL, "stream-key")
		st := &securityTestStore{
			testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{fp: true},
		}
		s := New(st, cls, "secret")
		defer s.Close()
		gw := httptest.NewServer(s)
		defer gw.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer stream-key"}},
		})
		defer conn.CloseNow()

		// Turn 1 triggers rapid upstream streaming.
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"safe stream"}`)); err != nil {
			t.Fatal(err)
		}
		// Read a couple deltas first to confirm stream is flowing.
		for range 3 {
			if _, _, err := conn.Read(ctx); err != nil {
				t.Fatal(err)
			}
		}

		// Send blocked Turn 2 while deltas are actively streaming.
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"evil turn 2"}`)); err != nil {
			t.Fatal(err)
		}

		// Drain remaining deltas until block frame arrives, then assert 1008 close immediately follows with no trailing deltas.
		var sawBlock bool
		for {
			typ, data, err := conn.Read(ctx)
			if err != nil {
				if !sawBlock {
					t.Fatalf("closed before block frame: status=%v err=%v", websocket.CloseStatus(err), err)
				}
				if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
					t.Fatalf("close status=%v err=%v, want 1008", websocket.CloseStatus(err), err)
				}
				break
			}
			if typ != websocket.MessageText {
				t.Fatalf("unexpected non-text frame: %v", typ)
			}
			var frame wsErrorFrame
			if json.Unmarshal(data, &frame) == nil && frame.EventID == "evt_sael_prompt_guard_blocked" {
				if sawBlock {
					t.Fatal("duplicate block frame")
				}
				if frame.Type != "error" || frame.Status != http.StatusForbidden || frame.Error.Code != "prompt_guard_blocked" {
					t.Fatalf("unexpected block frame: %+v", frame)
				}
				sawBlock = true
			} else if sawBlock {
				t.Fatalf("received trailing frame after block error frame: %s", string(data))
			}
		}

		upMu.Lock()
		defer upMu.Unlock()
		if len(upstreamFrames) != 1 {
			t.Fatalf("upstream received blocked Turn 2: %v", upstreamFrames)
		}
	})
}

func TestWSCaseInsensitiveSessionUpdateControlAndConflicts(t *testing.T) {
	t.Run("case_insensitive_session_update_and_model", func(t *testing.T) {
		var upMu sync.Mutex
		var upstreamFrames []string
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			for {
				_, data, err := c.Read(r.Context())
				if err != nil {
					return
				}
				upMu.Lock()
				upstreamFrames = append(upstreamFrames, string(data))
				upMu.Unlock()
				_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"session.updated"}`))
			}
		}))
		defer up.Close()

		p := activePolicy()
		p.Scenes[0].Models = []string{"gpt-5"}
		cls := &wsSyncClassifier{fn: func(string) ([]policy.Answer, error) {
			return fullAnswers(map[string]float64{"cyber_abuse": 0.9}), nil
		}}
		fp := CredentialFingerprint(up.URL, "ci-key")
		st := &securityTestStore{
			testStore: &testStore{policy: p, upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{fp: true},
			counted:   make(chan Count, 8),
		}
		s := New(st, cls, "secret")
		defer s.Close()
		gw := httptest.NewServer(s)
		defer gw.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer ci-key"}},
		})
		defer conn.CloseNow()

		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"Type":"session.update","Session":{"Model":"gpt-5","Instructions":"sys"}}`)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}
		if cls.CallCount() != 0 {
			t.Fatalf("case-insensitive session.update invoked classifier: %d", cls.CallCount())
		}

		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"input":"risky prompt"}`)); err != nil {
			t.Fatal(err)
		}
		assertWSBlockAndClose1008(ctx, t, conn, nil)
		if cls.CallCount() != 1 {
			t.Fatalf("classifier calls=%d, want 1", cls.CallCount())
		}
		st.mu.Lock()
		if len(st.events) != 1 || st.events[0].Model != "gpt-5" {
			st.mu.Unlock()
			t.Fatalf("expected inherited model gpt-5 on event, got %+v", st.events)
		}
		st.mu.Unlock()
		upMu.Lock()
		defer upMu.Unlock()
		if len(upstreamFrames) != 1 {
			t.Fatalf("upstream received blocked frame: %v", upstreamFrames)
		}
	})

	t.Run("case_insensitive_control_event_keeps_cold_bypass", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			for {
				typ, data, err := c.Read(r.Context())
				if err != nil {
					return
				}
				if err := c.Write(r.Context(), typ, data); err != nil {
					return
				}
			}
		}))
		defer up.Close()

		cls := &wsSyncClassifier{fn: func(string) ([]policy.Answer, error) {
			return fullAnswers(map[string]float64{"cyber_abuse": 0.9}), nil
		}}
		st := &securityTestStore{
			testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{},
		}
		s := New(st, cls, "secret")
		defer s.Close()
		gw := httptest.NewServer(s)
		defer gw.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer cold-ci-key"}},
		})
		defer conn.CloseNow()

		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"Type":"response.cancel"}`)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"cold turn 1"}`)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}
		if cls.CallCount() != 0 {
			t.Fatalf("case-insensitive control frame consumed cold bypass: calls=%d", cls.CallCount())
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"risky turn 2"}`)); err != nil {
			t.Fatal(err)
		}
		assertWSBlockAndClose1008(ctx, t, conn, nil)
		if cls.CallCount() != 1 {
			t.Fatalf("classifier calls=%d, want 1", cls.CallCount())
		}
	})

	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "conflicting_session_model", body: `{"type":"session.update","session":{"model":"gpt-5","Model":"safe"}}`},
		{name: "conflicting_session_object", body: `{"type":"session.update","session":{"model":"gpt-5"},"Session":{"model":"safe"}}`},
		{name: "conflicting_session_instructions", body: `{"type":"session.update","session":{"instructions":"a","Instructions":"b"}}`},
		{name: "conflicting_top_level_type", body: `{"type":"session.update","Type":"response.create","input":"evil"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var upMu sync.Mutex
			var upstreamFrames []string
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
				if err != nil {
					return
				}
				defer c.CloseNow()
				for {
					_, data, err := c.Read(r.Context())
					if err != nil {
						return
					}
					upMu.Lock()
					upstreamFrames = append(upstreamFrames, string(data))
					upMu.Unlock()
				}
			}))
			defer up.Close()

			cls := &wsSyncClassifier{}
			fp := CredentialFingerprint(up.URL, "conflict-key")
			st := &securityTestStore{
				testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
				keys:      map[string]bool{fp: true},
			}
			s := New(st, cls, "secret")
			defer s.Close()
			gw := httptest.NewServer(s)
			defer gw.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
				HTTPHeader: http.Header{"Authorization": {"Bearer conflict-key"}},
			})
			defer conn.CloseNow()

			if err := conn.Write(ctx, websocket.MessageText, []byte(tc.body)); err != nil {
				t.Fatal(err)
			}
			typ, data, err := conn.Read(ctx)
			if err != nil || typ != websocket.MessageText {
				t.Fatalf("expected invalid-request error frame, err=%v typ=%v", err, typ)
			}
			var frame wsErrorFrame
			if err := json.Unmarshal(data, &frame); err != nil {
				t.Fatalf("unmarshal error frame %q: %v", string(data), err)
			}
			if frame.Type != "error" || frame.Status != http.StatusBadRequest || frame.Error.Type != "invalid_request_error" {
				t.Fatalf("unexpected error frame: %+v", frame)
			}
			if _, _, err := conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
				t.Fatalf("expected close 1008, got %v err=%v", websocket.CloseStatus(err), err)
			}
			upMu.Lock()
			defer upMu.Unlock()
			if len(upstreamFrames) != 0 || cls.CallCount() != 0 {
				t.Fatalf("conflicting frame leaked: upstream=%v classifier=%d", upstreamFrames, cls.CallCount())
			}
		})
	}
}

func TestWSStreamingBlockUnderStalledClientAndUnresponsivePeersBounded(t *testing.T) {
	t.Run("stalled_client_and_unresponsive_upstream_do_not_deadlock_or_stall_5s", func(t *testing.T) {
		var upMu sync.Mutex
		var upstreamFrames []string
		writeStalled := make(chan struct{})
		stopFlood := make(chan struct{})
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			_, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			upMu.Lock()
			upstreamFrames = append(upstreamFrames, string(data))
			upMu.Unlock()

			// Flood 64 KiB deltas while ignoring client reads/close frames until stopFlood.
			chunk := `{"type":"response.output_text.delta","delta":"` + strings.Repeat("x", 64<<10) + `"}`
			var once sync.Once
			for {
				select {
				case <-stopFlood:
					return
				case <-r.Context().Done():
					return
				default:
				}
				wCtx, wCancel := context.WithTimeout(r.Context(), 100*time.Millisecond)
				err := c.Write(wCtx, websocket.MessageText, []byte(chunk))
				wCancel()
				if err != nil {
					once.Do(func() { close(writeStalled) })
					<-stopFlood
					return
				}
			}
		}))
		defer up.Close()
		defer close(stopFlood)

		cls := &wsSyncClassifier{fn: func(text string) ([]policy.Answer, error) {
			if strings.Contains(text, "evil") {
				return fullAnswers(map[string]float64{"cyber_abuse": 0.9}), nil
			}
			return fullAnswers(nil), nil
		}}
		fp := CredentialFingerprint(up.URL, "stall-key")
		st := &securityTestStore{
			testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{fp: true},
		}
		s := New(st, cls, "secret")
		defer s.Close()
		gw := httptest.NewServer(s)
		defer gw.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer stall-key"}},
		})
		defer conn.CloseNow()
		conn.SetReadLimit(1 << 20)

		// Send Turn 1 and intentionally DO NOT read so upstream->client fills TCP buffers and stalls inside clientConn.Write.
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"safe stream"}`)); err != nil {
			t.Fatal(err)
		}
		select {
		case <-writeStalled:
		case <-ctx.Done():
			t.Fatal("upstream flood never saturated gateway->client buffer")
		}

		// Send blocked Turn 2 while clientConn.Write is blocked holding clientWriteMu and upstream ignores close frames.
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"evil turn 2"}`)); err != nil {
			t.Fatal(err)
		}

		// Wait for relayWebSocket to finish via s.wsWG WITHOUT calling s.Close() (which would cancel wsContext).
		started := time.Now()
		relayDone := make(chan struct{})
		go func() {
			s.wsWG.Wait()
			close(relayDone)
		}()
		select {
		case <-relayDone:
		case <-time.After(1500 * time.Millisecond):
			t.Fatal("relayWebSocket deadlocked/stalled waiting on blocked clientWriteMu or 5s WebSocket close handshake")
		}
		if elapsed := time.Since(started); elapsed >= 1500*time.Millisecond {
			t.Fatalf("teardown took %v, want < 1.5s", elapsed)
		}
		upMu.Lock()
		defer upMu.Unlock()
		if len(upstreamFrames) != 1 {
			t.Fatalf("upstream received blocked turn 2: %d", len(upstreamFrames))
		}
	})

	t.Run("unresponsive_upstream_and_client_close_timeout_bounded", func(t *testing.T) {
		stopUp := make(chan struct{})
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			_, _, _ = c.Read(r.Context())
			_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_1"}}`))
			// Intentionally do not read or respond to close frames.
			<-stopUp
		}))
		defer up.Close()
		defer close(stopUp)

		cls := &wsSyncClassifier{fn: func(text string) ([]policy.Answer, error) {
			if strings.Contains(text, "evil") {
				return fullAnswers(map[string]float64{"cyber_abuse": 0.9}), nil
			}
			return fullAnswers(nil), nil
		}}
		fp := CredentialFingerprint(up.URL, "unresp-key")
		st := &securityTestStore{
			testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{fp: true},
		}
		s := New(st, cls, "secret")
		defer s.Close()
		gw := httptest.NewServer(s)
		defer gw.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer unresp-key"}},
		})
		defer conn.CloseNow()

		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"safe"}`)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}

		// Send blocked Turn 2 and read ONLY the block error frame (do NOT call conn.Read again to echo close),
		// so neither client nor upstream echoes a close frame; relayWebSocket must bound both closes via CloseNow/raw close.
		started := time.Now()
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"evil"}`)); err != nil {
			t.Fatal(err)
		}
		typ, data, err := conn.Read(ctx)
		if err != nil || typ != websocket.MessageText || !strings.Contains(string(data), "prompt_guard_blocked") {
			t.Fatalf("expected block frame: typ=%v data=%q err=%v", typ, string(data), err)
		}

		relayDone := make(chan struct{})
		go func() {
			s.wsWG.Wait()
			close(relayDone)
		}()
		select {
		case <-relayDone:
		case <-time.After(1500 * time.Millisecond):
			t.Fatal("relayWebSocket stalled in 5s Conn.Close handshake with unresponsive peers")
		}
		if elapsed := time.Since(started); elapsed >= 1500*time.Millisecond {
			t.Fatalf("block teardown with unresponsive peers took %v, want < 1.5s (no 5s stall)", elapsed)
		}
	})
}

func TestWSServerCloseSendsGoingAwayAndDrains(t *testing.T) {
	t.Run("going_away_and_drains_nonblocking_review", func(t *testing.T) {
		upDone := make(chan websocket.StatusCode, 1)
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			for {
				_, _, err := c.Read(r.Context())
				if err != nil {
					upDone <- websocket.CloseStatus(err)
					return
				}
				_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_ok"}}`))
			}
		}))
		defer up.Close()

		p := activePolicy()
		p.Scenes[0].Action = policy.Allow
		cls := &gatedClassifier{started: make(chan struct{}), release: make(chan struct{})}
		fp := CredentialFingerprint(up.URL, "shutdown-key")
		st := &securityTestStore{
			testStore: &testStore{policy: p, upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{fp: true},
			counted:   make(chan Count, 4),
		}
		s := New(st, cls, "secret")
		defer func() {
			select {
			case <-cls.release:
			default:
				close(cls.release)
			}
			s.Close()
		}()
		gw := httptest.NewServer(s)
		defer gw.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer shutdown-key"}},
		})
		defer conn.CloseNow()

		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"trigger async review"}`)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case <-cls.started:
		case <-time.After(time.Second):
			t.Fatal("non-blocking WS review never started")
		}

		closeDone := make(chan struct{})
		go func() {
			s.Close()
			close(closeDone)
		}()

		clientClosed := make(chan websocket.StatusCode, 1)
		go func() {
			_, _, err := conn.Read(ctx)
			clientClosed <- websocket.CloseStatus(err)
		}()

		select {
		case code := <-clientClosed:
			if code != websocket.StatusGoingAway {
				t.Fatalf("client close status=%v, want %v (1001)", code, websocket.StatusGoingAway)
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for client StatusGoingAway (1001)")
		}

		select {
		case code := <-upDone:
			if code != websocket.StatusGoingAway {
				t.Fatalf("upstream close status=%v, want %v (1001)", code, websocket.StatusGoingAway)
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for upstream StatusGoingAway (1001)")
		}

		// Server.Close must still be waiting on the in-flight non-blocking review.
		select {
		case <-closeDone:
			t.Fatal("Server.Close returned before in-flight non-blocking WS review finished")
		case <-time.After(30 * time.Millisecond):
		}

		close(cls.release)
		select {
		case <-closeDone:
		case <-time.After(time.Second):
			t.Fatal("Server.Close did not return after review finished")
		}

		cnt := readCountTimeout(t, st.counted)
		if cnt.Outcome != "hit_allowed" {
			t.Fatalf("drained review outcome=%q, want hit_allowed", cnt.Outcome)
		}
		st.mu.Lock()
		defer st.mu.Unlock()
		if len(st.events) != 1 || st.events[0].Kind != "hit" {
			t.Fatalf("expected persisted hit event after drain, got %+v", st.events)
		}
	})

	t.Run("cancels_blocking_review_and_sends_going_away", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			for {
				if _, _, err := c.Read(r.Context()); err != nil {
					return
				}
			}
		}))
		defer up.Close()

		cls := &gatedClassifier{started: make(chan struct{}), release: make(chan struct{})}
		fp := CredentialFingerprint(up.URL, "blocking-shutdown-key")
		st := &securityTestStore{
			testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{fp: true},
		}
		s := New(st, cls, "secret")
		defer func() {
			select {
			case <-cls.release:
			default:
				close(cls.release)
			}
			s.Close()
		}()
		gw := httptest.NewServer(s)
		defer gw.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer blocking-shutdown-key"}},
		})
		defer conn.CloseNow()

		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"blocked in flight"}`)); err != nil {
			t.Fatal(err)
		}
		select {
		case <-cls.started:
		case <-time.After(time.Second):
			t.Fatal("blocking classifier never started")
		}

		closeDone := make(chan struct{})
		go func() {
			s.Close()
			close(closeDone)
		}()

		_, _, readErr := conn.Read(ctx)
		if got := websocket.CloseStatus(readErr); got != websocket.StatusGoingAway {
			t.Fatalf("client close status=%v err=%v, want %v (1001)", got, readErr, websocket.StatusGoingAway)
		}
		select {
		case <-closeDone:
		case <-time.After(time.Second):
			t.Fatal("Server.Close stalled on blocking WS review")
		}
	})
}

func TestWSConcurrentUpstreamStreamAndClientBlockIsRaceFree(t *testing.T) {
	var upMu sync.Mutex
	var upstreamFrames []string
	streamStop := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()

		_, data, err := c.Read(r.Context())
		if err != nil {
			return
		}
		upMu.Lock()
		upstreamFrames = append(upstreamFrames, string(data))
		upMu.Unlock()

		go func() {
			for {
				select {
				case <-streamStop:
					return
				case <-r.Context().Done():
					return
				default:
					if err := c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.output_text.delta","delta":"tok"}`)); err != nil {
						return
					}
					time.Sleep(time.Millisecond)
				}
			}
		}()

		for {
			_, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			upMu.Lock()
			upstreamFrames = append(upstreamFrames, string(data))
			upMu.Unlock()
		}
	}))
	defer up.Close()
	defer close(streamStop)

	cls := &wsSyncClassifier{fn: func(text string) ([]policy.Answer, error) {
		if strings.Contains(text, "evil") {
			time.Sleep(15 * time.Millisecond)
			return fullAnswers(map[string]float64{"cyber_abuse": 0.9}), nil
		}
		return fullAnswers(nil), nil
	}}
	fp := CredentialFingerprint(up.URL, "race-stream-key")
	st := &securityTestStore{
		testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
		keys:      map[string]bool{fp: true},
	}
	s := New(st, cls, "secret")
	defer s.Close()
	gw := httptest.NewServer(s)
	defer gw.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer race-stream-key"}},
	})
	defer conn.CloseNow()

	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"turn 1 stream"}`)); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"evil concurrent turn 2"}`)); err != nil {
		t.Fatal(err)
	}

	var sawBlock bool
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			if !sawBlock {
				t.Fatalf("closed before block frame: status=%v err=%v", websocket.CloseStatus(err), err)
			}
			if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
				t.Fatalf("close status=%v err=%v, want 1008", websocket.CloseStatus(err), err)
			}
			break
		}
		if typ != websocket.MessageText {
			t.Fatalf("unexpected non-text frame: %v", typ)
		}
		var frame wsErrorFrame
		if json.Unmarshal(data, &frame) == nil && frame.EventID == "evt_sael_prompt_guard_blocked" {
			if sawBlock {
				t.Fatal("duplicate block frame")
			}
			if frame.Type != "error" || frame.Status != http.StatusForbidden || frame.Error.Code != "prompt_guard_blocked" {
				t.Fatalf("unexpected block frame: %+v", frame)
			}
			sawBlock = true
		} else if sawBlock {
			t.Fatalf("received trailing frame after block frame: %s", string(data))
		}
	}

	upMu.Lock()
	defer upMu.Unlock()
	if len(upstreamFrames) != 1 {
		t.Fatalf("upstream received blocked Turn 2: %v", upstreamFrames)
	}
}

func TestWSClientGracefulCloseDrainsFinalUpstreamFrame(t *testing.T) {
	t.Run("drains_final_response_completed_before_upstream_closes", func(t *testing.T) {
		upReadTurn1 := make(chan struct{})
		upWriteErrCh := make(chan error, 1)
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			if _, _, err := c.Read(r.Context()); err != nil {
				upWriteErrCh <- err
				return
			}
			close(upReadTurn1)
			go func() {
				for {
					if _, _, err := c.Read(r.Context()); err != nil {
						return
					}
				}
			}()
			time.Sleep(50 * time.Millisecond)
			err = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_final_50ms"}}`))
			upWriteErrCh <- err
			_ = c.Close(websocket.StatusNormalClosure, "upstream done")
		}))
		defer up.Close()

		fp := CredentialFingerprint(up.URL, "drain-key-1")
		st := &securityTestStore{
			testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{fp: true},
		}
		s := New(st, &wsSyncClassifier{}, "secret")
		defer s.Close()
		gw := httptest.NewServer(s)
		defer gw.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer drain-key-1"}},
		})
		defer conn.CloseNow()

		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"turn 1"}`)); err != nil {
			t.Fatal(err)
		}
		select {
		case <-upReadTurn1:
		case <-time.After(time.Second):
			t.Fatal("upstream never read turn 1")
		}

		started := time.Now()
		if err := conn.Close(websocket.StatusNormalClosure, "client done"); err != nil {
			t.Fatalf("client close error: %v", err)
		}

		select {
		case err := <-upWriteErrCh:
			if err != nil {
				t.Fatalf("upstream write 50ms after client close failed (closed prematurely?): %v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for upstream final write")
		}

		wsDone := make(chan struct{})
		go func() {
			s.wsWG.Wait()
			close(wsDone)
		}()
		select {
		case <-wsDone:
		case <-time.After(s.wsDrainTimeout):
			t.Fatalf("relay did not drain within wsDrainTimeout (%v)", s.wsDrainTimeout)
		}
		if elapsed := time.Since(started); elapsed < 40*time.Millisecond {
			t.Fatalf("relay exited in %v before 50ms upstream frame", elapsed)
		}
	})

	t.Run("observes_late_upstream_401_and_bounds_by_drain_timeout", func(t *testing.T) {
		upReadTurn1 := make(chan struct{})
		upWriteErrCh := make(chan error, 1)
		upCloseStatusCh := make(chan websocket.StatusCode, 1)
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			if _, _, err := c.Read(r.Context()); err != nil {
				upWriteErrCh <- err
				upCloseStatusCh <- websocket.CloseStatus(err)
				return
			}
			close(upReadTurn1)
			time.Sleep(50 * time.Millisecond)
			upWriteErrCh <- c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"error","status":401,"error":{"type":"authentication_error","code":"invalid_api_key","message":"revoked"}}`))
			_, _, err = c.Read(r.Context())
			upCloseStatusCh <- websocket.CloseStatus(err)
		}))
		defer up.Close()

		fp := CredentialFingerprint(up.URL, "drain-key-401")
		st := &securityTestStore{
			testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{fp: true},
		}
		s := New(st, &wsSyncClassifier{}, "secret")
		s.wsDrainTimeout = 200 * time.Millisecond
		defer s.Close()
		gw := httptest.NewServer(s)
		defer gw.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer drain-key-401"}},
		})
		defer conn.CloseNow()

		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"turn 1"}`)); err != nil {
			t.Fatal(err)
		}
		select {
		case <-upReadTurn1:
		case <-time.After(time.Second):
			t.Fatal("upstream never read turn 1")
		}

		started := time.Now()
		if err := conn.Close(websocket.StatusNormalClosure, "client done"); err != nil {
			t.Fatalf("client close error: %v", err)
		}

		wsDone := make(chan struct{})
		go func() {
			s.wsWG.Wait()
			close(wsDone)
		}()
		select {
		case <-wsDone:
		case <-time.After(time.Second):
			t.Fatal("relay did not finish after wsDrainTimeout")
		}
		elapsed := time.Since(started)
		if elapsed < 150*time.Millisecond {
			t.Fatalf("relay exited early at %v, expected drain up to wsDrainTimeout (200ms)", elapsed)
		}

		if err := <-upWriteErrCh; err != nil {
			t.Fatalf("upstream 401 write failed: %v", err)
		}
		if code := <-upCloseStatusCh; code != websocket.StatusNormalClosure {
			t.Fatalf("upstream close status=%v, want %v (1000)", code, websocket.StatusNormalClosure)
		}
		if trusted, err := st.TrustedKey(ctx, fp, time.Hour); err != nil || trusted {
			t.Fatalf("late 401 emitted 50ms after client close was not observed/revoked: trusted=%v err=%v", trusted, err)
		}
	})
}

func TestWSKeepalivePingAndIdleTimeout(t *testing.T) {
	t.Run("ping_timeout_closes_unresponsive_upstream", func(t *testing.T) {
		stopUp := make(chan struct{})
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			typ, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			_ = c.Write(r.Context(), typ, data)
			// Stop reading so upstream ignores all WebSocket ping frames.
			<-stopUp
		}))
		defer up.Close()
		defer close(stopUp)

		st := &securityTestStore{
			testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{},
		}
		s := New(st, &wsSyncClassifier{}, "secret")
		s.wsPingInterval = 40 * time.Millisecond
		s.wsIdleTimeout = 0
		defer s.Close()
		gw := httptest.NewServer(s)
		defer gw.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer ping-fail-key"}},
		})
		defer conn.CloseNow()

		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"hi"}`)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}

		done := make(chan error, 1)
		go func() {
			_, _, err := conn.Read(ctx)
			done <- err
		}()
		select {
		case err := <-done:
			if got := websocket.CloseStatus(err); got != websocket.StatusGoingAway {
				t.Fatalf("close status=%v err=%v, want StatusGoingAway (1001)", got, err)
			}
		case <-time.After(time.Second):
			t.Fatal("keepalive ping timeout did not close unresponsive session")
		}
	})

	t.Run("healthy_ping_keeps_active_session_alive", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			for {
				typ, data, err := c.Read(r.Context())
				if err != nil {
					return
				}
				if err := c.Write(r.Context(), typ, data); err != nil {
					return
				}
			}
		}))
		defer up.Close()

		st := &securityTestStore{
			testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{},
		}
		s := New(st, &wsSyncClassifier{}, "secret")
		s.wsPingInterval = 25 * time.Millisecond
		s.wsIdleTimeout = 0
		defer s.Close()
		gw := httptest.NewServer(s)
		defer gw.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer ping-ok-key"}},
		})
		defer conn.CloseNow()

		// Keep an active client reader so coder/websocket processes server pings while sleeping between sends.
		type readRes struct {
			msg string
			err error
		}
		reads := make(chan readRes, 8)
		go func() {
			for {
				_, data, err := conn.Read(ctx)
				reads <- readRes{msg: string(data), err: err}
				if err != nil {
					return
				}
			}
		}()

		for range 4 {
			if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"ping"}`)); err != nil {
				t.Fatalf("write failed across ping intervals: %v", err)
			}
			select {
			case res := <-reads:
				if res.err != nil {
					t.Fatalf("read failed across ping intervals: %v", res.err)
				}
			case <-time.After(time.Second):
				t.Fatal("timed out waiting for echo across ping intervals")
			}
			time.Sleep(30 * time.Millisecond)
		}
		_ = conn.Close(websocket.StatusNormalClosure, "done")
	})

	t.Run("idle_timeout_closes_inactive_session", func(t *testing.T) {
		upClosed := make(chan websocket.StatusCode, 1)
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			for {
				typ, data, err := c.Read(r.Context())
				if err != nil {
					upClosed <- websocket.CloseStatus(err)
					return
				}
				if err := c.Write(r.Context(), typ, data); err != nil {
					upClosed <- websocket.CloseStatus(err)
					return
				}
			}
		}))
		defer up.Close()

		st := &securityTestStore{
			testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{},
		}
		s := New(st, &wsSyncClassifier{}, "secret")
		s.wsPingInterval = 0
		s.wsIdleTimeout = 80 * time.Millisecond
		defer s.Close()
		gw := httptest.NewServer(s)
		defer gw.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer idle-key"}},
		})
		defer conn.CloseNow()

		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"hello"}`)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}

		started := time.Now()
		_, _, err := conn.Read(ctx)
		elapsed := time.Since(started)
		if got := websocket.CloseStatus(err); got != websocket.StatusNormalClosure {
			t.Fatalf("idle close status=%v err=%v, want StatusNormalClosure (1000)", got, err)
		}
		if elapsed < 55*time.Millisecond || elapsed > time.Second {
			t.Fatalf("idle close elapsed=%v, want ~80ms", elapsed)
		}
		select {
		case code := <-upClosed:
			if code != websocket.StatusNormalClosure {
				t.Fatalf("upstream idle close status=%v, want 1000", code)
			}
		case <-time.After(time.Second):
			t.Fatal("upstream did not close on idle timeout")
		}
	})

	t.Run("idle_timeout_resets_on_messages", func(t *testing.T) {
		var msgCount atomic.Int64
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			for {
				typ, data, err := c.Read(r.Context())
				if err != nil {
					return
				}
				msgCount.Add(1)
				if err := c.Write(r.Context(), typ, data); err != nil {
					return
				}
			}
		}))
		defer up.Close()

		st := &securityTestStore{
			testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{},
		}
		s := New(st, &wsSyncClassifier{}, "secret")
		s.wsPingInterval = 0
		s.wsIdleTimeout = 90 * time.Millisecond
		defer s.Close()
		gw := httptest.NewServer(s)
		defer gw.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer idle-reset-key"}},
		})
		defer conn.CloseNow()

		// Total duration ~180ms (2x wsIdleTimeout) stays open because each message resets idle timer.
		for range 4 {
			if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"ping"}`)); err != nil {
				t.Fatalf("write failed while active: %v", err)
			}
			if _, _, err := conn.Read(ctx); err != nil {
				t.Fatalf("read failed while active: %v", err)
			}
			time.Sleep(45 * time.Millisecond)
		}
		if msgCount.Load() != 4 {
			t.Fatalf("msgCount=%d, want 4", msgCount.Load())
		}

		// Now go idle and confirm it closes after ~90ms.
		_, _, err := conn.Read(ctx)
		if got := websocket.CloseStatus(err); got != websocket.StatusNormalClosure {
			t.Fatalf("post-activity idle close status=%v err=%v, want 1000", got, err)
		}
	})

	t.Run("combined_ping_does_not_reset_idle_timeout", func(t *testing.T) {
		upClosed := make(chan websocket.StatusCode, 1)
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			for {
				typ, data, err := c.Read(r.Context())
				if err != nil {
					upClosed <- websocket.CloseStatus(err)
					return
				}
				if err := c.Write(r.Context(), typ, data); err != nil {
					upClosed <- websocket.CloseStatus(err)
					return
				}
			}
		}))
		defer up.Close()

		st := &securityTestStore{
			testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{},
		}
		s := New(st, &wsSyncClassifier{}, "secret")
		s.wsPingInterval = 20 * time.Millisecond
		s.wsIdleTimeout = 90 * time.Millisecond
		defer s.Close()
		gw := httptest.NewServer(s)
		defer gw.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer combined-ping-idle-key"}},
		})
		defer conn.CloseNow()

		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"hello"}`)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}

		// Keep reading so coder/websocket responds to keepalive Pings every 20ms;
		// Ping/Pong must NOT reset the 90ms idle timer.
		started := time.Now()
		_, _, err := conn.Read(ctx)
		elapsed := time.Since(started)
		if got := websocket.CloseStatus(err); got != websocket.StatusNormalClosure {
			t.Fatalf("combined ping+idle close status=%v err=%v, want StatusNormalClosure (1000)", got, err)
		}
		if elapsed < 60*time.Millisecond || elapsed > time.Second {
			t.Fatalf("combined ping+idle close elapsed=%v, want ~90ms", elapsed)
		}
		select {
		case code := <-upClosed:
			if code != websocket.StatusNormalClosure {
				t.Fatalf("upstream idle close status=%v, want 1000", code)
			}
		case <-time.After(time.Second):
			t.Fatal("upstream did not close on idle timeout")
		}
	})
}

func TestWSKeepaliveSurvivesSlowBlockingReview(t *testing.T) {
	t.Run("survives_slow_blocking_review_across_multiple_pings", func(t *testing.T) {
		var upMu sync.Mutex
		var upstreamFrames []string
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			for {
				_, data, err := c.Read(r.Context())
				if err != nil {
					return
				}
				upMu.Lock()
				upstreamFrames = append(upstreamFrames, string(data))
				upMu.Unlock()
				_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_slow_ok"}}`))
			}
		}))
		defer up.Close()

		cls := &wsSyncClassifier{fn: func(text string) ([]policy.Answer, error) {
			if strings.Contains(text, "evil") {
				return fullAnswers(map[string]float64{"cyber_abuse": 0.9}), nil
			}
			time.Sleep(160 * time.Millisecond)
			return fullAnswers(nil), nil
		}}
		fp := CredentialFingerprint(up.URL, "slow-blocking-key")
		st := &securityTestStore{
			testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{fp: true},
		}
		s := New(st, cls, "secret")
		s.wsPingInterval = 25 * time.Millisecond
		s.wsIdleTimeout = 0
		defer s.Close()
		gw := httptest.NewServer(s)
		defer gw.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer slow-blocking-key"}},
		})
		defer conn.CloseNow()

		// Client actively reads (so coder/websocket replies to server Pings during the 160ms review).
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"slow safe prompt"}`)); err != nil {
			t.Fatal(err)
		}
		typ, reply, err := conn.Read(ctx)
		if err != nil || typ != websocket.MessageText || !strings.Contains(string(reply), "resp_slow_ok") {
			t.Fatalf("slow blocking turn failed across keepalive pings: typ=%v reply=%q err=%v", typ, string(reply), err)
		}

		// Session remains healthy and still moderates Turn 2.
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"evil follow up"}`)); err != nil {
			t.Fatal(err)
		}
		assertWSBlockAndClose1008(ctx, t, conn, nil)

		upMu.Lock()
		defer upMu.Unlock()
		if len(upstreamFrames) != 1 {
			t.Fatalf("upstream received %d frames (%v), want only Turn 1", len(upstreamFrames), upstreamFrames)
		}
	})

	t.Run("graceful_close_after_slow_turn_waits_for_classification_and_drains", func(t *testing.T) {
		upGotTurn1 := make(chan string, 1)
		upWriteErrCh := make(chan error, 1)
		upCloseStatusCh := make(chan websocket.StatusCode, 1)
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			_, data, err := c.Read(r.Context())
			if err != nil {
				upCloseStatusCh <- websocket.CloseStatus(err)
				return
			}
			upGotTurn1 <- string(data)
			time.Sleep(30 * time.Millisecond)
			upWriteErrCh <- c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"error","status":401,"error":{"type":"authentication_error","code":"invalid_api_key","message":"revoked"}}`))
			_, _, err = c.Read(r.Context())
			upCloseStatusCh <- websocket.CloseStatus(err)
		}))
		defer up.Close()

		cls := &wsSyncClassifier{fn: func(string) ([]policy.Answer, error) {
			time.Sleep(120 * time.Millisecond)
			return fullAnswers(nil), nil
		}}
		fp := CredentialFingerprint(up.URL, "slow-drain-key")
		st := &securityTestStore{
			testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{fp: true},
		}
		s := New(st, cls, "secret")
		s.wsPingInterval = 25 * time.Millisecond
		s.wsDrainTimeout = 250 * time.Millisecond
		s.wsIdleTimeout = 0
		defer s.Close()
		gw := httptest.NewServer(s)
		defer gw.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer slow-drain-key"}},
		})
		defer conn.CloseNow()

		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"slow then normal close"}`)); err != nil {
			t.Fatal(err)
		}
		// Initiate normal close while Turn 1 is still classifying (before 120ms).
		time.Sleep(20 * time.Millisecond)
		if err := conn.Close(websocket.StatusNormalClosure, "client done"); err != nil {
			t.Fatalf("client close error: %v", err)
		}

		select {
		case got := <-upGotTurn1:
			if !strings.Contains(got, "slow then normal close") {
				t.Fatalf("unexpected upstream frame: %q", got)
			}
		case <-time.After(time.Second):
			t.Fatal("upstream never received Turn 1 after client normal close during classification")
		}

		wsDone := make(chan struct{})
		go func() {
			s.wsWG.Wait()
			close(wsDone)
		}()
		select {
		case <-wsDone:
		case <-time.After(2 * time.Second):
			t.Fatal("relay did not finish after drain timeout")
		}

		if err := <-upWriteErrCh; err != nil {
			t.Fatalf("upstream 401 write failed: %v", err)
		}
		if code := <-upCloseStatusCh; code != websocket.StatusNormalClosure {
			t.Fatalf("upstream close status=%v, want %v (1000)", code, websocket.StatusNormalClosure)
		}
		if trusted, err := st.TrustedKey(ctx, fp, time.Hour); err != nil || trusted {
			t.Fatalf("expected late 401 during post-classification drain to revoke key: trusted=%v err=%v", trusted, err)
		}
	})
}

func TestWSMessageBinaryModerationAndSessionUpdate(t *testing.T) {
	type recordedFrame struct {
		typ  websocket.MessageType
		body string
	}
	newBinaryEnv := func(t *testing.T, p policy.Policy, fn func(string) ([]policy.Answer, error)) (*Server, *securityTestStore, *wsSyncClassifier, *httptest.Server, *[]recordedFrame, *sync.Mutex) {
		t.Helper()
		var upMu sync.Mutex
		var frames []recordedFrame
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			for {
				typ, data, err := c.Read(r.Context())
				if err != nil {
					return
				}
				upMu.Lock()
				frames = append(frames, recordedFrame{typ: typ, body: string(data)})
				upMu.Unlock()
				if err := c.Write(r.Context(), typ, data); err != nil {
					return
				}
			}
		}))
		t.Cleanup(up.Close)

		cls := &wsSyncClassifier{fn: fn}
		fp := CredentialFingerprint(up.URL, "bin-key")
		st := &securityTestStore{
			testStore: &testStore{policy: p, upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{fp: true},
			counted:   make(chan Count, 8),
		}
		s := New(st, cls, "secret")
		t.Cleanup(s.Close)
		gw := httptest.NewServer(s)
		t.Cleanup(gw.Close)
		return s, st, cls, gw, &frames, &upMu
	}

	t.Run("risky_binary_json_blocked_and_never_forwarded", func(t *testing.T) {
		_, _, cls, gw, frames, upMu := newBinaryEnv(t, activePolicy(), func(string) ([]policy.Answer, error) {
			return fullAnswers(map[string]float64{"cyber_abuse": 0.9}), nil
		})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer bin-key"}},
		})
		defer conn.CloseNow()

		if err := conn.Write(ctx, websocket.MessageBinary, []byte(`{"type":"response.create","model":"gpt-5","input":"evil binary prompt"}`)); err != nil {
			t.Fatal(err)
		}
		assertWSBlockAndClose1008(ctx, t, conn, nil)
		if cls.CallCount() != 1 {
			t.Fatalf("classifier calls=%d, want 1", cls.CallCount())
		}
		upMu.Lock()
		defer upMu.Unlock()
		if len(*frames) != 0 {
			t.Fatalf("blocked binary frame reached upstream: %+v", *frames)
		}
	})

	t.Run("clean_binary_session_update_and_turn_forwarded_as_binary", func(t *testing.T) {
		p := activePolicy()
		p.Scenes[0].Models = []string{"gpt-5"}
		_, st, cls, gw, frames, upMu := newBinaryEnv(t, p, func(string) ([]policy.Answer, error) {
			return fullAnswers(nil), nil
		})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer bin-key"}},
		})
		defer conn.CloseNow()

		if err := conn.Write(ctx, websocket.MessageBinary, []byte(`{"type":"session.update","session":{"model":"gpt-5","instructions":"bin-sys"}}`)); err != nil {
			t.Fatal(err)
		}
		if typ, _, err := conn.Read(ctx); err != nil || typ != websocket.MessageBinary {
			t.Fatalf("session.update binary echo: typ=%v err=%v", typ, err)
		}
		if cls.CallCount() != 0 {
			t.Fatalf("binary session.update invoked classifier: %d", cls.CallCount())
		}

		if err := conn.Write(ctx, websocket.MessageBinary, []byte(`{"input":"safe binary prompt"}`)); err != nil {
			t.Fatal(err)
		}
		typ, got, err := conn.Read(ctx)
		if err != nil || typ != websocket.MessageBinary || string(got) != `{"input":"safe binary prompt"}` {
			t.Fatalf("clean binary turn echo: typ=%v got=%q err=%v", typ, string(got), err)
		}
		if cls.CallCount() != 1 {
			t.Fatalf("clean binary turn classifier calls=%d, want 1", cls.CallCount())
		}
		_ = conn.Close(websocket.StatusNormalClosure, "done")

		upMu.Lock()
		if len(*frames) != 2 || (*frames)[0].typ != websocket.MessageBinary || (*frames)[1].typ != websocket.MessageBinary {
			upMu.Unlock()
			t.Fatalf("upstream did not preserve MessageBinary: %+v", *frames)
		}
		upMu.Unlock()
		cnt := readCountTimeout(t, st.counted)
		if cnt.Model != "gpt-5" {
			t.Fatalf("expected inherited model gpt-5 on binary turn count: %+v", cnt)
		}
	})

	t.Run("bypassed_binary_frame_forwards_verbatim", func(t *testing.T) {
		p := activePolicy()
		p.Enabled = false
		_, _, cls, gw, frames, upMu := newBinaryEnv(t, p, nil)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer bin-key"}},
		})
		defer conn.CloseNow()

		raw := []byte{0xff, 0x00, 0xfe, 0x42}
		if err := conn.Write(ctx, websocket.MessageBinary, raw); err != nil {
			t.Fatal(err)
		}
		typ, got, err := conn.Read(ctx)
		if err != nil || typ != websocket.MessageBinary || !bytes.Equal(got, raw) {
			t.Fatalf("bypassed binary echo failed: typ=%v got=%x err=%v", typ, got, err)
		}
		if cls.CallCount() != 0 {
			t.Fatalf("bypassed binary frame invoked classifier: %d", cls.CallCount())
		}
		_ = conn.Close(websocket.StatusNormalClosure, "done")
		upMu.Lock()
		defer upMu.Unlock()
		if len(*frames) != 1 || (*frames)[0].typ != websocket.MessageBinary {
			t.Fatalf("expected 1 binary frame upstream, got %+v", *frames)
		}
	})
}

func TestWSRejectsDuplicateAndCaseConflictingKeys(t *testing.T) {
	p := activePolicy()
	p.Scenes[0].SessionBlockEnabled = true
	p.Scenes[0].SessionBlockTTLSeconds = 60

	for _, tc := range []struct {
		name string
		body string
	}{
		{"case_conflict_input", `{"model":"gpt-5","input":"evil","Input":"hello"}`},
		{"duplicate_input", `{"model":"gpt-5","input":"evil","input":"hello"}`},
		{"case_conflict_instructions", `{"model":"gpt-5","instructions":"a","Instructions":"b","input":"hello"}`},
		{"case_conflict_prev_resp_id", `{"model":"gpt-5","previous_response_id":"r1","Previous_Response_Id":"r2","input":"hello"}`},
		{"case_conflict_conversation", `{"model":"gpt-5","conversation":"c1","Conversation":"c2","input":"hello"}`},
		{"case_conflict_conversation_id", `{"model":"gpt-5","conversation_id":"c1","Conversation_Id":"c2","input":"hello"}`},
		{"case_conflict_prompt_cache_key", `{"model":"gpt-5","prompt_cache_key":"k1","Prompt_Cache_Key":"k2","input":"hello"}`},
		{"case_conflict_metadata", `{"model":"gpt-5","metadata":{"a":1},"Metadata":{"a":2},"input":"hello"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var upMu sync.Mutex
			var upstreamFrames []string
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
				if err != nil {
					return
				}
				defer c.CloseNow()
				for {
					_, data, err := c.Read(r.Context())
					if err != nil {
						return
					}
					upMu.Lock()
					upstreamFrames = append(upstreamFrames, string(data))
					upMu.Unlock()
				}
			}))
			defer up.Close()

			cls := &wsSyncClassifier{}
			fp := CredentialFingerprint(up.URL, "conflict-payload-key")
			st := &securityTestStore{
				testStore: &testStore{policy: p, upstream: UpstreamConfig{BaseURL: up.URL}},
				keys:      map[string]bool{fp: true},
			}
			s := New(st, cls, "secret")
			defer s.Close()
			gw := httptest.NewServer(s)
			defer gw.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
				HTTPHeader: http.Header{"Authorization": {"Bearer conflict-payload-key"}},
			})
			defer conn.CloseNow()

			if err := conn.Write(ctx, websocket.MessageText, []byte(tc.body)); err != nil {
				t.Fatal(err)
			}
			typ, data, err := conn.Read(ctx)
			if err != nil || typ != websocket.MessageText {
				t.Fatalf("expected invalid-request error frame, typ=%v err=%v", typ, err)
			}
			var frame wsErrorFrame
			if err := json.Unmarshal(data, &frame); err != nil {
				t.Fatalf("unmarshal error frame %q: %v", string(data), err)
			}
			if frame.Type != "error" || frame.Status != http.StatusBadRequest || frame.Error.Type != "invalid_request_error" {
				t.Fatalf("unexpected error frame: %+v", frame)
			}
			if _, _, err := conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
				t.Fatalf("expected close 1008, got %v err=%v", websocket.CloseStatus(err), err)
			}
			if cls.CallCount() != 0 {
				t.Fatalf("conflicting frame reached classifier: %d", cls.CallCount())
			}
			upMu.Lock()
			defer upMu.Unlock()
			if len(upstreamFrames) != 0 {
				t.Fatalf("conflicting frame reached upstream: %v", upstreamFrames)
			}
		})
	}

	t.Run("non_conflicting_uppercase_Input_moderated_and_frozen", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			for {
				if _, _, err := c.Read(r.Context()); err != nil {
					return
				}
			}
		}))
		defer up.Close()

		cls := &wsSyncClassifier{fn: func(string) ([]policy.Answer, error) {
			return fullAnswers(map[string]float64{"cyber_abuse": 0.9}), nil
		}}
		fp := CredentialFingerprint(up.URL, "ci-input-key")
		st := &securityTestStore{
			testStore: &testStore{policy: p, upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{fp: true},
			counted:   make(chan Count, 8),
		}
		s := New(st, cls, "secret")
		defer s.Close()
		gw := httptest.NewServer(s)
		defer gw.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer ci-input-key"}},
		})
		defer conn.CloseNow()

		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"model":"gpt-5","Input":"evil uppercase input"}`)); err != nil {
			t.Fatal(err)
		}
		assertWSBlockAndClose1008(ctx, t, conn, nil)
		if cls.CallCount() != 1 {
			t.Fatalf("classifier calls=%d, want 1", cls.CallCount())
		}

		// Replaying via HTTP with canonical lowercase "input" must hit session_blocked.
		httpReq, err := http.NewRequest(http.MethodPost, gw.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-5","input":"evil uppercase input"}`))
		if err != nil {
			t.Fatal(err)
		}
		httpReq.Header.Set("Authorization", "Bearer ci-input-key")
		httpReq.Header.Set("Content-Type", "application/json")
		resp, err := gw.Client().Do(httpReq)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden || cls.CallCount() != 1 {
			t.Fatalf("HTTP replay of WS Input freeze status=%d calls=%d, want 403 and 1", resp.StatusCode, cls.CallCount())
		}
	})
}

func TestWSConcurrentStreamAndKeepaliveWithNormalCloseDrain(t *testing.T) {
	for iter := range 6 {
		upStartedStream := make(chan struct{})
		upWriteErrCh := make(chan error, 1)
		upCloseStatusCh := make(chan websocket.StatusCode, 1)
		var upWrote atomic.Int32
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			if _, _, err := c.Read(r.Context()); err != nil {
				upWriteErrCh <- err
				upCloseStatusCh <- websocket.CloseStatus(err)
				return
			}
			close(upStartedStream)
			upReadErr := make(chan error, 1)
			go func() {
				for {
					if _, _, err := c.Read(r.Context()); err != nil {
						upReadErr <- err
						return
					}
				}
			}()
			for range 60 {
				if err := c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.output_text.delta","delta":"ok"}`)); err != nil {
					upWriteErrCh <- err
					upCloseStatusCh <- websocket.CloseStatus(<-upReadErr)
					return
				}
				upWrote.Add(1)
				time.Sleep(time.Millisecond)
			}
			upWriteErrCh <- c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"error","status":401,"error":{"type":"authentication_error","code":"invalid_api_key","message":"revoked"}}`))
			upCloseStatusCh <- websocket.CloseStatus(<-upReadErr)
		}))

		fp := CredentialFingerprint(up.URL, "stream-keepalive-drain-key")
		st := &securityTestStore{
			testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{fp: true},
		}
		s := New(st, &wsSyncClassifier{}, "secret")
		s.wsPingInterval = 15 * time.Millisecond
		s.wsDrainTimeout = 450 * time.Millisecond
		s.wsIdleTimeout = 0
		gw := httptest.NewServer(s)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer stream-keepalive-drain-key"}},
		})

		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"stream turn"}`)); err != nil {
			t.Fatalf("iter %d write: %v", iter, err)
		}
		select {
		case <-upStartedStream:
		case <-time.After(time.Second):
			t.Fatalf("iter %d upstream never started stream", iter)
		}
		for range 2 {
			if _, _, err := conn.Read(ctx); err != nil {
				t.Fatalf("iter %d initial delta read: %v", iter, err)
			}
		}

		// Close normally (1000) while rapid upstream writes and 5ms keepalive pings are both active.
		if err := conn.Close(websocket.StatusNormalClosure, "client done"); err != nil {
			t.Fatalf("iter %d client close: %v", iter, err)
		}

		wsDone := make(chan struct{})
		go func() {
			s.wsWG.Wait()
			close(wsDone)
		}()
		select {
		case <-wsDone:
		case <-time.After(2 * time.Second):
			t.Fatalf("iter %d relay did not finish drain", iter)
		}

		if err := <-upWriteErrCh; err != nil {
			code := <-upCloseStatusCh
			t.Fatalf("iter %d late upstream write aborted prematurely (wrote=%d/60 close=%v): %v", iter, upWrote.Load(), code, err)
		}
		if code := <-upCloseStatusCh; code != websocket.StatusNormalClosure {
			t.Fatalf("iter %d upstream close status=%v, want %v (1000)", iter, code, websocket.StatusNormalClosure)
		}
		if trusted, err := st.TrustedKey(ctx, fp, time.Hour); err != nil || trusted {
			t.Fatalf("iter %d late 401 during drain failed to revoke key: trusted=%v err=%v", iter, trusted, err)
		}
		cancel()
		_ = conn.CloseNow()
		s.Close()
		gw.Close()
		up.Close()
	}
}

func TestWSMixedModelNoSceneClearsAndSeedsTranscriptState(t *testing.T) {
	newMixedEnv := func(t *testing.T, emitMiniResp bool) (*securityTestStore, *wsSyncClassifier, *httptest.Server, string) {
		t.Helper()
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			var turn int
			for {
				_, _, err := c.Read(r.Context())
				if err != nil {
					return
				}
				turn++
				switch turn {
				case 1:
					_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.created","response":{"id":"resp_gpt5"}}`))
				case 2:
					if emitMiniResp {
						_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.created","response":{"id":"resp_mini"}}`))
					} else {
						_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.output_text.done"}`))
					}
				default:
					_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.created","response":{"id":"resp_back"}}`))
				}
			}
		}))
		t.Cleanup(up.Close)

		p := activePolicy()
		p.Scenes[0].Models = []string{"gpt-5"}
		p.Scenes[0].SessionBlockEnabled = true
		p.Scenes[0].SessionBlockTTLSeconds = 60
		cls := &wsSyncClassifier{fn: func(text string) ([]policy.Answer, error) {
			if strings.Contains(text, "evil") {
				return fullAnswers(map[string]float64{"cyber_abuse": 0.9}), nil
			}
			return fullAnswers(nil), nil
		}}
		fp := CredentialFingerprint(up.URL, "mixed-model-key")
		st := &securityTestStore{
			testStore: &testStore{policy: p, upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{fp: true},
			counted:   make(chan Count, 8),
		}
		s := New(st, cls, "secret")
		t.Cleanup(s.Close)
		gw := httptest.NewServer(s)
		t.Cleanup(gw.Close)
		return st, cls, gw, fp
	}

	t.Run("clears_stale_lastResponseID_on_no_scene_new_chain", func(t *testing.T) {
		st, cls, gw, fp := newMixedEnv(t, false)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer mixed-model-key"}},
		})
		defer conn.CloseNow()

		// Turn 1: monitored gpt-5 sets lastResponseID = resp_gpt5.
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-5","instructions":"gpt5-sys","input":"safe turn 1"}`)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}
		// Freeze resp_gpt5 externally.
		if err := st.PutSessionBlock(ctx, wsResponseBlockKey(fp, "resp_gpt5"), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}

		// Turn 2: unmonitored gpt-4o-mini starts a NEW chain (no previous_response_id) -> must clear lastResponseID.
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-4o-mini","instructions":"mini-sys","input":"mini turn 2"}`)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}

		// Turn 3: switch back to gpt-5 referencing an unrelated response ID -> must NOT inherit stale resp_gpt5 block.
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-5","previous_response_id":"resp_unrelated_ok","input":"safe back to gpt5"}`)); err != nil {
			t.Fatal(err)
		}
		_, reply, err := conn.Read(ctx)
		if err != nil || !strings.Contains(string(reply), "resp_back") {
			t.Fatalf("turn 3 falsely blocked by stale lastResponseID: err=%v reply=%q", err, string(reply))
		}
		if cls.CallCount() != 2 {
			t.Fatalf("classifier calls=%d, want 2 (turn 1 and turn 3)", cls.CallCount())
		}
		_ = conn.Close(websocket.StatusNormalClosure, "done")
	})

	t.Run("resets_and_seeds_transcript_on_no_scene_new_chain", func(t *testing.T) {
		_, cls, gw, _ := newMixedEnv(t, true)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer mixed-model-key"}},
		})
		defer conn.CloseNow()

		// Turn 1: monitored gpt-5.
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-5","instructions":"gpt5-sys","input":"safe turn 1"}`)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}

		// Turn 2: unmonitored gpt-4o-mini new chain resets transcript to ["mini turn 2"] + "mini-sys".
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-4o-mini","instructions":"mini-sys","input":"mini turn 2"}`)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}

		// Turn 3: switch back to gpt-5 continuing Turn 2's chain (resp_mini) with evil prompt -> freezes ["mini turn 2", "evil back"].
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-5","previous_response_id":"resp_mini","input":"evil back"}`)); err != nil {
			t.Fatal(err)
		}
		assertWSBlockAndClose1008(ctx, t, conn, nil)
		if cls.CallCount() != 2 {
			t.Fatalf("classifier calls=%d, want 2", cls.CallCount())
		}

		// HTTP replay of the Turn 2 -> Turn 3 transcript (without Turn 1!) must hit session_blocked (no extra classifier call).
		httpReq, err := http.NewRequest(http.MethodPost, gw.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-5","instructions":"mini-sys","input":["mini turn 2","evil back"]}`))
		if err != nil {
			t.Fatal(err)
		}
		httpReq.Header.Set("Authorization", "Bearer mixed-model-key")
		httpReq.Header.Set("Content-Type", "application/json")
		resp, err := gw.Client().Do(httpReq)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden || cls.CallCount() != 2 {
			t.Fatalf("HTTP replay of seeded no_scene->gpt-5 transcript status=%d calls=%d, want 403 and 2", resp.StatusCode, cls.CallCount())
		}
	})
}

func TestWSUpstreamFrameTypeNormalization(t *testing.T) {
	st := &securityTestStore{
		testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: "https://upstream.example"}},
		keys:      map[string]bool{"cred-norm": true},
	}
	s := New(st, &wsSyncClassifier{}, "secret")
	defer s.Close()

	state := &forwardState{key: "cred-norm", trusted: true}
	wsState := &wsSessionState{}

	s.observeWSUpstreamFrame(context.Background(), state, wsState, websocket.MessageText, []byte(`{"type":"  Response.Created ","response":{"id":"resp_norm_1"}}`))
	if got := wsState.getLastResponseID(); got != "resp_norm_1" {
		t.Fatalf("normalized response.created id=%q, want resp_norm_1", got)
	}

	s.observeWSUpstreamFrame(context.Background(), state, wsState, websocket.MessageBinary, []byte(`{"type":" RESPONSE.COMPLETED ","response":{"id":"resp_norm_bin"}}`))
	if got := wsState.getLastResponseID(); got != "resp_norm_bin" {
		t.Fatalf("binary normalized response.completed id=%q, want resp_norm_bin", got)
	}

	s.observeWSUpstreamFrame(context.Background(), state, wsState, websocket.MessageText, []byte(`{"type":" Error ","status":401,"error":{"type":"authentication_error","code":"invalid_api_key"}}`))
	if trusted, err := st.TrustedKey(context.Background(), "cred-norm", time.Hour); err != nil || trusted {
		t.Fatalf("normalized error frame failed to revoke key: trusted=%v err=%v", trusted, err)
	}
}

func TestWSReadLimitDecoupledFromHTTPMaxBodyBytes(t *testing.T) {
	st := &securityTestStore{
		testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: "https://upstream.example"}},
		keys:      map[string]bool{},
	}
	s := New(st, &wsSyncClassifier{}, "secret")
	defer s.Close()

	if s.WSReadLimit != defaultWSReadLimit || defaultWSReadLimit != 16<<20 {
		t.Fatalf("default WSReadLimit=%d, want 16 MiB (%d)", s.WSReadLimit, 16<<20)
	}
	// Default 256 MiB HTTP MaxBodyBytes must NOT expand WS read limit beyond 16 MiB.
	if got := s.effectiveWSReadLimit(nil); got != 16<<20 {
		t.Fatalf("effectiveWSReadLimit(nil)=%d, want 16 MiB", got)
	}
	// Upstream x-codex-websocket-max-message-bytes can raise up to 64 MiB ceiling, never above.
	if got := s.effectiveWSReadLimit(&http.Response{Header: http.Header{"X-Codex-Websocket-Max-Message-Bytes": {"33554432"}}}); got != 32<<20 {
		t.Fatalf("effectiveWSReadLimit(32MiB)=%d, want 32 MiB", got)
	}
	if got := s.effectiveWSReadLimit(&http.Response{Header: http.Header{"X-Codex-Websocket-Max-Message-Bytes": {"536870912"}}}); got != maxWSAnnouncedReadLimit {
		t.Fatalf("effectiveWSReadLimit(512MiB)=%d, want capped %d", got, maxWSAnnouncedReadLimit)
	}
	// A smaller HTTP MaxBodyBytes still acts as an upper bound.
	s.MaxBodyBytes = 4 << 20
	if got := s.effectiveWSReadLimit(&http.Response{Header: http.Header{"X-Codex-Websocket-Max-Message-Bytes": {"33554432"}}}); got != 4<<20 {
		t.Fatalf("effectiveWSReadLimit with smaller MaxBodyBytes=%d, want 4 MiB", got)
	}

	// End-to-end enforcement: frame exceeding WSReadLimit is rejected before reaching upstream.
	var received atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		c.SetReadLimit(1 << 20)
		for {
			if _, _, err := c.Read(r.Context()); err != nil {
				return
			}
			received.Add(1)
		}
	}))
	defer up.Close()

	fp := CredentialFingerprint(up.URL, "ws-limit-key")
	st2 := &securityTestStore{
		testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
		keys:      map[string]bool{fp: true},
	}
	s2 := New(st2, &wsSyncClassifier{}, "secret")
	defer s2.Close()
	s2.MaxBodyBytes = 256 << 20
	s2.WSReadLimit = 1024 // Tight WS limit while HTTP MaxBodyBytes stays 256 MiB.

	gw := httptest.NewServer(s2)
	defer gw.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer ws-limit-key"}},
	})
	defer conn.CloseNow()

	oversized := `{"type":"response.create","input":"` + strings.Repeat("x", 2048) + `"}`
	_ = conn.Write(ctx, websocket.MessageText, []byte(oversized))
	_, _, err := conn.Read(ctx)
	if err == nil {
		t.Fatal("expected oversized frame to close connection")
	}
	if received.Load() != 0 {
		t.Fatalf("oversized frame reached upstream (%d frames)", received.Load())
	}
}

func TestWSClientQueueBackpressureAndKeepaliveSurvival(t *testing.T) {
	// Unit check: byte budget allows a single large frame when empty (no deadlock)
	// and blocks subsequent reads until popped.
	q := newWSClientQueue()
	var paused atomic.Bool
	var pauseGen atomic.Uint64
	if !q.waitSpace(context.Background(), &paused, &pauseGen) || paused.Load() {
		t.Fatal("empty queue unexpectedly paused")
	}
	q.push(wsClientEvent{msgType: websocket.MessageText, payload: make([]byte, wsClientQueueMaxBytes+1024)})
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer waitCancel()
	if q.waitSpace(waitCtx, &paused, &pauseGen) {
		t.Fatal("byte-full queue unexpectedly granted space")
	}
	if pauseGen.Load() == 0 {
		t.Fatal("pauseGen was not incremented when entering backpressure")
	}
	ev, ok := q.pop(context.Background())
	if !ok || len(ev.payload) != int(wsClientQueueMaxBytes+1024) {
		t.Fatalf("pop failed: ok=%v len=%d", ok, len(ev.payload))
	}
	if !q.waitSpace(context.Background(), &paused, &pauseGen) || paused.Load() {
		t.Fatal("emptied queue did not release backpressure")
	}

	// Integration check: pipelining more than wsClientQueueMaxFrames during a slow blocking review
	// triggers readClient backpressure without runMaintenance falsely dropping the connection on Ping timeout.
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			typ, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if err := c.Write(r.Context(), typ, data); err != nil {
				return
			}
		}
	}))
	defer up.Close()

	var calls atomic.Int32
	slowCls := &wsSyncClassifier{fn: func(_ string) ([]policy.Answer, error) {
		if calls.Add(1) == 1 {
			time.Sleep(110 * time.Millisecond)
		}
		return fullAnswers(nil), nil
	}}
	fp := CredentialFingerprint(up.URL, "ws-backpressure-key")
	st := &securityTestStore{
		testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
		keys:      map[string]bool{fp: true},
	}
	s := New(st, slowCls, "secret")
	defer s.Close()
	s.wsPingInterval = 20 * time.Millisecond
	s.wsIdleTimeout = 0

	gw := httptest.NewServer(s)
	defer gw.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer ws-backpressure-key"}},
	})
	defer conn.CloseNow()

	// Pipeline 4 frames immediately (1 in-flight + 2 queued + 1 held in TCP buffer under backpressure).
	for i := 0; i < 4; i++ {
		msg := `{"type":"response.create","input":"pipelined-` + strconv.Itoa(i) + `"}`
		if err := conn.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
			t.Fatalf("write %d failed: %v", i, err)
		}
	}
	for i := 0; i < 4; i++ {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read %d failed under backpressure+keepalive: %v", i, err)
		}
		if !strings.Contains(string(data), "pipelined-"+strconv.Itoa(i)) {
			t.Fatalf("read %d got %q", i, string(data))
		}
	}
}

func TestWSPreDialRFC6455ValidationRejectsBeforeUpstreamAndLearnCredential(t *testing.T) {
	var upstreamHits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err == nil {
			_ = c.CloseNow()
		}
	}))
	defer up.Close()

	st := &securityTestStore{
		testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
		keys:      map[string]bool{},
	}
	s := New(st, &wsSyncClassifier{}, "secret")
	defer s.Close()

	cases := []struct {
		name       string
		version    string
		key        string
		wantStatus int
	}{
		{"missing_version", "", "dGhlIHNhbXBsZSBub25jZQ==", http.StatusUpgradeRequired},
		{"wrong_version", "8", "dGhlIHNhbXBsZSBub25jZQ==", http.StatusUpgradeRequired},
		{"bad_base64_key", "13", "not-valid-base64!!!", http.StatusBadRequest},
		{"wrong_length_key", "13", "c2hvcnQ=", http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/v1/responses", http.NoBody)
			req.Header.Set("Authorization", "Bearer cold-invalid-ws-key")
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "websocket")
			if tc.version != "" {
				req.Header.Set("Sec-WebSocket-Version", tc.version)
			}
			req.Header.Set("Sec-WebSocket-Key", tc.key)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, req)
			if w.Code != tc.wantStatus {
				t.Fatalf("status=%d, want %d (body=%q)", w.Code, tc.wantStatus, w.Body.String())
			}
			if tc.wantStatus == http.StatusUpgradeRequired && w.Header().Get("Sec-WebSocket-Version") != "13" {
				t.Fatalf("426 response missing Sec-WebSocket-Version: 13 header")
			}
		})
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("malformed WS upgrades dialed upstream %d times, want 0", upstreamHits.Load())
	}
	fp := CredentialFingerprint(up.URL, "cold-invalid-ws-key")
	if trusted, err := st.TrustedKey(context.Background(), fp, time.Hour); err != nil || trusted {
		t.Fatalf("malformed WS upgrade learned credential: trusted=%v err=%v", trusted, err)
	}
}

func TestWSDialCancelsOnClientDisconnect(t *testing.T) {
	dialStarted := make(chan struct{})
	dialCanceled := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(dialStarted)
		<-r.Context().Done()
		close(dialCanceled)
	}))
	defer up.Close()

	st := &securityTestStore{
		testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
		keys:      map[string]bool{},
	}
	s := New(st, &wsSyncClassifier{}, "secret")
	defer s.Close()
	s.wsDialTimeout = 10 * time.Second

	gw := httptest.NewServer(s)
	defer gw.Close()

	dialCtx, dialCancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, resp, err := websocket.Dial(dialCtx, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer abort-key"}},
		})
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		errCh <- err
	}()

	select {
	case <-dialStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream dial never started")
	}
	dialCancel()

	select {
	case <-dialCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream dial was not canceled promptly when client disconnected")
	}
	if err := <-errCh; err == nil {
		t.Fatal("expected canceled dial error")
	}
}

func TestWSUpstreamDeltaFastPathZeroAlloc(t *testing.T) {
	st := &securityTestStore{
		testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: "https://upstream.example"}},
		keys:      map[string]bool{},
	}
	s := New(st, &wsSyncClassifier{}, "secret")
	defer s.Close()

	wsState := &wsSessionState{}
	wsState.lastResponseID.Store("")
	delta := []byte(`{"type":"response.output_text.delta","sequence_number":7,"delta":"hello world"}`)
	ctx := context.Background()

	if allocs := testing.AllocsPerRun(50, func() {
		s.observeWSUpstreamFrame(ctx, nil, wsState, websocket.MessageText, delta)
	}); allocs != 0 {
		t.Fatalf("observeWSUpstreamFrame(delta) allocated %.1f times, want 0", allocs)
	}
}

func TestWSDuplicateResponseKeyRejected(t *testing.T) {
	st := &securityTestStore{
		testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: "https://upstream.example"}},
		keys:      map[string]bool{"cred-dup-resp": true},
	}
	s := New(st, &wsSyncClassifier{}, "secret")
	defer s.Close()

	req := httptest.NewRequest(http.MethodGet, "/v1/responses", http.NoBody)
	state := &forwardState{key: "cred-dup-resp", trusted: true}
	wsState := &wsSessionState{}
	payload := []byte(`{"type":"response.create","response":{"input":"evil"},"response":null,"input":"safe"}`)
	forward, blockErr := s.handleWSTurn(context.Background(), req, state, wsState, websocket.MessageText, payload)
	if forward || blockErr == nil || blockErr.code != "invalid_request" {
		t.Fatalf("duplicate response field not rejected: forward=%v blockErr=%+v", forward, blockErr)
	}
}

func TestWSAnnouncesMaxMessageBytesHeaderBeforeAccept(t *testing.T) {
	cases := []struct {
		name           string
		wsReadLimit    int64
		maxBodyBytes   int64
		upstreamHeader string
		wantHeader     string
	}{
		{
			name:        "default_limit_announced_when_upstream_omits_header",
			wsReadLimit: defaultWSReadLimit,
			wantHeader:  "16777216",
		},
		{
			name:        "custom_ws_read_limit_announced",
			wsReadLimit: 2 << 20,
			wantHeader:  "2097152",
		},
		{
			name:           "oversized_upstream_header_clamped_to_64MiB_cap",
			wsReadLimit:    defaultWSReadLimit,
			upstreamHeader: "536870912",
			wantHeader:     "67108864",
		},
		{
			name:           "max_body_bytes_caps_announced_limit",
			wsReadLimit:    defaultWSReadLimit,
			maxBodyBytes:   4 << 20,
			upstreamHeader: "33554432",
			wantHeader:     "4194304",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.upstreamHeader != "" {
					w.Header().Set("x-codex-websocket-max-message-bytes", tc.upstreamHeader)
				}
				c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
				if err != nil {
					return
				}
				defer c.CloseNow()
				for {
					if _, _, err := c.Read(r.Context()); err != nil {
						return
					}
				}
			}))
			defer up.Close()

			st := &securityTestStore{
				testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
				keys:      map[string]bool{},
			}
			s := New(st, &wsSyncClassifier{}, "secret")
			defer s.Close()
			if tc.wsReadLimit > 0 {
				s.WSReadLimit = tc.wsReadLimit
			}
			if tc.maxBodyBytes > 0 {
				s.MaxBodyBytes = tc.maxBodyBytes
			}

			gw := httptest.NewServer(s)
			defer gw.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn, resp, err := websocket.Dial(ctx, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
				HTTPHeader: http.Header{"Authorization": {"Bearer announce-limit-key"}},
			})
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			if err != nil {
				t.Fatalf("dial failed: %v", err)
			}
			defer conn.CloseNow()

			if got := resp.Header.Get("x-codex-websocket-max-message-bytes"); got != tc.wantHeader {
				t.Fatalf("101 x-codex-websocket-max-message-bytes=%q, want %q", got, tc.wantHeader)
			}
			_ = conn.Close(websocket.StatusNormalClosure, "done")
		})
	}
}

func TestWSObserveUpstreamResponseIDPriorityAndEventTypes(t *testing.T) {
	st := &securityTestStore{
		testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: "https://upstream.example"}},
		keys:      map[string]bool{},
	}
	s := New(st, &wsSyncClassifier{}, "secret")
	defer s.Close()

	cases := []struct {
		name      string
		initialID string
		msgType   websocket.MessageType
		payload   string
		wantID    string
	}{
		{
			name:    "created_prefers_response_id_over_top_level",
			msgType: websocket.MessageText,
			payload: `{"type":"response.created","id":"evt_1","response_id":"resp_top","response":{"id":"resp_nested","status":"in_progress"}}`,
			wantID:  "resp_nested",
		},
		{
			name:    "created_falls_back_to_response_id_field",
			msgType: websocket.MessageText,
			payload: `{"type":"response.created","id":"evt_1","response_id":"resp_top"}`,
			wantID:  "resp_top",
		},
		{
			name:      "created_never_uses_top_level_id",
			initialID: "resp_prev",
			msgType:   websocket.MessageText,
			payload:   `{"type":"response.created","id":"evt_not_a_response"}`,
			wantID:    "resp_prev",
		},
		{
			name:      "error_never_uses_top_level_id",
			initialID: "resp_prev",
			msgType:   websocket.MessageText,
			payload:   `{"type":"error","id":"evt_err_1","status":429,"error":{"code":"rate_limit_exceeded"}}`,
			wantID:    "resp_prev",
		},
		{
			name:    "completed_falls_back_to_top_level_id",
			msgType: websocket.MessageText,
			payload: `{"type":"response.completed","id":"resp_completed_top"}`,
			wantID:  "resp_completed_top",
		},
		{
			name:    "done_captures_nested_response_id",
			msgType: websocket.MessageText,
			payload: `{"type":"response.done","response":{"id":"resp_done_nested","status":"completed"}}`,
			wantID:  "resp_done_nested",
		},
		{
			name:    "done_falls_back_to_top_level_id",
			msgType: websocket.MessageBinary,
			payload: `{"type":" Response.Done ","id":"resp_done_top"}`,
			wantID:  "resp_done_top",
		},
		{
			name:    "incomplete_captures_response_id_with_string_status",
			msgType: websocket.MessageText,
			payload: `{"type":"response.incomplete","response":{"id":"resp_inc_1","status":"incomplete"}}`,
			wantID:  "resp_inc_1",
		},
		{
			name:    "incomplete_falls_back_to_top_level_id",
			msgType: websocket.MessageText,
			payload: `{"type":"response.incomplete","id":"resp_inc_top"}`,
			wantID:  "resp_inc_top",
		},
		{
			name:    "failed_captures_response_id_with_string_status",
			msgType: websocket.MessageText,
			payload: `{"type":"response.failed","response":{"id":"resp_fail_1","status":"failed","error":{"code":"server_error"}}}`,
			wantID:  "resp_fail_1",
		},
		{
			name:    "failed_falls_back_to_top_level_id",
			msgType: websocket.MessageText,
			payload: `{"type":"response.failed","id":"resp_fail_top"}`,
			wantID:  "resp_fail_top",
		},
		{
			name:    "cancelled_captures_top_level_id",
			msgType: websocket.MessageText,
			payload: `{"type":"response.cancelled","id":"resp_cancelled_uk"}`,
			wantID:  "resp_cancelled_uk",
		},
		{
			name:    "canceled_captures_response_id_field",
			msgType: websocket.MessageText,
			payload: `{"type":"response.canceled","response_id":"resp_canceled_us","id":"evt_ignored"}`,
			wantID:  "resp_canceled_us",
		},
		{
			name:      "delta_is_ignored",
			initialID: "resp_prev",
			msgType:   websocket.MessageText,
			payload:   `{"type":"response.output_text.delta","response":{"id":"resp_should_not_set"},"delta":"hi"}`,
			wantID:    "resp_prev",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wsState := &wsSessionState{}
			wsState.lastResponseID.Store(tc.initialID)
			s.observeWSUpstreamFrame(context.Background(), nil, wsState, tc.msgType, []byte(tc.payload))
			if got := wsState.getLastResponseID(); got != tc.wantID {
				t.Fatalf("lastResponseID=%q, want %q", got, tc.wantID)
			}
		})
	}
}

func TestWSObserveUpstreamAuthRevocationAcrossErrorAndResponseFailed(t *testing.T) {
	cases := []struct {
		name       string
		payload    string
		wantRevoke bool
		wantRespID string
	}{
		{
			name:       "error_top_status_401",
			payload:    `{"type":"error","status":401}`,
			wantRevoke: true,
		},
		{
			name:       "error_top_status_code_401",
			payload:    `{"type":"error","status_code":401}`,
			wantRevoke: true,
		},
		{
			name:       "error_nested_status_401",
			payload:    `{"type":"error","error":{"status":401,"message":"unauthorized"}}`,
			wantRevoke: true,
		},
		{
			name:       "error_nested_status_code_401",
			payload:    `{"type":"error","error":{"status_code":401,"message":"unauthorized"}}`,
			wantRevoke: true,
		},
		{
			name:       "error_response_error_status_401",
			payload:    `{"type":"error","response":{"error":{"status":401}}}`,
			wantRevoke: true,
		},
		{
			name:       "error_response_error_status_code_401",
			payload:    `{"type":"error","response":{"error":{"status_code":401}}}`,
			wantRevoke: true,
		},
		{
			name:       "error_type_invalid_api_key",
			payload:    `{"type":"error","error":{"type":"invalid_api_key"}}`,
			wantRevoke: true,
		},
		{
			name:       "error_code_authentication_error",
			payload:    `{"type":"error","error":{"code":"authentication_error"}}`,
			wantRevoke: true,
		},
		{
			name:       "response_failed_top_status_401",
			payload:    `{"type":"response.failed","status":401,"response":{"id":"resp_f1","status":"failed"}}`,
			wantRevoke: true,
			wantRespID: "resp_f1",
		},
		{
			name:       "response_failed_top_status_code_401",
			payload:    `{"type":"response.failed","status_code":401,"response":{"id":"resp_f2","status":"failed"}}`,
			wantRevoke: true,
			wantRespID: "resp_f2",
		},
		{
			name:       "response_failed_error_status_401",
			payload:    `{"type":"response.failed","error":{"status":401},"id":"resp_f3"}`,
			wantRevoke: true,
			wantRespID: "resp_f3",
		},
		{
			name:       "response_failed_error_status_code_401",
			payload:    `{"type":"response.failed","error":{"status_code":401},"response_id":"resp_f4"}`,
			wantRevoke: true,
			wantRespID: "resp_f4",
		},
		{
			name:       "response_failed_response_error_status_401",
			payload:    `{"type":"response.failed","response":{"id":"resp_f5","status":"failed","error":{"status":401}}}`,
			wantRevoke: true,
			wantRespID: "resp_f5",
		},
		{
			name:       "response_failed_response_error_status_code_401",
			payload:    `{"type":"response.failed","response":{"id":"resp_f6","status":"failed","error":{"status_code":401}}}`,
			wantRevoke: true,
			wantRespID: "resp_f6",
		},
		{
			name:       "response_failed_response_error_invalid_api_key_code",
			payload:    `{"type":"response.failed","response":{"id":"resp_f7","status":"failed","error":{"code":"invalid_api_key","message":"bad key"}}}`,
			wantRevoke: true,
			wantRespID: "resp_f7",
		},
		{
			name:       "response_failed_response_error_authentication_error_type",
			payload:    `{"type":"response.failed","response":{"id":"resp_f8","status":"failed","error":{"type":"authentication_error"}}}`,
			wantRevoke: true,
			wantRespID: "resp_f8",
		},
		{
			name:       "response_failed_non_auth_500_preserves_key",
			payload:    `{"type":"response.failed","response":{"id":"resp_f9","status":"failed","error":{"status_code":500,"code":"server_error","type":"server_error"}}}`,
			wantRevoke: false,
			wantRespID: "resp_f9",
		},
		{
			name:       "error_non_auth_429_preserves_key",
			payload:    `{"type":"error","status":429,"error":{"status_code":429,"code":"rate_limit_exceeded","type":"rate_limit_error"}}`,
			wantRevoke: false,
		},
		{
			name:       "response_completed_never_revokes_key",
			payload:    `{"type":"response.completed","status":401,"response":{"id":"resp_ok_1","status":"completed"}}`,
			wantRevoke: false,
			wantRespID: "resp_ok_1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			credKey := "cred-" + tc.name
			st := &securityTestStore{
				testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: "https://upstream.example"}},
				keys:      map[string]bool{credKey: true},
			}
			s := New(st, &wsSyncClassifier{}, "secret")
			defer s.Close()

			state := &forwardState{key: credKey, trusted: true}
			wsState := &wsSessionState{}
			wsState.lastResponseID.Store("")

			s.observeWSUpstreamFrame(context.Background(), state, wsState, websocket.MessageText, []byte(tc.payload))

			trusted, err := st.TrustedKey(context.Background(), credKey, time.Hour)
			if err != nil {
				t.Fatalf("TrustedKey error: %v", err)
			}
			if trusted == tc.wantRevoke {
				t.Fatalf("trusted=%v, wantRevoke=%v", trusted, tc.wantRevoke)
			}
			if got := wsState.getLastResponseID(); got != tc.wantRespID {
				t.Fatalf("lastResponseID=%q, want %q", got, tc.wantRespID)
			}
		})
	}
}

type countingReadCloser struct {
	r    io.Reader
	read int64
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.read += int64(n)
	return n, err
}

func (c *countingReadCloser) Close() error { return nil }

func TestWSHandshakeErrorResponseBoundedStreaming(t *testing.T) {
	st := &securityTestStore{
		testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: "https://upstream.example"}},
		keys:      map[string]bool{},
	}
	s := New(st, &wsSyncClassifier{}, "secret")
	defer s.Close()

	t.Run("caps_oversized_upstream_error_body_at_1MiB", func(t *testing.T) {
		const wantLimit = 1 << 20
		const upstreamSize = wantLimit + (256 << 10)
		src := &countingReadCloser{r: bytes.NewReader(bytes.Repeat([]byte("E"), upstreamSize))}
		resp := &http.Response{
			StatusCode: http.StatusBadGateway,
			Header: http.Header{
				"Content-Type":   {"text/plain"},
				"Content-Length": {strconv.Itoa(upstreamSize)},
				"X-Upstream-Err": {"oversized"},
				"Connection":     {"keep-alive"},
			},
			Body: src,
		}
		w := httptest.NewRecorder()
		s.writeWSHandshakeError(w, resp)

		if w.Code != http.StatusBadGateway {
			t.Fatalf("status=%d, want 502", w.Code)
		}
		if got := w.Header().Get("X-Upstream-Err"); got != "oversized" {
			t.Fatalf("X-Upstream-Err=%q, want oversized", got)
		}
		if got := w.Header().Get("Content-Type"); got != "text/plain" {
			t.Fatalf("Content-Type=%q, want text/plain", got)
		}
		if got := w.Header().Get("Content-Length"); got != "" {
			t.Fatalf("Content-Length=%q, want omitted for bounded streaming response", got)
		}
		if got := w.Body.Len(); got != wantLimit {
			t.Fatalf("written body len=%d, want capped %d", got, wantLimit)
		}
		if src.read > wantLimit {
			t.Fatalf("upstream body read=%d bytes, must not read past cap %d", src.read, wantLimit)
		}
	})

	for _, status := range []int{http.StatusNoContent, http.StatusNotModified} {
		t.Run("no_body_for_"+strconv.Itoa(status), func(t *testing.T) {
			src := &countingReadCloser{r: strings.NewReader("must-not-be-copied")}
			resp := &http.Response{
				StatusCode: status,
				Header: http.Header{
					"X-No-Body-Check": {"ok"},
					"Content-Length":  {"18"},
				},
				Body: src,
			}
			w := httptest.NewRecorder()
			s.writeWSHandshakeError(w, resp)

			if w.Code != status {
				t.Fatalf("status=%d, want %d", w.Code, status)
			}
			if got := w.Header().Get("X-No-Body-Check"); got != "ok" {
				t.Fatalf("X-No-Body-Check=%q, want ok", got)
			}
			if got := w.Header().Get("Content-Length"); got != "" {
				t.Fatalf("Content-Length=%q, want empty for %d", got, status)
			}
			if w.Body.Len() != 0 || src.read != 0 {
				t.Fatalf("status %d copied body: written=%d read=%d, want 0", status, w.Body.Len(), src.read)
			}
		})
	}
}

func TestWSWriteTimeoutAbortsStalledUpstreamWrite(t *testing.T) {
	stopUp := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		// Intentionally never read so gateway->upstream TCP send buffer fills and upstreamConn.Write stalls.
		<-stopUp
	}))
	defer up.Close()
	defer close(stopUp)

	st := &securityTestStore{
		testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
		keys:      map[string]bool{},
	}
	s := New(st, &wsSyncClassifier{}, "secret")
	defer s.Close()
	if s.wsWriteTimeout != 2*time.Minute {
		t.Fatalf("default wsWriteTimeout=%v, want 2m", s.wsWriteTimeout)
	}
	s.wsWriteTimeout = 80 * time.Millisecond
	s.wsPingInterval = 0
	s.wsIdleTimeout = 0

	gw := httptest.NewServer(s)
	defer gw.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer write-timeout-key"}},
	})
	defer conn.CloseNow()

	// Pump 64 KiB control frames (bypassing classifier) until gateway->upstream write buffer saturates and times out.
	chunk := []byte(`{"type":"ping","pad":"` + strings.Repeat("z", 64<<10) + `"}`)
	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		for range 128 {
			wCtx, wCancel := context.WithTimeout(ctx, 500*time.Millisecond)
			err := conn.Write(wCtx, websocket.MessageText, chunk)
			wCancel()
			if err != nil {
				return
			}
		}
	}()

	relayDone := make(chan struct{})
	go func() {
		s.wsWG.Wait()
		close(relayDone)
	}()

	select {
	case <-relayDone:
	case <-time.After(2 * time.Second):
		t.Fatal("stalled upstream Write did not abort via wsWriteTimeout and tear down relay")
	}
	<-writeDone
}

func TestWSCloseFramePreservedAndAbruptTeardownUnblocksReaders(t *testing.T) {
	t.Run("upstream_frame_and_close_code_preserved_across_iterations", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			if _, _, err := c.Read(r.Context()); err != nil {
				return
			}
			_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.failed","response":{"id":"resp_overloaded","status":"failed","error":{"code":"server_error"}}}`))
			_ = c.Close(websocket.StatusTryAgainLater, "upstream overloaded")
		}))
		defer up.Close()

		fp := CredentialFingerprint(up.URL, "close-preserve-key")
		st := &securityTestStore{
			testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{fp: true},
		}
		s := New(st, &wsSyncClassifier{}, "secret")
		defer s.Close()
		gw := httptest.NewServer(s)
		defer gw.Close()

		for iter := range 15 {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
				HTTPHeader: http.Header{"Authorization": {"Bearer close-preserve-key"}},
			})
			if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"hello"}`)); err != nil {
				cancel()
				_ = conn.CloseNow()
				t.Fatalf("iter %d write: %v", iter, err)
			}
			typ, data, err := conn.Read(ctx)
			if err != nil || typ != websocket.MessageText || !strings.Contains(string(data), "resp_overloaded") {
				cancel()
				_ = conn.CloseNow()
				t.Fatalf("iter %d expected error frame before close, typ=%v data=%q err=%v", iter, typ, string(data), err)
			}
			_, _, closeErr := conn.Read(ctx)
			cancel()
			_ = conn.CloseNow()
			if got := websocket.CloseStatus(closeErr); got != websocket.StatusTryAgainLater {
				t.Fatalf("iter %d close status=%v err=%v, want %v (1013)", iter, got, closeErr, websocket.StatusTryAgainLater)
			}
		}
	})

	t.Run("abrupt_client_drop_unblocks_upstream_reader", func(t *testing.T) {
		upStarted := make(chan struct{})
		upReadDone := make(chan struct{})
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			close(upStarted)
			// Stay silent until gateway tears down upstream.
			_, _, _ = c.Read(r.Context())
			close(upReadDone)
		}))
		defer up.Close()

		st := &securityTestStore{
			testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{},
		}
		s := New(st, &wsSyncClassifier{}, "secret")
		s.wsPingInterval = 0
		s.wsIdleTimeout = 0
		defer s.Close()
		gw := httptest.NewServer(s)
		defer gw.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer abrupt-client-key"}},
		})
		<-upStarted

		// CloseNow drops TCP without sending a WebSocket close frame (code == 0 path).
		_ = conn.CloseNow()

		relayDone := make(chan struct{})
		go func() {
			s.wsWG.Wait()
			close(relayDone)
		}()
		select {
		case <-relayDone:
		case <-time.After(1500 * time.Millisecond):
			t.Fatal("relay did not exit after abrupt client disconnect")
		}
		select {
		case <-upReadDone:
		case <-time.After(time.Second):
			t.Fatal("upstream connection was not closed after abrupt client disconnect")
		}
	})

	t.Run("abrupt_upstream_drop_unblocks_client_reader", func(t *testing.T) {
		upDrop := make(chan struct{})
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			<-upDrop
			// Abruptly close without close frame (code == 0 path).
			_ = c.CloseNow()
		}))
		defer up.Close()

		st := &securityTestStore{
			testStore: &testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      map[string]bool{},
		}
		s := New(st, &wsSyncClassifier{}, "secret")
		s.wsPingInterval = 0
		s.wsIdleTimeout = 0
		defer s.Close()
		gw := httptest.NewServer(s)
		defer gw.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer abrupt-upstream-key"}},
		})
		defer conn.CloseNow()

		close(upDrop)

		relayDone := make(chan struct{})
		go func() {
			s.wsWG.Wait()
			close(relayDone)
		}()
		select {
		case <-relayDone:
		case <-time.After(1500 * time.Millisecond):
			t.Fatal("relay did not exit after abrupt upstream disconnect")
		}
		if _, _, err := conn.Read(ctx); err == nil {
			t.Fatal("expected client read to fail after abrupt upstream disconnect")
		}
	})
}

func TestWSNestedConflictBOMAndFreeformSchemas(t *testing.T) {
	newWSFixture := func(t *testing.T, p policy.Policy, trusted bool, cls *wsSyncClassifier) (string, *[]string, *sync.Mutex, func()) {
		t.Helper()
		var upMu sync.Mutex
		var upstreamFrames []string
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			for {
				typ, data, err := c.Read(r.Context())
				if err != nil {
					return
				}
				upMu.Lock()
				upstreamFrames = append(upstreamFrames, string(data))
				upMu.Unlock()
				if err := c.Write(r.Context(), typ, []byte(`{"type":"response.completed","response":{"id":"resp_ok"}}`)); err != nil {
					return
				}
			}
		}))

		keys := map[string]bool{}
		if trusted {
			keys[CredentialFingerprint(up.URL, "nested-test-key")] = true
		}
		st := &securityTestStore{
			testStore: &testStore{policy: p, upstream: UpstreamConfig{BaseURL: up.URL}},
			keys:      keys,
		}
		s := New(st, cls, "secret")
		s.wsPingInterval = 0
		s.wsIdleTimeout = 0
		gw := httptest.NewServer(s)
		cleanup := func() {
			gw.Close()
			s.Close()
			up.Close()
		}
		return gw.URL, &upstreamFrames, &upMu, cleanup
	}

	assertInvalidRequest1008 := func(ctx context.Context, t *testing.T, conn *websocket.Conn, wantMsgSubstr string) {
		t.Helper()
		typ, data, err := conn.Read(ctx)
		if err != nil || typ != websocket.MessageText {
			t.Fatalf("expected invalid-request error frame, typ=%v err=%v", typ, err)
		}
		var frame wsErrorFrame
		if err := json.Unmarshal(data, &frame); err != nil {
			t.Fatalf("unmarshal error frame %q: %v", string(data), err)
		}
		if frame.Type != "error" || frame.Status != http.StatusBadRequest ||
			frame.Error.Type != "invalid_request_error" || frame.Error.Code != "invalid_request" {
			t.Fatalf("unexpected error frame: %+v", frame)
		}
		if wantMsgSubstr != "" && !strings.Contains(frame.Error.Message, wantMsgSubstr) {
			t.Fatalf("error message=%q, want substring %q", frame.Error.Message, wantMsgSubstr)
		}
		if _, _, err := conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
			t.Fatalf("expected close 1008, got %v err=%v", websocket.CloseStatus(err), err)
		}
	}

	for _, tc := range []struct {
		name string
		body string
	}{
		{
			name: "response_create_nested_input_role_case_variant",
			body: `{"type":"response.create","model":"gpt-5","input":[{"role":"user","Role":"assistant","content":"hi"}]}`,
		},
		{
			name: "response_create_nested_input_text_duplicate",
			body: `{"type":"response.create","model":"gpt-5","input":[{"type":"input_text","text":"safe","text":"evil"}]}`,
		},
		{
			name: "session_update_nested_case_variant",
			body: `{"type":"session.update","session":{"model":"gpt-5","tools":[{"name":"a","Name":"b"}]}}`,
		},
		{
			name: "session_update_nested_exact_duplicate",
			body: `{"type":"session.update","session":{"model":"gpt-5","extra":{"k":1,"k":2}}}`,
		},
		{
			name: "control_event_response_cancel_guarded_duplicate",
			body: `{"type":"response.cancel","input":"a","Input":"b"}`,
		},
		{
			name: "control_event_response_cancel_nested_duplicate",
			body: `{"type":"response.cancel","metadata":{"k":"1","K":"2"}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cls := &wsSyncClassifier{}
			gwURL, upstreamFrames, upMu, cleanup := newWSFixture(t, activePolicy(), true, cls)
			defer cleanup()

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn := mustWSDial(ctx, t, wsURLForHTTP(gwURL, "/v1/responses"), &websocket.DialOptions{
				HTTPHeader: http.Header{"Authorization": {"Bearer nested-test-key"}},
			})
			defer conn.CloseNow()

			if err := conn.Write(ctx, websocket.MessageText, []byte(tc.body)); err != nil {
				t.Fatal(err)
			}
			assertInvalidRequest1008(ctx, t, conn, "conflicting ")
			if cls.CallCount() != 0 {
				t.Fatalf("conflicting frame reached classifier: %d", cls.CallCount())
			}
			upMu.Lock()
			defer upMu.Unlock()
			if len(*upstreamFrames) != 0 {
				t.Fatalf("conflicting frame reached upstream: %v", *upstreamFrames)
			}
		})
	}

	t.Run("response_create_nested_conflict_preserves_no_scene_routing", func(t *testing.T) {
		p := activePolicy()
		p.Scenes[0].Models = []string{"gpt-5"}
		cls := &wsSyncClassifier{}
		gwURL, upstreamFrames, upMu, cleanup := newWSFixture(t, p, true, cls)
		defer cleanup()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gwURL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer nested-test-key"}},
		})
		defer conn.CloseNow()

		payload := `{"type":"response.create","model":"other-model","input":[{"role":"user","Role":"assistant","content":"hi"}]}`
		if err := conn.Write(ctx, websocket.MessageText, []byte(payload)); err != nil {
			t.Fatal(err)
		}
		typ, data, err := conn.Read(ctx)
		if err != nil || typ != websocket.MessageText || !strings.Contains(string(data), "response.completed") {
			t.Fatalf("expected no_scene frame to forward cleanly, typ=%v data=%q err=%v", typ, string(data), err)
		}
		if cls.CallCount() != 0 {
			t.Fatalf("no_scene frame invoked classifier: %d", cls.CallCount())
		}
		upMu.Lock()
		defer upMu.Unlock()
		if len(*upstreamFrames) != 1 || (*upstreamFrames)[0] != payload {
			t.Fatalf("upstream frames=%v, want [%s]", *upstreamFrames, payload)
		}
	})

	t.Run("control_event_duplicate_transparent_when_unmoderated_without_consuming_cold_turn", func(t *testing.T) {
		cls := &wsSyncClassifier{fn: func(string) ([]policy.Answer, error) {
			return fullAnswers(map[string]float64{"cyber_abuse": 0.95}), nil
		}}
		gwURL, upstreamFrames, upMu, cleanup := newWSFixture(t, activePolicy(), false, cls)
		defer cleanup()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gwURL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer nested-test-key"}},
		})
		defer conn.CloseNow()

		cancelPayload := `{"type":"response.cancel","metadata":{"k":"1","K":"2"}}`
		if err := conn.Write(ctx, websocket.MessageText, []byte(cancelPayload)); err != nil {
			t.Fatal(err)
		}
		if _, data, err := conn.Read(ctx); err != nil || !strings.Contains(string(data), "response.completed") {
			t.Fatalf("unmoderated response.cancel did not forward: data=%q err=%v", string(data), err)
		}

		// First response.create must still enjoy coldTurnBypass (control event did not consume it).
		turn1 := `{"type":"response.create","model":"gpt-5","input":"first turn bypass"}`
		if err := conn.Write(ctx, websocket.MessageText, []byte(turn1)); err != nil {
			t.Fatal(err)
		}
		if _, data, err := conn.Read(ctx); err != nil || !strings.Contains(string(data), "response.completed") {
			t.Fatalf("cold turn response.create did not bypass: data=%q err=%v", string(data), err)
		}
		if cls.CallCount() != 0 {
			t.Fatalf("cold turn unexpectedly invoked classifier: %d", cls.CallCount())
		}

		// Second response.create is moderated and blocked.
		turn2 := `{"type":"response.create","model":"gpt-5","input":"second turn moderated"}`
		if err := conn.Write(ctx, websocket.MessageText, []byte(turn2)); err != nil {
			t.Fatal(err)
		}
		assertWSBlockAndClose1008(ctx, t, conn, nil)
		if cls.CallCount() != 1 {
			t.Fatalf("second turn classifier calls=%d, want 1", cls.CallCount())
		}
		upMu.Lock()
		defer upMu.Unlock()
		if len(*upstreamFrames) != 2 || (*upstreamFrames)[0] != cancelPayload || (*upstreamFrames)[1] != turn1 {
			t.Fatalf("unexpected upstream frames: %v", *upstreamFrames)
		}
	})

	t.Run("response_create_leading_utf8_bom_moderated_and_forwarded", func(t *testing.T) {
		var seenMu sync.Mutex
		var seenTexts []string
		cls := &wsSyncClassifier{fn: func(text string) ([]policy.Answer, error) {
			seenMu.Lock()
			seenTexts = append(seenTexts, text)
			seenMu.Unlock()
			if strings.Contains(text, "block me") {
				return fullAnswers(map[string]float64{"cyber_abuse": 0.95}), nil
			}
			return fullAnswers(nil), nil
		}}
		gwURL, upstreamFrames, upMu, cleanup := newWSFixture(t, activePolicy(), true, cls)
		defer cleanup()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gwURL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer nested-test-key"}},
		})
		defer conn.CloseNow()

		cleanBOM := "\xef\xbb\xbf" + `{"type":"response.create","model":"gpt-5","input":"hello with bom"}`
		if err := conn.Write(ctx, websocket.MessageText, []byte(cleanBOM)); err != nil {
			t.Fatal(err)
		}
		typ, data, err := conn.Read(ctx)
		if err != nil || typ != websocket.MessageText || !strings.Contains(string(data), "response.completed") {
			t.Fatalf("BOM clean frame failed: typ=%v data=%q err=%v", typ, string(data), err)
		}

		blockedBOM := "\xef\xbb\xbf" + `{"type":"response.create","model":"gpt-5","input":"please block me"}`
		if err := conn.Write(ctx, websocket.MessageText, []byte(blockedBOM)); err != nil {
			t.Fatal(err)
		}
		assertWSBlockAndClose1008(ctx, t, conn, nil)

		seenMu.Lock()
		if len(seenTexts) != 2 || seenTexts[0] != "hello with bom" || seenTexts[1] != "please block me" {
			seenMu.Unlock()
			t.Fatalf("classifier saw %v, want [hello with bom, please block me]", seenTexts)
		}
		seenMu.Unlock()

		upMu.Lock()
		defer upMu.Unlock()
		if len(*upstreamFrames) != 1 || (*upstreamFrames)[0] != cleanBOM {
			t.Fatalf("upstream frames=%v, want only clean BOM frame", *upstreamFrames)
		}
	})

	t.Run("response_create_freeform_tool_schema_properties_allowed", func(t *testing.T) {
		var seenMu sync.Mutex
		var seenText string
		cls := &wsSyncClassifier{fn: func(text string) ([]policy.Answer, error) {
			seenMu.Lock()
			seenText = text
			seenMu.Unlock()
			return fullAnswers(nil), nil
		}}
		gwURL, upstreamFrames, upMu, cleanup := newWSFixture(t, activePolicy(), true, cls)
		defer cleanup()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := mustWSDial(ctx, t, wsURLForHTTP(gwURL, "/v1/responses"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer nested-test-key"}},
		})
		defer conn.CloseNow()

		payload := `{"type":"response.create","model":"gpt-5","input":"check schema","tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"id":{"type":"string"},"ID":{"type":"string"}}}}]}`
		if err := conn.Write(ctx, websocket.MessageText, []byte(payload)); err != nil {
			t.Fatal(err)
		}
		typ, data, err := conn.Read(ctx)
		if err != nil || typ != websocket.MessageText || !strings.Contains(string(data), "response.completed") {
			t.Fatalf("freeform tool schema frame failed: typ=%v data=%q err=%v", typ, string(data), err)
		}
		seenMu.Lock()
		if seenText != "check schema" {
			seenMu.Unlock()
			t.Fatalf("classifier text=%q, want %q", seenText, "check schema")
		}
		seenMu.Unlock()
		upMu.Lock()
		defer upMu.Unlock()
		if len(*upstreamFrames) != 1 || (*upstreamFrames)[0] != payload {
			t.Fatalf("upstream frames=%v, want [%s]", *upstreamFrames, payload)
		}
	})

	t.Run("seed_ws_state_skips_nested_conflict", func(t *testing.T) {
		s := New(&testStore{policy: activePolicy()}, nil, "secret")
		defer s.Close()
		wsState := &wsSessionState{
			sessionModel: "kept-model",
			transcript: wsTranscriptState{
				instructions:    json.RawMessage(`"kept-sys"`),
				hasInstructions: true,
				items:           []json.RawMessage{json.RawMessage(`"kept-item"`)},
			},
		}
		wsState.setLastResponseID("resp_kept")
		r := httptest.NewRequest(http.MethodGet, "/v1/responses", http.NoBody)
		var parsed protocol.ParsedJSON
		if err := protocol.ParseJSONInto([]byte(`{"type":"response.create","model":"evil-model","instructions":"evil","input":[{"role":"user","Role":"assistant","content":"hi"}]}`), &parsed); err != nil {
			t.Fatalf("ParseJSONInto failed: %v", err)
		}
		s.seedWSStateBestEffortParsed(r, "cred", &parsed, wsState)
		if wsState.sessionModel != "kept-model" || wsState.getLastResponseID() != "resp_kept" ||
			string(wsState.transcript.instructions) != `"kept-sys"` || len(wsState.transcript.items) != 1 {
			t.Fatalf("seedWSStateBestEffortParsed mutated state on nested conflict: model=%q lastResp=%q transcript=%+v",
				wsState.sessionModel, wsState.getLastResponseID(), wsState.transcript)
		}
	})
}

func TestInvalidateFrozenSessionsUnfreezesLiveWSConnection(t *testing.T) {
	p := activePolicy()
	p.Scenes[0].SessionBlockEnabled = true
	p.Scenes[0].SessionBlockTTLSeconds = 600
	c := &testClassifier{answers: fullAnswers(map[string]float64{"cyber_abuse": 0.9})}
	s, st, _ := makeServer(t, p, c)

	wsState := &wsSessionState{}
	wsState.lastResponseID.Store("")
	s.registerWSSession(wsState)
	defer s.unregisterWSSession(wsState)

	if snap := s.GuardrailsSnapshot(); snap.WSActiveConns != 1 {
		t.Fatalf("WSActiveConns=%d, want 1", snap.WSActiveConns)
	}

	cred := CredentialFingerprint(st.upstream.BaseURL, "ws-unfreeze-key")
	state := &forwardState{config: st.upstream, key: cred, trusted: true}
	req := httptest.NewRequest(http.MethodGet, "/v1/responses", http.NoBody)
	req.Header.Set("Authorization", "Bearer ws-unfreeze-key")
	req.Header.Set("Session-Id", "sess-live-1")
	req.RemoteAddr = "192.0.2.50:1234"

	// Turn 1: triggers block + freezes session in store AND sets wsState.connFrozen.
	forward, blockErr := s.handleWSTurn(context.Background(), req, state, wsState, websocket.MessageText, []byte(`{"type":"response.create","input":"danger"}`))
	if forward || blockErr == nil || !wsState.connFrozen.Load() {
		t.Fatalf("turn 1 did not freeze wsState: forward=%v blockErr=%+v frozen=%v", forward, blockErr, wsState.connFrozen.Load())
	}

	// Collect frozen keys from store, delete them (simulating admin unfreeze), and call InvalidateFrozenSessions.
	var deletedKeys []string
	for k := range st.blocked {
		deletedKeys = append(deletedKeys, k)
		delete(st.blocked, k)
	}
	s.InvalidateFrozenSessions(deletedKeys...)
	if wsState.connFrozen.Load() {
		t.Fatal("InvalidateFrozenSessions did not clear connFrozen on active WS session")
	}

	// Turn 2 with clean classifier must now pass instead of staying locally frozen!
	c.answers = fullAnswers(nil)
	forward, blockErr = s.handleWSTurn(context.Background(), req, state, wsState, websocket.MessageText, []byte(`{"type":"response.create","input":"safe now"}`))
	if !forward || blockErr != nil {
		t.Fatalf("turn 2 after live unfreeze was still blocked: forward=%v blockErr=%+v", forward, blockErr)
	}
}

func TestPeekWSUpstreamTypeFastMatchesAndFallsBackCleanly(t *testing.T) {
	// Fast-path skips standard token delta frames cleanly.
	if typ, matched, decided := peekWSUpstreamTypeFast([]byte(`{"type":"response.output_text.delta","delta":"hello world"}`)); !decided || matched || typ != "" {
		t.Fatalf("delta frame not fast-skipped: typ=%q matched=%v decided=%v", typ, matched, decided)
	}
	// Fast-path recognizes observed upstream events including whitespace/case normalization.
	if typ, matched, decided := peekWSUpstreamTypeFast([]byte(` { "type" : " Response.Created " , "response":{"id":"r1"}}`)); !decided || !matched || typ != "response.created" {
		t.Fatalf("observed frame mismatch: typ=%q matched=%v decided=%v", typ, matched, decided)
	}
	// Non-first "type" key falls back (decided=false) so observeWSUpstreamFrame still captures it!
	if _, _, decided := peekWSUpstreamTypeFast([]byte(`{"id":"evt_1","type":"response.created","response":{"id":"r2"}}`)); decided {
		t.Fatal("non-first type key should fall back to full scanner")
	}
	// Verify observeWSUpstreamFrame captures non-first type key via fallback.
	s, _, _ := makeServer(t, activePolicy(), &testClassifier{})
	wsState := &wsSessionState{}
	wsState.lastResponseID.Store("")
	s.observeWSUpstreamFrame(context.Background(), nil, wsState, websocket.MessageText, []byte(`{"id":"evt_1","type":"response.created","response":{"id":"resp_nonfirst"}}`))
	if got := wsState.getLastResponseID(); got != "resp_nonfirst" {
		t.Fatalf("non-first type fallback failed: got %q", got)
	}
}
