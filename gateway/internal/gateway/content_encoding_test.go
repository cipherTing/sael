package gateway

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func compressBytes(t *testing.T, encoding string, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	switch encoding {
	case "gzip", "x-gzip":
		w := gzip.NewWriter(&buf)
		if _, err := w.Write(raw); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	case "deflate":
		w := zlib.NewWriter(&buf)
		if _, err := w.Write(raw); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	case "zstd":
		w, err := zstd.NewWriter(&buf)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(raw); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unsupported test encoding %q", encoding)
	}
	return buf.Bytes()
}

func TestContentEncodingStreamDecodeAndStripHeader(t *testing.T) {
	for _, enc := range []string{"zstd", "gzip", "x-gzip", "deflate"} {
		t.Run(enc+"_clean_forwards_uncompressed", func(t *testing.T) {
			var gotBody []byte
			var gotCE string
			var gotTE []string
			var gotCL int64
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotCE = r.Header.Get("Content-Encoding")
				gotTE = append([]string(nil), r.TransferEncoding...)
				gotCL = r.ContentLength
				gotBody, _ = io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"ok":true}`))
			}))
			defer up.Close()

			c := &testClassifier{answers: fullAnswers(nil)}
			s := New(&testStore{policy: activePolicy(), upstream: UpstreamConfig{BaseURL: up.URL}}, c, "secret")
			defer s.Close()

			plain := []byte(`{"model":"gpt-6.2-sol","input":"hello compressed world"}`)
			wire := compressBytes(t, enc, plain)
			req := authorizedRequest(http.MethodPost, "/v1/responses", bytes.NewReader(wire))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Content-Encoding", enc)
			req.ContentLength = -1 // exercise chunked clearing too
			req.TransferEncoding = []string{"chunked"}

			w := httptest.NewRecorder()
			s.ServeHTTP(w, req)
			if w.Code != http.StatusOK || c.calls != 1 {
				t.Fatalf("enc=%s status=%d clf=%d body=%q", enc, w.Code, c.calls, w.Body.String())
			}
			if gotCE != "" {
				t.Fatalf("upstream still received Content-Encoding=%q", gotCE)
			}
			if len(gotTE) != 0 {
				t.Fatalf("upstream still received TransferEncoding=%v", gotTE)
			}
			if gotCL != int64(len(plain)) {
				t.Fatalf("upstream ContentLength=%d, want %d", gotCL, len(plain))
			}
			if !bytes.Equal(gotBody, plain) {
				t.Fatalf("upstream body=%q, want %q", gotBody, plain)
			}
		})

		t.Run(enc+"_blocked_does_not_reach_upstream", func(t *testing.T) {
			c := &testClassifier{answers: fullAnswers(map[string]float64{"cyber_abuse": 0.9})}
			s, _, calls := makeServer(t, activePolicy(), c)
			plain := []byte(`{"model":"gpt-6.2-sol","input":"danger"}`)
			wire := compressBytes(t, enc, plain)
			req := authorizedRequest(http.MethodPost, "/v1/responses", bytes.NewReader(wire))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Content-Encoding", enc)

			w := httptest.NewRecorder()
			s.ServeHTTP(w, req)
			if w.Code != http.StatusForbidden || *calls != 0 || c.calls != 1 {
				t.Fatalf("enc=%s status=%d calls=%d clf=%d body=%q", enc, w.Code, *calls, c.calls, w.Body.String())
			}
		})
	}
}

func TestContentEncodingCompressedMultipart(t *testing.T) {
	var raw bytes.Buffer
	mw := multipart.NewWriter(&raw)
	_ = mw.WriteField("model", "gpt-image-2")
	_ = mw.WriteField("prompt", "danger")
	_ = mw.Close()

	wire := compressBytes(t, "zstd", raw.Bytes())
	c := &testClassifier{answers: fullAnswers(map[string]float64{"cyber_abuse": 0.9})}
	s, _, calls := makeServer(t, activePolicy(), c)
	req := authorizedRequest(http.MethodPost, "/v1/images/edits", bytes.NewReader(wire))
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Content-Encoding", "zstd")

	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden || *calls != 0 || c.calls != 1 {
		t.Fatalf("status=%d calls=%d clf=%d body=%q", w.Code, *calls, c.calls, w.Body.String())
	}
}

func TestContentEncodingErrorsAndBombProtection(t *testing.T) {
	t.Run("unsupported_br_returns_415_with_accept_encoding", func(t *testing.T) {
		s, _, calls := makeServer(t, activePolicy(), &testClassifier{})
		req := authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader("compressed"))
		req.Header.Set("Content-Encoding", "br")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusUnsupportedMediaType || *calls != 0 {
			t.Fatalf("status=%d calls=%d body=%q", w.Code, *calls, w.Body.String())
		}
		if ae := w.Header().Get("Accept-Encoding"); !strings.Contains(ae, "zstd") || !strings.Contains(ae, "gzip") {
			t.Fatalf("missing RFC 9110 Accept-Encoding on 415: %q", ae)
		}
	})

	t.Run("stacked_encoding_returns_415", func(t *testing.T) {
		s, _, calls := makeServer(t, activePolicy(), &testClassifier{})
		req := authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader("compressed"))
		req.Header.Add("Content-Encoding", "gzip")
		req.Header.Add("Content-Encoding", "zstd")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusUnsupportedMediaType || *calls != 0 {
			t.Fatalf("status=%d calls=%d body=%q", w.Code, *calls, w.Body.String())
		}
	})

	t.Run("comma_stacked_encoding_returns_415", func(t *testing.T) {
		s, _, calls := makeServer(t, activePolicy(), &testClassifier{})
		req := authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader("compressed"))
		req.Header.Set("Content-Encoding", "gzip, deflate")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusUnsupportedMediaType || *calls != 0 {
			t.Fatalf("status=%d calls=%d body=%q", w.Code, *calls, w.Body.String())
		}
	})

	t.Run("identity_and_case_insensitive_zstd_allowed", func(t *testing.T) {
		c := &testClassifier{answers: fullAnswers(nil)}
		s, _, calls := makeServer(t, activePolicy(), c)
		plain := []byte(`{"model":"gpt-6.2-sol","input":"hello"}`)
		req := authorizedRequest(http.MethodPost, "/v1/responses", bytes.NewReader(plain))
		req.Header.Set("Content-Encoding", "IDENTITY")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusCreated || *calls != 1 {
			t.Fatalf("identity status=%d calls=%d body=%q", w.Code, *calls, w.Body.String())
		}

		wire := compressBytes(t, "zstd", plain)
		req2 := authorizedRequest(http.MethodPost, "/v1/responses", bytes.NewReader(wire))
		req2.Header.Set("Content-Encoding", "identity, ZSTD")
		w2 := httptest.NewRecorder()
		s.ServeHTTP(w2, req2)
		if w2.Code != http.StatusCreated || *calls != 2 {
			t.Fatalf("identity+zstd status=%d calls=%d body=%q", w2.Code, *calls, w2.Body.String())
		}
	})

	t.Run("exact_max_body_bytes_decompressed_allowed", func(t *testing.T) {
		c := &testClassifier{answers: fullAnswers(nil)}
		s, _, calls := makeServer(t, activePolicy(), c)
		plain := []byte(`{"model":"gpt-6.2-sol","input":"` + strings.Repeat("x", 256) + `"}`)
		s.MaxBodyBytes = int64(len(plain))
		wire := compressBytes(t, "zstd", plain)
		if int64(len(wire)) >= s.MaxBodyBytes {
			t.Fatalf("test setup error: wire=%d >= limit=%d", len(wire), s.MaxBodyBytes)
		}
		req := authorizedRequest(http.MethodPost, "/v1/responses", bytes.NewReader(wire))
		req.Header.Set("Content-Encoding", "zstd")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusCreated || *calls != 1 {
			t.Fatalf("exact boundary status=%d calls=%d body=%q", w.Code, *calls, w.Body.String())
		}
	})

	for _, enc := range []string{"zstd", "gzip", "deflate"} {
		t.Run("corrupt_"+enc+"_returns_400_honest_message", func(t *testing.T) {
			s, _, calls := makeServer(t, activePolicy(), &testClassifier{})
			req := authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader("not-valid-compressed-bytes"))
			req.Header.Set("Content-Encoding", enc)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, req)
			if w.Code != http.StatusBadRequest || *calls != 0 {
				t.Fatalf("enc=%s status=%d calls=%d body=%q", enc, w.Code, *calls, w.Body.String())
			}
			if !strings.Contains(strings.ToLower(w.Body.String()), "compressed") || strings.Contains(w.Body.String(), "JSON") {
				t.Fatalf("expected honest compressed body error, got %q", w.Body.String())
			}
		})

		t.Run("decompression_bomb_"+enc+"_returns_413", func(t *testing.T) {
			s, _, calls := makeServer(t, activePolicy(), &testClassifier{})
			s.MaxBodyBytes = 1024
			hugePlain := []byte(`{"model":"m","input":"` + strings.Repeat("a", 8192) + `"}`)
			wire := compressBytes(t, enc, hugePlain)
			if int64(len(wire)) >= s.MaxBodyBytes {
				t.Fatalf("test setup error: wire=%d >= limit=%d", len(wire), s.MaxBodyBytes)
			}
			req := authorizedRequest(http.MethodPost, "/v1/responses", bytes.NewReader(wire))
			req.Header.Set("Content-Encoding", enc)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, req)
			if w.Code != http.StatusRequestEntityTooLarge || *calls != 0 {
				t.Fatalf("enc=%s status=%d calls=%d body=%q", enc, w.Code, *calls, w.Body.String())
			}
		})
	}
}

func TestPooledGzipAndZlibReadersReuseCleanlyAcrossConcurrentAndCorruptInputs(t *testing.T) {
	for _, enc := range []string{"gzip", "deflate"} {
		t.Run(enc, func(t *testing.T) {
			plainA := []byte(`{"input":"payload alpha ` + strings.Repeat("a", 2048) + `"}`)
			plainB := []byte(`{"input":"payload beta ` + strings.Repeat("b", 4096) + `"}`)
			wireA := compressBytes(t, enc, plainA)
			wireB := compressBytes(t, enc, plainB)

			// Interleave valid, corrupt, and empty inputs to prove pooled readers never retain stale state.
			for i := 0; i < 20; i++ {
				if _, err := readDecodedRequestBody(io.NopCloser(strings.NewReader("corrupt-stream")), enc, 14, 1<<20, nil); err == nil {
					t.Fatalf("iter %d: corrupt stream unexpectedly succeeded", i)
				}
				gotA, err := readDecodedRequestBody(io.NopCloser(bytes.NewReader(wireA)), enc, int64(len(wireA)), 1<<20, nil)
				if err != nil || !bytes.Equal(gotA, plainA) {
					t.Fatalf("iter %d A: err=%v len=%d want=%d", i, err, len(gotA), len(plainA))
				}
				gotB, err := readDecodedRequestBody(io.NopCloser(bytes.NewReader(wireB)), enc, int64(len(wireB)), 1<<20, nil)
				if err != nil || !bytes.Equal(gotB, plainB) {
					t.Fatalf("iter %d B: err=%v len=%d want=%d", i, err, len(gotB), len(plainB))
				}
			}
		})
	}
}

func TestReadDecodedRequestBodyCapacityHintRespectsTightBudget(t *testing.T) {
	// Verify decodedCapacityHint scales typical compressed Content-Length by 4x,
	// capped by maxBodyBytes, and never triggers false budget errors when actual
	// decompressed payload fits inside a tight MaxInFlightBodyBytes.
	if got := decodedCapacityHint(1000, 1<<20, nil); got != 4000 {
		t.Fatalf("decodedCapacityHint(1000)=%d, want 4000", got)
	}
	if got := decodedCapacityHint(500, 1024, nil); got != 1024 {
		t.Fatalf("decodedCapacityHint clamped to maxBodyBytes=%d, want 1024", got)
	}

	// Hard-to-compress payload where 4x wire size exceeds MaxInFlightBodyBytes,
	// yet the actual decompressed payload easily fits within MaxInFlightBodyBytes.
	s, _, _ := makeServer(t, activePolicy(), &testClassifier{answers: fullAnswers(nil)})
	plain := []byte(`{"input":"` + strings.Repeat("0123456789abcdef", 16) + `"}`) // 268 bytes
	wire := compressBytes(t, "gzip", plain)
	// Choose a tight budget larger than plain+1 but smaller than 4*len(wire) if wire*4 > plain.
	s.MaxInFlightBodyBytes = int64(len(plain) + 64)
	res := s.newBodyBudgetReservation()
	defer res.Release()

	got, err := readDecodedRequestBody(io.NopCloser(bytes.NewReader(wire)), "gzip", int64(len(wire)), 1<<20, res)
	if err != nil {
		t.Fatalf("tight budget false rejection: err=%v (plain=%d wire=%d budget=%d)", err, len(plain), len(wire), s.MaxInFlightBodyBytes)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("decompressed mismatch: len=%d want=%d", len(got), len(plain))
	}
}
