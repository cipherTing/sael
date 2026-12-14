package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cipherTing/sael/gateway/internal/policy"
	"github.com/cipherTing/sael/gateway/internal/protocol"
)

func referenceCanonicalJSON(raw json.RawMessage) []byte {
	trimmed := bytes.TrimSpace(raw)
	var value any
	if json.Unmarshal(trimmed, &value) != nil {
		return raw
	}
	normalized, err := json.Marshal(value)
	if err != nil {
		return raw
	}
	return normalized
}

func TestGeminiTranscriptSessionBlock(t *testing.T) {
	store := &lengthSessionStore{batchSessionStore: &batchSessionStore{testStore: &testStore{blocked: map[string]time.Time{}}}}
	s := New(store, nil, "secret")
	defer s.Close()

	// startsUserTurn must recognize Gemini explicit user, omitted-role user,
	// and must reject functionResponse / function_response turns and model turns.
	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{"explicit_user", `{"role":"user","parts":[{"text":"hello"}]}`, true},
		{"omitted_role_user", `{"parts":[{"text":"hello"}]}`, true},
		{"function_response_camel", `{"role":"user","parts":[{"functionResponse":{"name":"tool","response":{"ok":true}}}]}`, false},
		{"function_response_snake_omitted_role", `{"parts":[{"function_response":{"name":"tool","response":{"ok":true}}}]}`, false},
		{"mixed_function_response_and_text", `{"parts":[{"functionResponse":{"name":"tool","response":{}}},{"text":"follow up"}]}`, true},
		{"model_turn", `{"role":"model","parts":[{"text":"reply"}]}`, false},
	} {
		t.Run("startsUserTurn/"+tc.name, func(t *testing.T) {
			if got := startsUserTurn(json.RawMessage(tc.raw)); got != tc.want {
				t.Fatalf("startsUserTurn(%s) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}

	turn1 := []byte(`{"systemInstruction":{"parts":[{"text":"be safe"}]},"contents":[{"role":"user","parts":[{"text":"setup"}]},{"role":"model","parts":[{"text":"ok"}]},{"parts":[{"text":"trigger"}]}]}`)
	turn1Plan := transcriptBlockPlan("cred-g", "gemini", turn1)
	if turn1Plan.exact == "" || turn1Plan.preLatest == "" || turn1Plan.exactLen != 3 || turn1Plan.preLatestLen != 2 {
		t.Fatalf("gemini transcript plan unexpected: %+v", turn1Plan)
	}

	// Changing systemInstruction must change transcript identity.
	turn1DiffSys := []byte(`{"systemInstruction":{"parts":[{"text":"other"}]},"contents":[{"role":"user","parts":[{"text":"setup"}]},{"role":"model","parts":[{"text":"ok"}]},{"parts":[{"text":"trigger"}]}]}`)
	if got := transcriptBlockPlan("cred-g", "gemini", turn1DiffSys).exact; got == "" || got == turn1Plan.exact {
		t.Fatalf("systemInstruction change did not alter gemini hash: got=%q base=%q", got, turn1Plan.exact)
	}

	// End-to-end rememberSessionBlock + sessionBlocked for Gemini continuation.
	ctx := context.Background()
	r := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:generateContent", http.NoBody)
	s.rememberSessionBlock(ctx, sessionPlanForRequest(r, "cred-g", "192.0.2.1", turn1, "gemini"), time.Hour)

	cont := []byte(`{"systemInstruction":{"parts":[{"text":"be safe"}]},"contents":[{"role":"user","parts":[{"text":"setup"}]},{"role":"model","parts":[{"text":"ok"}]},{"parts":[{"text":"trigger"}]},{"role":"model","parts":[{"text":"blocked"}]},{"parts":[{"text":"retry"}]}]}`)
	if key, src := s.sessionBlocked(ctx, sessionPlanForRequest(r, "cred-g", "192.0.2.1", cont, "gemini")); key == "" || src != "history" {
		t.Fatalf("gemini continuation not blocked: key=%q src=%q", key, src)
	}

	unrelated := []byte(`{"systemInstruction":{"parts":[{"text":"be safe"}]},"contents":[{"parts":[{"text":"brand new topic"}]}]}`)
	if key, src := s.sessionBlocked(ctx, sessionPlanForRequest(r, "cred-g", "192.0.2.1", unrelated, "gemini")); key != "" || src != "" {
		t.Fatalf("unrelated gemini turn falsely blocked: key=%q src=%q", key, src)
	}
}

func TestWriteCanonicalJSONGoldenParity(t *testing.T) {
	cases := []struct {
		name string
		raw  []byte
	}{
		{"null", []byte(`  null  `)},
		{"bool_true", []byte(`true`)},
		{"bool_false", []byte(`false`)},
		{"plain_ascii_string", []byte(`"hello world 1234567890+/=:"`)},
		{"html_chars_and_escapes", []byte(`"a<b&c>d\"e\\f\/g\bh\fi\nj\rk\tl\u0000\u001f\u007f"`)},
		{"unicode_and_separators", []byte("\"你好世界😀\u2028line\u2029para\\u2028\\u2029\"")},
		{"surrogate_pair_and_lone", []byte(`"\uD83D\uDE00-\uD800-\uDC00-\uD83D\u0041"`)},
		{"invalid_raw_utf8", []byte{'"', 'a', 0xff, 0xfe, 'b', '"'}},
		{"numbers_basic", []byte(`[0,-0,-0.0,1,1.0,1.500,-42,1e0,1e5,1e-6,1e-7,1e-9,1e-10,1e20,1e21,9007199254740993,3.141592653589793,-123456.789e+12]`)},
		{"number_overflow_fallback", []byte(`{"n":1e400}`)},
		{"unsorted_nested_object", []byte(`{"z": 1, "a": {"d": true, "c": [3, 2, 1]}, "m": null}`)},
		{"escaped_and_duplicate_keys", []byte(`{"b":1,"\u0061":2,"b":3,"a":4,"<tag>":"&value>"}`)},
		{"empty_containers", []byte(`{"a":{},"b":[],"c":{"d":[{}]}}`)},
		{"openai_message", []byte(`{ "content" : [ { "text": "hello <world> & \"friends\"", "type": "input_text" } ], "role" : "user" }`)},
		{"gemini_content", []byte(`{"parts":[{"inlineData":{"mimeType":"image/png","data":"iVBORw0KGgoAAAANSUhEUg=="}},{"text":"分析<这张图>&细节"}],"role":"user"}`)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantBytes := referenceCanonicalJSON(tc.raw)
			wantSum := sha256.Sum256(wantBytes)

			var buf bytes.Buffer
			h := sha256.New()
			writeCanonicalJSONToHash(h, tc.raw)
			var gotSum [sha256.Size]byte
			copy(gotSum[:], h.Sum(nil))

			writeCanonicalJSONToWriter(&buf, tc.raw)
			if !bytes.Equal(buf.Bytes(), wantBytes) {
				t.Fatalf("canonical bytes mismatch:\n got: %q\nwant: %q", buf.Bytes(), wantBytes)
			}
			if gotSum != wantSum {
				t.Fatalf("sha256 mismatch:\n got: %x\nwant: %x", gotSum, wantSum)
			}
		})
	}
}

func TestAsyncStartReviewDetachesLargeBody(t *testing.T) {
	t.Run("explicit_session_drops_derive_and_keysAt", func(t *testing.T) {
		body := []byte(`{"conversation":"conv_explicit","input":[{"role":"user","content":"hello"}]}`)
		r := httptest.NewRequest(http.MethodPost, "/v1/responses", http.NoBody)
		plan := sessionPlanForRequest(r, "cred-1", "192.0.2.1", body, "openai_responses")
		detached := plan.detachForAsync(true)
		if detached.keysAt != nil || detached.derive != nil {
			t.Fatalf("explicit session retained closures: keysAt=%v derive=%v", detached.keysAt != nil, detached.derive != nil)
		}
		if detached.explicit == "" || detached.explicit != plan.explicit {
			t.Fatalf("explicit session hash lost: got=%q want=%q", detached.explicit, plan.explicit)
		}
	})

	t.Run("small_body_without_explicit_session_clones_and_detaches", func(t *testing.T) {
		body := []byte(`{"input":[{"role":"user","content":"original-message-content"}]}`)
		r := httptest.NewRequest(http.MethodPost, "/v1/responses", http.NoBody)
		plan := sessionPlanForRequest(r, "cred-1", "192.0.2.1", body, "openai_responses")
		wantHash := transcriptBlockPlan("cred-1", "openai_responses", body).exact

		detached := plan.detachForAsync(false)
		if detached.keysAt != nil {
			t.Fatal("detached plan still holds keysAt closure")
		}
		if detached.derive == nil {
			t.Fatal("small body without explicit session should retain cloned derive")
		}
		// Overwrite original body in-place to prove detached closure does NOT alias body!
		copy(body, strings.Repeat("Z", len(body)))
		gotHash := detached.history().exact
		if gotHash != wantHash {
			t.Fatalf("detached plan aliased mutated body: got=%q want=%q", gotHash, wantHash)
		}
	})

	t.Run("large_body_over_1MiB_drops_derive_for_nonblocking_async", func(t *testing.T) {
		bigText := strings.Repeat("a", (1<<20)+4096)
		body := []byte(`{"input":[{"role":"user","content":"` + bigText + `"}]}`)
		r := httptest.NewRequest(http.MethodPost, "/v1/responses", http.NoBody)
		plan := sessionPlanForRequest(r, "cred-1", "192.0.2.1", body, "openai_responses")
		detached := plan.detachForAsync(false)
		if detached.keysAt != nil || detached.derive != nil {
			t.Fatalf("large body (>1MiB) retained async closure: keysAt=%v derive=%v", detached.keysAt != nil, detached.derive != nil)
		}
	})

	t.Run("nonblocking_evaluateTurn_detaches_event_sessionPlan", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer up.Close()

		p := activePolicy()
		p.Scenes[0].ReviewMode = policy.NonBlocking
		clf := &budgetBlockingClassifier{
			entered: make(chan struct{}, 2),
			release: make(chan struct{}),
			answers: fullAnswers(map[string]float64{"cyber_abuse": 0.9}),
		}
		st := &testStore{policy: p, upstream: UpstreamConfig{BaseURL: up.URL}}
		s := New(st, clf, "secret")
		defer s.Close()

		bigPayload := []byte(`{"model":"gpt-6.2-sol","input":[{"role":"user","content":"` + strings.Repeat("x", (1<<20)+4096) + `"},{"role":"assistant","content":"ok"},{"role":"user","content":"danger"}]}`)
		req := authorizedRequest(http.MethodPost, "/v1/responses", bytes.NewReader(bigPayload))
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d, want 200", w.Code)
		}
		<-clf.entered
		if cur := s.inFlightBodyBytes.Load(); cur != 0 {
			t.Fatalf("inFlightBodyBytes still held while async review pending: %d", cur)
		}
		close(clf.release)
		s.Close()
	})
}

func TestTranscriptBlockPlanLowAlloc(t *testing.T) {
	items := make([]map[string]any, 20)
	chunk := strings.Repeat("abcdefghij0123456789", 2500) // 50 KB per item -> ~1 MiB total
	for i := range items {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		items[i] = map[string]any{"role": role, "content": chunk}
	}
	body, err := json.Marshal(map[string]any{"model": "gpt-6.2-sol", "input": items})
	if err != nil {
		t.Fatal(err)
	}
	var parsed protocol.ParsedJSON
	if err := protocol.ParseJSONInto(body, &parsed); err != nil {
		t.Fatal(err)
	}
	rawSeq, _ := parsed.Raw(protocol.FieldInput)
	allocs := testing.AllocsPerRun(5, func() {
		seq, ok := transcriptSequenceFromRaw("openai_responses", rawSeq)
		if !ok || len(seq) != 20 {
			t.Fatalf("bad seq: ok=%v len=%d", ok, len(seq))
		}
		plan := transcriptBlockPlanFromSequence("cred-bench", "openai_responses", nil, false, seq)
		if plan.exact == "" || plan.preLatest == "" {
			t.Fatalf("empty plan: %+v", plan)
		}
	})
	if allocs > 100 {
		t.Fatalf("transcriptBlockPlanFromSequence allocated %.0f objects per 1MiB run (want <= 100)", allocs)
	}
}
