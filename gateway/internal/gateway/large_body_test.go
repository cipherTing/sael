package gateway

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cipherTing/sael/gateway/internal/policy"
)

func TestReleaseOnEOFReaderReleasesSliceAndBudgetOnce(t *testing.T) {
	var released atomic.Int32
	payload := bytes.Repeat([]byte("a"), 4096)
	r := newReleaseOnEOFReader(payload, func() { released.Add(1) })
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("read mismatch: got %d bytes, want %d", len(got), len(payload))
	}
	if released.Load() != 1 {
		t.Fatalf("onRelease count after EOF = %d, want 1", released.Load())
	}
	r.mu.Lock()
	bufNil := r.buf == nil
	r.mu.Unlock()
	if !bufNil {
		t.Fatal("expected backing slice to be cleared on EOF")
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if released.Load() != 1 {
		t.Fatalf("onRelease called again on Close: %d", released.Load())
	}

	// Early Close before EOF must also clear slice and release once.
	var earlyReleased atomic.Int32
	r2 := newReleaseOnEOFReader(bytes.Repeat([]byte("b"), 4096), func() { earlyReleased.Add(1) })
	if err := r2.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r2.Close(); err != nil {
		t.Fatal(err)
	}
	if earlyReleased.Load() != 1 {
		t.Fatalf("early Close release count = %d, want 1", earlyReleased.Load())
	}
}

func TestReadRequestBodyThreeStagePrealloc(t *testing.T) {
	const maxBody = 256 << 20

	t.Run("spoofed_large_content_length_empty_stream_caps_at_1MiB", func(t *testing.T) {
		buf, err := readRequestBody(bytes.NewReader(nil), 256<<20, maxBody)
		if err != nil {
			t.Fatal(err)
		}
		if len(buf) != 0 {
			t.Fatalf("len=%d, want 0", len(buf))
		}
		if cap(buf) > (1<<20)+1 {
			t.Fatalf("spoofed CL over-allocated cap=%d (> 1 MiB)", cap(buf))
		}
	})

	t.Run("12MiB_known_length_avoids_16MiB_doubling_overshoot", func(t *testing.T) {
		const size = 12 << 20
		src := io.LimitReader(zeroReader{}, size)
		buf, err := readRequestBody(src, size, maxBody)
		if err != nil {
			t.Fatal(err)
		}
		if len(buf) != size {
			t.Fatalf("len=%d, want %d", len(buf), size)
		}
		if cap(buf) != size+1 {
			t.Fatalf("cap=%d, want exact stage-3 target %d (no 16 MiB overshoot)", cap(buf), size+1)
		}
	})

	t.Run("20MiB_known_length_avoids_32MiB_doubling_overshoot", func(t *testing.T) {
		const size = 20 << 20
		src := io.LimitReader(zeroReader{}, size)
		buf, err := readRequestBody(src, size, maxBody)
		if err != nil {
			t.Fatal(err)
		}
		if len(buf) != size {
			t.Fatalf("len=%d, want %d", len(buf), size)
		}
		if cap(buf) != size+1 {
			t.Fatalf("cap=%d, want exact stage-3 target %d (no 32 MiB overshoot)", cap(buf), size+1)
		}
	})

	t.Run("unknown_content_length_never_exceeds_maxBody_plus_one", func(t *testing.T) {
		const limit = 2 << 20
		src := io.LimitReader(zeroReader{}, limit)
		buf, err := readRequestBody(src, -1, limit)
		if err != nil {
			t.Fatal(err)
		}
		if len(buf) != limit {
			t.Fatalf("len=%d, want %d", len(buf), limit)
		}
		if cap(buf) > limit+1 {
			t.Fatalf("cap=%d exceeded maxBody+1 (%d)", cap(buf), limit+1)
		}
	})
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestSlidingBodyReadTimeoutStallAndKeepAliveReuse(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer up.Close()

	s := New(&testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}}, &testClassifier{answers: fullAnswers(nil)}, "secret")
	s.BodyReadTimeout = 180 * time.Millisecond
	defer s.Close()

	gw := httptest.NewServer(s)
	defer gw.Close()
	addr := gw.Listener.Addr().String()

	t.Run("stalled_upload_returns_408", func(t *testing.T) {
		conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

		rawReq := "POST /v1/responses HTTP/1.1\r\n" +
			"Host: " + addr + "\r\n" +
			"Authorization: Bearer trusted-token\r\n" +
			"Content-Type: application/json\r\n" +
			"Content-Length: 500\r\n\r\n" +
			`{"model":"m"`
		if _, err := io.WriteString(conn, rawReq); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatalf("expected 408 response on stalled body, got read err: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusRequestTimeout {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("status=%d body=%q, want 408", resp.StatusCode, body)
		}
	})

	t.Run("trickling_upload_succeeds_and_clears_deadline_for_keepalive", func(t *testing.T) {
		conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		br := bufio.NewReader(conn)

		chunks := []string{
			`{"model":"gpt-6.2-sol",`,
			`"input":"part-1 `,
			`part-2 `,
			`part-3 `,
			`part-4"}`,
		}
		totalLen := 0
		for _, ch := range chunks {
			totalLen += len(ch)
		}
		header := fmt.Sprintf("POST /v1/responses HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer trusted-token\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", addr, totalLen)
		if _, err := io.WriteString(conn, header); err != nil {
			t.Fatal(err)
		}
		// Total upload duration ~240ms (> 180ms stall timeout), each gap 60ms (< 180ms).
		for i, ch := range chunks {
			if i > 0 {
				time.Sleep(60 * time.Millisecond)
			}
			if _, err := io.WriteString(conn, ch); err != nil {
				t.Fatal(err)
			}
		}
		resp1, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("first trickle request failed: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp1.Body)
		_ = resp1.Body.Close()
		if resp1.StatusCode != http.StatusOK {
			t.Fatalf("first trickle request status=%d, want 200", resp1.StatusCode)
		}

		// Sleep longer than BodyReadTimeout while idle on the SAME keep-alive connection.
		// If SetReadDeadline(time.Time{}) wasn't cleared, the next request will fail!
		time.Sleep(240 * time.Millisecond)
		payload2 := `{"model":"gpt-6.2-sol","input":"second keepalive turn"}`
		req2 := fmt.Sprintf("POST /v1/responses HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer trusted-token\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", addr, len(payload2), payload2)
		if _, err := io.WriteString(conn, req2); err != nil {
			t.Fatal(err)
		}
		resp2, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("second request on keep-alive conn failed (deadline leaked?): %v", err)
		}
		_, _ = io.Copy(io.Discard, resp2.Body)
		_ = resp2.Body.Close()
		if resp2.StatusCode != http.StatusOK {
			t.Fatalf("second keep-alive request status=%d, want 200", resp2.StatusCode)
		}
	})
}

type budgetBlockingClassifier struct {
	entered chan struct{}
	release chan struct{}
	answers []policy.Answer
}

func (c *budgetBlockingClassifier) Check(ctx context.Context, _ string) ([]policy.Answer, error) {
	select {
	case c.entered <- struct{}{}:
	default:
	}
	select {
	case <-c.release:
		return c.answers, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestMaxInFlightBodyBytesBudget(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	clf := &budgetBlockingClassifier{
		entered: make(chan struct{}, 4),
		release: make(chan struct{}),
		answers: fullAnswers(nil),
	}
	s := New(&testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}}, clf, "secret")
	s.MaxInFlightBodyBytes = 2048
	defer s.Close()

	payload := []byte(`{"model":"gpt-6.2-sol","input":"` + strings.Repeat("x", 1200) + `"}`)

	// Start request 1; it buffers ~1235 bytes and pauses inside classifier.
	done1 := make(chan int, 1)
	go func() {
		req1 := authorizedRequest(http.MethodPost, "/v1/responses", bytes.NewReader(payload))
		w1 := httptest.NewRecorder()
		s.ServeHTTP(w1, req1)
		done1 <- w1.Code
	}()
	<-clf.entered

	// Request 2 (~1235 bytes) exceeds the 2048-byte in-flight budget -> immediate 503 + Retry-After: 1.
	req2 := authorizedRequest(http.MethodPost, "/v1/responses", bytes.NewReader(payload))
	w2 := httptest.NewRecorder()
	s.ServeHTTP(w2, req2)
	if w2.Code != http.StatusServiceUnavailable {
		t.Fatalf("req2 status=%d body=%q, want 503", w2.Code, w2.Body.String())
	}
	if ra := w2.Header().Get("Retry-After"); ra != "1" {
		t.Fatalf("req2 Retry-After=%q, want 1", ra)
	}
	if w2.Header().Get("X-Request-Id") == "" {
		t.Fatal("req2 missing X-Request-Id on 503")
	}

	// Unblock request 1 and ensure budget returns cleanly to 0.
	close(clf.release)
	if code1 := <-done1; code1 != http.StatusOK {
		t.Fatalf("req1 status=%d, want 200", code1)
	}
	if cur := s.inFlightBodyBytes.Load(); cur != 0 {
		t.Fatalf("inFlightBodyBytes after req1 finished = %d, want 0", cur)
	}

	// Request 3 succeeds after budget freed.
	req3 := authorizedRequest(http.MethodPost, "/v1/responses", bytes.NewReader(payload))
	w3 := httptest.NewRecorder()
	s.ServeHTTP(w3, req3)
	if w3.Code != http.StatusOK {
		t.Fatalf("req3 status=%d, want 200", w3.Code)
	}
	if cur := s.inFlightBodyBytes.Load(); cur != 0 {
		t.Fatalf("inFlightBodyBytes after req3 finished = %d, want 0", cur)
	}

	// Error paths (invalid JSON 400, blocked 403) must also release budget back to 0.
	badReq := authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader("{broken"))
	wBad := httptest.NewRecorder()
	s.ServeHTTP(wBad, badReq)
	if wBad.Code != http.StatusBadRequest {
		t.Fatalf("badReq status=%d, want 400", wBad.Code)
	}
	if cur := s.inFlightBodyBytes.Load(); cur != 0 {
		t.Fatalf("inFlightBodyBytes after 400 = %d, want 0", cur)
	}
}

func TestTransportSettingsAndDisableCompression(t *testing.T) {
	var upstreamAcceptEncoding string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamAcceptEncoding = r.Header.Get("Accept-Encoding")
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	s := New(&testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}}, &testClassifier{answers: fullAnswers(nil)}, "secret")
	defer s.Close()

	if s.transport.MaxIdleConns != 1024 {
		t.Fatalf("MaxIdleConns=%d, want 1024", s.transport.MaxIdleConns)
	}
	if s.transport.MaxIdleConnsPerHost != 512 {
		t.Fatalf("MaxIdleConnsPerHost=%d, want 512", s.transport.MaxIdleConnsPerHost)
	}
	s.SetUpstreamMaxIdleConnsPerHost(768)
	if s.transport.MaxIdleConnsPerHost != 768 || s.transport.MaxIdleConns < 768 {
		t.Fatalf("after SetUpstreamMaxIdleConnsPerHost(768): MaxIdleConns=%d PerHost=%d", s.transport.MaxIdleConns, s.transport.MaxIdleConnsPerHost)
	}
	if s.transport.IdleConnTimeout != 60*time.Second {
		t.Fatalf("IdleConnTimeout=%v, want 60s", s.transport.IdleConnTimeout)
	}
	if s.transport.WriteBufferSize != 32<<10 || s.transport.ReadBufferSize != 32<<10 {
		t.Fatalf("buffers=(%d,%d), want (32768,32768)", s.transport.WriteBufferSize, s.transport.ReadBufferSize)
	}
	if !s.transport.DisableCompression {
		t.Fatal("expected DisableCompression=true")
	}

	req := authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-6.2-sol","input":"hi"}`))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d, want 200", w.Code)
	}
	if upstreamAcceptEncoding != "" {
		t.Fatalf("upstream received injected Accept-Encoding=%q, want empty", upstreamAcceptEncoding)
	}
}
