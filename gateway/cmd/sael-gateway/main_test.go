package main

import (
	"compress/gzip"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cipherTing/sael/gateway/internal/config"
)

func TestWebHandlerServesAppRoutesAndKeepsAdminAPI(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("app entry"), 0o600); err != nil {
		t.Fatal(err)
	}
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) })
	h := webHandler(api, dir)
	for _, path := range []string{"/", "/settings", "/events"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, http.NoBody))
		if w.Code != 200 || w.Body.String() != "app entry" {
			t.Fatalf("%s: %d %q", path, w.Code, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/admin/policy", http.NoBody))
	if w.Code != 401 {
		t.Fatalf("admin routed to UI: %d", w.Code)
	}
}

func TestCLIExitStopsTheGatewayAndReportsFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	exited := make(chan struct{})
	close(exited)
	start := time.Now()
	err := serve(ctx, []*http.Server{{Addr: "127.0.0.1:0", ReadHeaderTimeout: time.Second}}, exited)
	if err == nil || time.Since(start) > 500*time.Millisecond {
		t.Fatal("gateway ignored the classifier process exit")
	}
}

func TestNormalShutdownDoesNotReportCLIExitAsFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := serve(ctx, nil, make(chan struct{})); err != nil {
		t.Fatal(err)
	}
}

func TestManagementListenerDoesNotForwardAIRequests(t *testing.T) {
	calls := 0
	h := webHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.WriteHeader(201) }), t.TempDir())
	for _, method := range []string{"GET", "POST"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, "/v1/responses", http.NoBody))
		if w.Code != 404 || calls != 0 {
			t.Fatalf("management forwarded business traffic: %d %d", w.Code, calls)
		}
	}
}

func TestWebHandlerRoutesMetricsAndSetsSecurityCachingAndGzip(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	indexContent := `<!doctype html><html><body>app entry</body></html>`
	jsContent := strings.Repeat("console.log('sael-bundle');\n", 100)
	svgContent := `<svg xmlns="http://www.w3.org/2000/svg"><circle r="10"/></svg>`
	pngBytes := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(indexContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "app-abc123.js"), []byte(jsContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sael-logo.svg"), []byte(svgContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "icon.png"), pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	var apiPath string
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiPath = r.URL.Path
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = w.Write([]byte("sael_up 1\n"))
	})
	h := webHandler(api, dir)

	// 1. /metrics routes to admin API handler.
	wm := httptest.NewRecorder()
	h.ServeHTTP(wm, httptest.NewRequest(http.MethodGet, "/metrics", http.NoBody))
	if wm.Code != http.StatusOK || apiPath != "/metrics" || !strings.Contains(wm.Body.String(), "sael_up 1") {
		t.Fatalf("/metrics failed: code=%d apiPath=%q body=%q", wm.Code, apiPath, wm.Body.String())
	}

	// 2. /assets/*.js gets immutable cache header, security headers, and gzip compression when accepted.
	reqJS := httptest.NewRequest(http.MethodGet, "/assets/app-abc123.js", http.NoBody)
	reqJS.Header.Set("Accept-Encoding", "gzip, deflate")
	wJS := httptest.NewRecorder()
	h.ServeHTTP(wJS, reqJS)
	if wJS.Code != http.StatusOK {
		t.Fatalf("asset js status=%d", wJS.Code)
	}
	if got := wJS.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf("asset Cache-Control=%q", got)
	}
	if got := wJS.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("asset Content-Encoding=%q, want gzip", got)
	}
	if !strings.Contains(wJS.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("missing Vary: Accept-Encoding: %q", wJS.Header().Get("Vary"))
	}
	gr, err := gzip.NewReader(wJS.Body)
	if err != nil {
		t.Fatalf("invalid gzip stream: %v", err)
	}
	decoded, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || string(decoded) != jsContent {
		t.Fatalf("gzipped JS content mismatch: err=%v len=%d", err, len(decoded))
	}

	// 3. index.html and SPA fallback routes get Cache-Control: no-cache + security headers + gzip.
	for _, route := range []string{"/", "/index.html", "/events"} {
		req := httptest.NewRequest(http.MethodGet, route, http.NoBody)
		req.Header.Set("Accept-Encoding", "gzip")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s status=%d", route, w.Code)
		}
		if got := w.Header().Get("Cache-Control"); got != "no-cache" {
			t.Fatalf("%s Cache-Control=%q, want no-cache", route, got)
		}
		if w.Header().Get("X-Frame-Options") != "DENY" ||
			w.Header().Get("X-Content-Type-Options") != "nosniff" ||
			w.Header().Get("Referrer-Policy") != "strict-origin-when-cross-origin" ||
			!strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'self'") {
			t.Fatalf("%s missing security headers: %v", route, w.Header())
		}
		if w.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("%s expected gzip encoding", route)
		}
		zr, err := gzip.NewReader(w.Body)
		if err != nil {
			t.Fatalf("%s invalid gzip: %v", route, err)
		}
		body, _ := io.ReadAll(zr)
		_ = zr.Close()
		if string(body) != indexContent {
			t.Fatalf("%s body=%q, want %q", route, string(body), indexContent)
		}
	}

	// 4. SVG is compressed; PNG is NOT compressed.
	reqSVG := httptest.NewRequest(http.MethodGet, "/sael-logo.svg", http.NoBody)
	reqSVG.Header.Set("Accept-Encoding", "gzip")
	wSVG := httptest.NewRecorder()
	h.ServeHTTP(wSVG, reqSVG)
	if wSVG.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("svg not gzipped: %v", wSVG.Header())
	}

	reqPNG := httptest.NewRequest(http.MethodGet, "/icon.png", http.NoBody)
	reqPNG.Header.Set("Accept-Encoding", "gzip")
	wPNG := httptest.NewRecorder()
	h.ServeHTTP(wPNG, reqPNG)
	if wPNG.Header().Get("Content-Encoding") != "" {
		t.Fatalf("binary png should not be gzipped: %q", wPNG.Header().Get("Content-Encoding"))
	}

	// 5. 304 Not Modified must not write gzip headers or body bytes.
	req304 := httptest.NewRequest(http.MethodGet, "/assets/app-abc123.js", http.NoBody)
	req304.Header.Set("Accept-Encoding", "gzip")
	req304.Header.Set("If-Modified-Since", time.Now().UTC().Add(time.Hour).Format(http.TimeFormat))
	w304 := httptest.NewRecorder()
	h.ServeHTTP(w304, req304)
	if w304.Code != http.StatusNotModified || w304.Header().Get("Content-Encoding") != "" || w304.Body.Len() != 0 {
		t.Fatalf("304 response corrupted by gzip: code=%d enc=%q bodyLen=%d", w304.Code, w304.Header().Get("Content-Encoding"), w304.Body.Len())
	}
}

func TestServeShutsDownServersConcurrently(t *testing.T) {
	// Server 0 (admin) lingers past the 200ms shutdown budget; Server 1 (ingress) finishes in 80ms.
	// Sequential shutdown would exhaust the 200ms budget on admin and force-close ingress before 80ms.
	// Concurrent shutdown lets ingress finish gracefully with 200 OK while admin is timed out at 200ms.
	adminStarted := make(chan struct{})
	ingressStarted := make(chan struct{})
	adminRelease := make(chan struct{})
	defer close(adminRelease)
	var ingressFinishedGracefully atomic.Bool

	adminSrv := &http.Server{
		Addr: "127.0.0.1:0",
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(adminStarted)
			select {
			case <-adminRelease:
			case <-time.After(2 * time.Second):
			}
			w.WriteHeader(http.StatusOK)
		}),
		ReadHeaderTimeout: time.Second,
	}
	ingressSrv := &http.Server{
		Addr: "127.0.0.1:0",
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(ingressStarted)
			time.Sleep(80 * time.Millisecond)
			ingressFinishedGracefully.Store(true)
			w.WriteHeader(http.StatusOK)
		}),
		ReadHeaderTimeout: time.Second,
	}

	l0, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l1, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = l0.Close()
		t.Fatal(err)
	}
	go func() { _ = adminSrv.Serve(l0) }()
	go func() { _ = ingressSrv.Serve(l1) }()

	ingressDone := make(chan int, 1)
	go func() {
		resp, err := http.Get("http://" + l0.Addr().String() + "/slow-admin")
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	go func() {
		resp, err := http.Get("http://" + l1.Addr().String() + "/ingress")
		if err != nil {
			ingressDone <- 0
			return
		}
		_ = resp.Body.Close()
		ingressDone <- resp.StatusCode
	}()

	<-adminStarted
	<-ingressStarted

	shutdownServers([]*http.Server{adminSrv, ingressSrv}, 200*time.Millisecond)

	if code := <-ingressDone; code != http.StatusOK || !ingressFinishedGracefully.Load() {
		t.Fatalf("lingering admin dropped production ingress during shutdown: code=%d graceful=%v", code, ingressFinishedGracefully.Load())
	}
}

func TestEffectiveRetentionDaysDefaultsTo30(t *testing.T) {
	if got := effectiveRetentionDays(nil); got != 30 {
		t.Fatalf("nil retention=%d, want 30", got)
	}
	zero := 0
	if got := effectiveRetentionDays(&zero); got != 30 {
		t.Fatalf("0 retention=%d, want 30", got)
	}
	neg := -5
	if got := effectiveRetentionDays(&neg); got != 30 {
		t.Fatalf("-5 retention=%d, want 30", got)
	}
	custom := 14
	if got := effectiveRetentionDays(&custom); got != 14 {
		t.Fatalf("14 retention=%d, want 14", got)
	}
}

func TestOpenClassifierDefaultsToInProcess(t *testing.T) {
	clf, done, closeFn, err := openClassifier(context.Background(), config.Config{ClassifierMode: "in_process"})
	if err != nil {
		t.Fatalf("openClassifier in_process failed: %v", err)
	}
	defer closeFn()
	if clf == nil || done != nil {
		t.Fatalf("expected non-nil in_process classifier with nil done chan: clf=%v done=%v", clf, done)
	}
}
