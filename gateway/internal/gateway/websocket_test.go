package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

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
	if got := wsMonitoredProtocol("/v1/responses"); got != "openai_responses" {
		t.Fatalf("wsMonitoredProtocol(/v1/responses)=%q, want openai_responses", got)
	}
	for _, path := range []string{
		"",
		"/",
		"/responses",
		"/v1/responses/",
		"/backend-api/codex/responses",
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

	// Non-/v1/responses WS upgrade paths must transparently passthrough via s.forward without classifier calls.
	gw := httptest.NewServer(s)
	defer gw.Close()

	for _, path := range []string{"/responses", "/backend-api/codex/responses", "/v1/realtime"} {
		t.Run("passthrough"+path, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn, resp, err := websocket.Dial(ctx, wsURLForHTTP(gw.URL, path), &websocket.DialOptions{
				HTTPHeader: http.Header{"Authorization": {"Bearer trusted-secret"}},
			})
			if err != nil {
				t.Fatalf("dial %s failed: err=%v resp=%v", path, err, resp)
			}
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
		t.Fatalf("non-/v1/responses WS passthrough triggered classifier: calls=%d, want 1", c.calls)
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
	conn, _, err := websocket.Dial(ctx, wsURLForHTTP(gw.URL, "/v1/responses"), &websocket.DialOptions{
		HTTPHeader: http.Header{"X-Api-Key": {"cold-api-key"}},
	})
	if err != nil {
		t.Fatalf("dial failed: %v", err)
	}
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
