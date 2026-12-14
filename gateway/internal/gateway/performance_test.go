package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/cipherTing/sael/gateway/internal/policy"
	"github.com/cipherTing/sael/gateway/internal/privacy"
	"github.com/cipherTing/sael/gateway/internal/protocol"
)

type performanceStore struct{ *testStore }

func (s *performanceStore) Increment(context.Context, Count) error  { return nil }
func (s *performanceStore) WriteEvent(context.Context, Event) error { return nil }

type performanceClassifier struct{ answers []policy.Answer }

func (c performanceClassifier) Check(context.Context, string) ([]policy.Answer, error) {
	return c.answers, nil
}

// These isolate gateway CPU/allocation cost: persistence and model inference are excluded.
func BenchmarkGatewayRequest(b *testing.B) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()
	for _, size := range []int{1024, 16384} {
		for _, mode := range []string{"disabled", "clean", "hit"} {
			b.Run(fmt.Sprintf("%s/%dB", mode, size), func(b *testing.B) {
				p := activePolicy()
				p.Enabled = mode != "disabled"
				preview := 200
				p.PreviewChars = &preview
				values := map[string]float64{}
				if mode == "hit" {
					values["cyber_abuse"] = .9
				}
				store := &performanceStore{&testStore{policy: p, upstream: UpstreamConfig{BaseURL: upstream.URL}}}
				server := New(store, performanceClassifier{fullAnswers(values)}, "test")
				text := strings.Repeat("The current user asks a routine question. ", size/40+1)[:size]
				raw, _ := json.Marshal(map[string]any{"model": "benchmark", "input": text})
				body := string(raw)
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					w := httptest.NewRecorder()
					server.ServeHTTP(w, authorizedRequest("POST", "/v1/responses", strings.NewReader(body)))
					if w.Code != 200 && w.Code != 403 {
						b.Fatal(w.Code)
					}
				}
			})
		}
	}
}
func BenchmarkInputPreflight(b *testing.B) {
	for _, size := range []int{1024, 16384, 131072} {
		b.Run(fmt.Sprintf("%dB", size), func(b *testing.B) {
			part := "用户当前输入一段普通文本进行分类。"
			text := strings.Repeat(part, size/len(part)+1)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if chars, _ := inputCharsOverLimit(text, DefaultJevInputChars); chars == 0 {
					b.Fatal("empty input")
				}
			}
		})
	}
}
func BenchmarkRequestExtract(b *testing.B) {
	for _, history := range []int{0, 65536, 1048576} {
		b.Run(fmt.Sprintf("history_%dB", history), func(b *testing.B) {
			raw, _ := json.Marshal(map[string]any{"model": "benchmark", "messages": []any{map[string]string{"role": "user", "content": strings.Repeat("x", history)}, map[string]string{"role": "assistant", "content": "reply"}, map[string]string{"role": "user", "content": "current user text"}}})
			b.ReportAllocs()
			b.SetBytes(int64(len(raw)))
			b.ResetTimer()
			for b.Loop() {
				m, err := protocol.Extract("/v1/chat/completions", raw)
				if err != nil || m.Text != "current user text" {
					b.Fatal(m, err)
				}
			}
		})
	}
}
func BenchmarkPromptRedaction(b *testing.B) {
	for _, size := range []int{1024, 16384} {
		b.Run(fmt.Sprintf("%dB", size), func(b *testing.B) {
			text := strings.Repeat("用户当前输入普通文字，凭据 api_key=example-secret-value 和邮件 person@example.com。", size/100+1)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				_ = privacy.RedactText(text)
			}
		})
	}
}

func BenchmarkWSObserveUpstreamDelta(b *testing.B) {
	store := &performanceStore{&testStore{policy: activePolicy()}}
	s := New(store, performanceClassifier{fullAnswers(nil)}, "test")
	defer s.Close()
	wsState := &wsSessionState{}
	wsState.lastResponseID.Store("")
	delta := []byte(`{"type":"response.output_text.delta","sequence_number":42,"item_id":"msg_0123456789","output_index":0,"content_index":0,"delta":"The quick brown fox jumps over the lazy dog."}`)
	ctx := context.Background()
	b.ReportAllocs()
	b.SetBytes(int64(len(delta)))
	b.ResetTimer()
	for b.Loop() {
		s.observeWSUpstreamFrame(ctx, nil, wsState, websocket.MessageText, delta)
	}
}

func BenchmarkWSTurnModeration(b *testing.B) {
	for _, size := range []int{1024, 16384} {
		b.Run(fmt.Sprintf("clean/%dB", size), func(b *testing.B) {
			p := activePolicy()
			preview := 200
			p.PreviewChars = &preview
			key := CredentialFingerprint("https://upstream.example", "bench-secret")
			st := &securityTestStore{
				testStore: &testStore{policy: p, upstream: UpstreamConfig{BaseURL: "https://upstream.example"}},
				keys:      map[string]bool{key: true},
			}
			s := New(st, performanceClassifier{fullAnswers(nil)}, "test")
			defer s.Close()
			req := httptest.NewRequest(http.MethodGet, "/v1/responses", http.NoBody)
			req.Header.Set("Authorization", "Bearer bench-secret")
			req.RemoteAddr = "192.0.2.10:1234"
			state := &forwardState{key: key, trusted: true}
			wsState := &wsSessionState{}
			wsState.lastResponseID.Store("")
			text := strings.Repeat("The current user asks a routine question. ", size/40+1)[:size]
			payload, _ := json.Marshal(map[string]any{"type": "response.create", "model": "benchmark", "input": text})
			ctx := context.Background()
			b.ReportAllocs()
			b.SetBytes(int64(len(payload)))
			b.ResetTimer()
			for b.Loop() {
				var parsed protocol.ParsedJSON
				if err := protocol.ParseJSONInto(payload, &parsed); err != nil {
					b.Fatal(err)
				}
				forward, blockErr := s.handleWSTurnParsed(ctx, req, state, wsState, websocket.MessageText, payload, &parsed, nil)
				if !forward || blockErr != nil {
					b.Fatalf("unexpected block: forward=%v blockErr=%+v", forward, blockErr)
				}
			}
		})
	}
}

func BenchmarkReadRequestBody(b *testing.B) {
	for _, sizeMB := range []int{1, 16, 48} {
		size := sizeMB << 20
		payload := bytes.Repeat([]byte("a"), size)
		b.Run(fmt.Sprintf("%dMiB", sizeMB), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(size))
			b.ResetTimer()
			for b.Loop() {
				got, err := readRequestBody(bytes.NewReader(payload), int64(size), 256<<20)
				if err != nil || len(got) != size {
					b.Fatalf("len=%d err=%v", len(got), err)
				}
			}
		})
	}
}

func BenchmarkTranscriptBlockPlan(b *testing.B) {
	for _, tc := range []struct {
		name     string
		items    int
		itemSize int
	}{
		{"1MiB", 20, 50 << 10},
		{"16MiB", 64, 256 << 10},
	} {
		b.Run(tc.name, func(b *testing.B) {
			items := make([]map[string]any, tc.items)
			chunk := strings.Repeat("abcdefghij0123456789+/=:", tc.itemSize/24+1)[:tc.itemSize]
			for i := range items {
				role := "user"
				if i%2 == 1 {
					role = "assistant"
				}
				items[i] = map[string]any{"role": role, "content": chunk}
			}
			raw, err := json.Marshal(map[string]any{"model": "benchmark", "input": items})
			if err != nil {
				b.Fatal(err)
			}
			var parsed protocol.ParsedJSON
			if err := protocol.ParseJSONInto(raw, &parsed); err != nil {
				b.Fatal(err)
			}
			rawSeq, _ := parsed.Raw(protocol.FieldInput)
			b.ReportAllocs()
			b.SetBytes(int64(len(raw)))
			b.ResetTimer()
			for b.Loop() {
				seq, ok := transcriptSequenceFromRaw("openai_responses", rawSeq)
				if !ok {
					b.Fatal("sequence failed")
				}
				plan := transcriptBlockPlanFromSequence("cred-bench", "openai_responses", nil, false, seq)
				if plan.exact == "" {
					b.Fatal("empty plan")
				}
			}
		})
	}
}
