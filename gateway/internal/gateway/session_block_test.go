package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cipherTing/sael/gateway/internal/protocol"
)

func sessionPlanForRequest(r *http.Request, credential, clientIP string, body []byte, protocolName string) sessionBlockPlan {
	var parsed protocol.ParsedJSON
	var parsedPtr *protocol.ParsedJSON
	if len(body) > 0 && protocol.ParseJSONInto(body, &parsed) == nil {
		parsedPtr = &parsed
	}
	return sessionPlanForParsedRequest(r, credential, clientIP, parsedPtr, protocolName)
}

func sessionPlanForWSFrame(r *http.Request, credential, clientIP string, payload []byte, state *wsTranscriptState, prevRespID string) sessionBlockPlan {
	var parsed protocol.ParsedJSON
	var parsedPtr *protocol.ParsedJSON
	if len(payload) > 0 && protocol.ParseJSONInto(payload, &parsed) == nil {
		parsedPtr = &parsed
	}
	return sessionPlanForParsedWSFrame(r, credential, clientIP, parsedPtr, state, prevRespID)
}

func TestSessionPlanDefersHistoryParsing(t *testing.T) {
	r := httptest.NewRequest("POST", "/v1/chat/completions", http.NoBody)
	plan := sessionPlanForRequest(r, "credential", "192.0.2.1", []byte(`{"messages":[{"role":"user","content":"hello"}]}`), "openai_chat")
	if len(plan.transcript.keys) != 0 {
		t.Fatal("request preparation parsed history before checking the risk scope")
	}
}

func TestHistoryLookupSkipsUnactivatedScope(t *testing.T) {
	store := &batchSessionStore{testStore: &testStore{blocked: map[string]time.Time{}}}
	s := New(store, nil, "secret")
	defer s.Close()
	plan := sessionBlockPlan{transcript: transcriptPlan{scope: "not-activated"}, derive: func() transcriptPlan {
		t.Fatal("normal request computed historical fingerprints")
		return transcriptPlan{}
	}}
	if key, _ := s.sessionBlocked(context.Background(), plan); key != "" || len(store.queries) != 0 {
		t.Fatal("normal request queried historical conversation keys")
	}
}

func TestHistoryIdentityIsComputedOncePerRequest(t *testing.T) {
	body := []byte(`{"input":"first"}`)
	r := httptest.NewRequest("POST", "/v1/responses", http.NoBody)
	plan := sessionPlanForRequest(r, "credential", "192.0.2.1", body, "openai_responses")
	first := plan.history()
	copy(body, []byte(`{"input":"other"}`))
	if got := plan.history(); got.exact != first.exact || got.exact == "" {
		t.Fatal("one request recomputed its transcript identity")
	}
}

type batchSessionStore struct {
	*testStore
	queries       [][]string
	explicitError bool
	scopeChecks   int
}

func (s *batchSessionStore) FindSessionBlock(_ context.Context, keys []string, _ time.Time) (string, error) {
	s.queries = append(s.queries, append([]string(nil), keys...))
	if s.explicitError {
		return "", errors.New("Redis unavailable")
	}
	for _, key := range keys {
		if s.blocked[key].After(time.Now()) {
			return key, nil
		}
	}
	return "", nil
}

func (s *batchSessionStore) SessionBlockActive(ctx context.Context, key string, now time.Time) (bool, error) {
	s.scopeChecks++
	return s.testStore.SessionBlockActive(ctx, key, now)
}

func TestSessionHistoryUsesBatchLookupAndKeepsEarliestMatch(t *testing.T) {
	store := &batchSessionStore{testStore: &testStore{blocked: map[string]time.Time{"scope": time.Now().Add(time.Hour), "second": time.Now().Add(time.Hour), "third": time.Now().Add(time.Hour)}}}
	s := New(store, nil, "secret")
	defer s.Close()
	plan := sessionBlockPlan{transcript: transcriptPlan{scope: "scope", keys: []string{"first", "second", "third"}}}
	key, source := s.sessionBlocked(context.Background(), plan)
	if key != "second" || source != "history" {
		t.Fatalf("matched %q/%q", key, source)
	}
	if len(store.queries) != 1 || store.scopeChecks != 1 {
		t.Fatalf("history was not batch-read: batches=%d scope checks=%d", len(store.queries), store.scopeChecks)
	}
}

func TestSessionLookupFailureStopsBeforeHistory(t *testing.T) {
	store := &batchSessionStore{testStore: &testStore{blocked: map[string]time.Time{"scope": time.Now().Add(time.Hour), "history": time.Now().Add(time.Hour)}}, explicitError: true}
	s := New(store, nil, "secret")
	defer s.Close()
	key, _ := s.sessionBlocked(context.Background(), sessionBlockPlan{explicit: "explicit", transcript: transcriptPlan{scope: "scope", keys: []string{"history"}}})
	if key != "" || store.scopeChecks != 0 {
		t.Fatalf("failed explicit read proceeded into history: key=%q scope checks=%d", key, store.scopeChecks)
	}
}

func TestResponsesStringInputSupportsHistoryFreeze(t *testing.T) {
	plan := transcriptBlockPlan("credential", "openai_responses", []byte(`{"input":"hello"}`))
	if plan.exact == "" || len(plan.keys) != 1 {
		t.Fatal("Responses string input cannot be frozen by its transcript")
	}
}

func TestSessionScopeIncludesEmptyUserAgent(t *testing.T) {
	if sessionScopeKey("credential", "192.0.2.1", "") == "" {
		t.Fatal("clients without User-Agent cannot use transcript freezing")
	}
}

func TestUserAgentVersionChangesKeepRiskScope(t *testing.T) {
	for _, versions := range [][2]string{{"Codex CLI 1.2.3", "Codex CLI 1.2.4"}, {"client/1.0", "client/1.9"}} {
		if sessionScopeKey("credential", "192.0.2.1", versions[0]) != sessionScopeKey("credential", "192.0.2.1", versions[1]) {
			t.Fatalf("client version update escaped its risk scope: %v", versions)
		}
	}
}

func TestBlankInstructionsDoNotChangeHistoryIdentity(t *testing.T) {
	base := transcriptBlockPlan("credential", "openai_responses", []byte(`{"input":[{"role":"user","content":"hello"}]}`))
	for _, instructions := range []string{`""`, `"   "`, `"\n\t"`} {
		body := []byte(`{"instructions":` + instructions + `,"input":[{"role":"user","content":"hello"}]}`)
		if transcriptBlockPlan("credential", "openai_responses", body).exact != base.exact {
			t.Fatalf("blank instructions changed conversation identity: %s", instructions)
		}
	}
}

func TestNullInstructionsRemainPartOfHistoryIdentity(t *testing.T) {
	base := transcriptBlockPlan("credential", "openai_responses", []byte(`{"input":"hello"}`))
	withNull := transcriptBlockPlan("credential", "openai_responses", []byte(`{"instructions":null,"input":"hello"}`))
	if withNull.exact == base.exact {
		t.Fatal("null instructions were treated as a blank string")
	}
}

func TestBodyConversationStringIsAnExplicitSession(t *testing.T) {
	if got := bodySessionID("openai_responses", []byte(`{"conversation":"conv_123","input":"hello"}`)); got != "conv_123" {
		t.Fatalf("conversation string not recognized: %q", got)
	}
}

func TestTranscriptLookupIsBoundedAt256Keys(t *testing.T) {
	messages := make([]map[string]string, maxTranscriptLookupKeys+10)
	for i := range messages {
		messages[i] = map[string]string{"role": "user", "content": "message" + string(rune('a'+i%26))}
	}
	body, err := json.Marshal(map[string]any{"messages": messages})
	if err != nil {
		t.Fatal(err)
	}
	plan := transcriptBlockPlan("credential-a", "openai_chat", body)
	if len(plan.keys) != maxTranscriptLookupKeys || !plan.lookupTruncated || plan.exactLen != maxTranscriptLookupKeys+10 {
		t.Fatalf("lookup was not bounded: len=%d truncated=%v exactLen=%d", len(plan.keys), plan.lookupTruncated, plan.exactLen)
	}
}

func TestTranscriptBlockKeysMatchAContinuationButNotAStaticFirstTurn(t *testing.T) {
	first := []byte(`{"messages":[{"role":"user","content":"setup"},{"role":"assistant","content":"ready"},{"role":"user","content":"trigger"}]}`)
	continuation := []byte(`{"messages":[{"role":"user","content":"setup"},{"role":"assistant","content":"ready"},{"role":"user","content":"trigger"},{"role":"assistant","content":"blocked"},{"role":"user","content":"continue"}]}`)
	other := []byte(`{"messages":[{"role":"user","content":"setup"},{"role":"assistant","content":"ready"},{"role":"user","content":"different"}]}`)
	one := transcriptBlockPlan("credential-a", "openai_chat", first)
	two := transcriptBlockPlan("credential-a", "openai_chat", continuation)
	three := transcriptBlockPlan("credential-a", "openai_chat", other)
	if len(one.keys) == 0 || len(two.keys) == 0 {
		t.Fatal("transcript keys were not derived")
	}
	if !containsString(two.keys, one.keys[len(one.keys)-1]) {
		t.Fatal("continuation did not retain the blocked conversation prefix")
	}
	if containsString(three.keys, one.keys[len(one.keys)-1]) {
		t.Fatal("different latest user message reused the blocked prefix")
	}
	if one.exact == "" {
		t.Fatal("transcript plan is missing exact key")
	}
}

func TestTranscriptKeysAreIsolatedByCredentialAndSupportResponsesAndAnthropic(t *testing.T) {
	responses := []byte(`{"instructions":"shared","input":[{"role":"user","content":"setup"},{"role":"assistant","content":"ready"},{"role":"user","content":"trigger"}]}`)
	anthropic := []byte(`{"messages":[{"role":"user","content":"setup"},{"role":"assistant","content":"ready"},{"role":"user","content":"trigger"}]}`)
	a := transcriptBlockPlan("credential-a", "openai_responses", responses)
	b := transcriptBlockPlan("credential-b", "openai_responses", responses)
	if a.exact == "" || b.exact == "" || a.exact == b.exact {
		t.Fatal("responses transcript key crossed credentials")
	}
	if len(transcriptBlockPlan("credential-a", "anthropic", anthropic).keys) == 0 {
		t.Fatal("anthropic transcript was not derived")
	}
}

func TestExplicitSessionIDTakesPriorityAndIsSanitized(t *testing.T) {
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{}`))
	r.Header.Set("X-Session-Id", "  stable-session  ")
	if got := requestSession(r, "body-session"); got != "stable-session" {
		t.Fatalf("session=%q", got)
	}
	r.Header.Set("X-Session-Id", "bad\nvalue")
	if got := requestSession(r, "body-session"); got != "body-session" {
		t.Fatalf("invalid header should be ignored, got %q", got)
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

type lengthSessionStore struct {
	*batchSessionStore
	lengths    map[string]map[int]time.Time
	lengthsErr error
}

var _ SessionBlockLengthStore = (*lengthSessionStore)(nil)

func (s *lengthSessionStore) PutSessionBlockLengths(_ context.Context, scope string, lengths []int, until time.Time) error {
	if s.lengthsErr != nil {
		return s.lengthsErr
	}
	if s.lengths == nil {
		s.lengths = map[string]map[int]time.Time{}
	}
	if s.lengths[scope] == nil {
		s.lengths[scope] = map[int]time.Time{}
	}
	for _, l := range lengths {
		if l > 0 && until.After(s.lengths[scope][l]) {
			s.lengths[scope][l] = until
		}
	}
	return nil
}

func (s *lengthSessionStore) SessionBlockLengths(_ context.Context, scope string, now time.Time) ([]int, error) {
	if s.lengthsErr != nil {
		return nil, s.lengthsErr
	}
	entries := s.lengths[scope]
	if len(entries) == 0 {
		return nil, nil
	}
	out := make([]int, 0, len(entries))
	for l, until := range entries {
		if until.After(now) {
			out = append(out, l)
		}
	}
	slices.Sort(out)
	return out, nil
}

func testChatBody(prefix string, prefixCount, totalCount int) []byte {
	messages := make([]map[string]string, totalCount)
	for i := range messages {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		tag := prefix
		if i >= prefixCount {
			tag = prefix + "-cont"
		}
		messages[i] = map[string]string{"role": role, "content": tag + "-" + strconv.Itoa(i)}
	}
	body, err := json.Marshal(map[string]any{"messages": messages})
	if err != nil {
		panic(err)
	}
	return body
}

func TestLongConversationDoesNotFalseBlockWhenLengthIndexed(t *testing.T) {
	store := &lengthSessionStore{batchSessionStore: &batchSessionStore{testStore: &testStore{blocked: map[string]time.Time{}}}}
	s := New(store, nil, "secret")
	defer s.Close()

	ctx := context.Background()
	r := httptest.NewRequest("POST", "/v1/chat/completions", http.NoBody)
	conv3 := testChatBody("frozen-3", 3, 3)
	conv270 := testChatBody("frozen-270", 270, 270)
	s.rememberSessionBlock(ctx, sessionPlanForRequest(r, "credential-a", "192.0.2.1", conv3, "openai_chat"), time.Hour)
	s.rememberSessionBlock(ctx, sessionPlanForRequest(r, "credential-a", "192.0.2.1", conv270, "openai_chat"), time.Hour)

	unrelated := testChatBody("unrelated", 300, 300)
	if key, source := s.sessionBlocked(ctx, sessionPlanForRequest(r, "credential-a", "192.0.2.1", unrelated, "openai_chat")); key != "" || source != "" {
		t.Fatalf("unrelated 300-item conversation falsely blocked: key=%q source=%q", key, source)
	}

	cont3 := testChatBody("frozen-3", 3, 300)
	if key, source := s.sessionBlocked(ctx, sessionPlanForRequest(r, "credential-a", "192.0.2.1", cont3, "openai_chat")); key == "" || source != "history" || key == "transcript_lookup_limit_exceeded" {
		t.Fatalf("300-item continuation of 3-item freeze not blocked via history: key=%q source=%q", key, source)
	}

	store.queries = nil
	cont270 := testChatBody("frozen-270", 270, 300)
	key, source := s.sessionBlocked(ctx, sessionPlanForRequest(r, "credential-a", "192.0.2.1", cont270, "openai_chat"))
	if key == "" || source != "history" || key == "transcript_lookup_limit_exceeded" {
		t.Fatalf("300-item continuation of 270-item freeze not blocked via history: key=%q source=%q", key, source)
	}
	if len(store.queries) != 1 || len(store.queries[0]) == 0 || len(store.queries[0]) > 4 {
		t.Fatalf("expected single indexed lookup with <= 4 keys, got queries=%v", store.queries)
	}
	// Legacy v1 fallback: when a length-indexed store has an active scope with no recorded lengths,
	// a >256-item conversation falls back to bounded keys without returning transcript_lookup_limit_exceeded.
	legacyStore := &lengthSessionStore{
		batchSessionStore: &batchSessionStore{testStore: &testStore{blocked: map[string]time.Time{"legacy-scope": time.Now().Add(time.Hour)}}},
	}
	legacySrv := New(legacyStore, nil, "secret")
	defer legacySrv.Close()
	rLegacy := httptest.NewRequest("POST", "/v1/chat/completions", http.NoBody)
	legacyPlan := sessionPlanForRequest(rLegacy, "credential-a", "192.0.2.1", unrelated, "openai_chat")
	legacyPlan.transcript.scope = "legacy-scope"
	if key, source := legacySrv.sessionBlocked(ctx, legacyPlan); key != "" || source != "" {
		t.Fatalf("legacy empty-lengths fallback falsely blocked: key=%q source=%q", key, source)
	}
}

func TestTranscriptKeysAtHandlesUnsortedDuplicatesAndMatchesExact(t *testing.T) {
	body := testChatBody("seq", 5, 5)
	plan := transcriptBlockPlan("credential-a", "openai_chat", body)
	keys := transcriptKeysAt("credential-a", "openai_chat", body, []int{5, 0, -1, 3, 5, 3, 99})
	if len(keys) != 2 || keys[0] != plan.keys[2] || keys[1] != plan.exact {
		t.Fatalf("unexpected keys=%v want [%q, %q]", keys, plan.keys[2], plan.exact)
	}
}

func TestExtraSessionKeysMatchAndPersist(t *testing.T) {
	store := &batchSessionStore{testStore: &testStore{blocked: map[string]time.Time{}}}
	s := New(store, nil, "secret")
	defer s.Close()

	ctx := context.Background()
	s.rememberSessionBlock(ctx, sessionBlockPlan{extraKeys: []string{"resp-key-1"}}, time.Hour)

	key, source := s.sessionBlocked(ctx, sessionBlockPlan{extraKeys: []string{"resp-key-1"}})
	if key != "resp-key-1" || source != "explicit" {
		t.Fatalf("got key=%q source=%q, want resp-key-1/explicit", key, source)
	}
}

func TestBodySessionIDExtractsAnthropicSuffixSessionAndSanitizes(t *testing.T) {
	body := []byte(`{"metadata":{"user_id":"user_abc_session_11111111-2222-3333-4444-555555555555"}}`)
	if got := bodySessionID("anthropic", body); got != "11111111-2222-3333-4444-555555555555" {
		t.Fatalf("got=%q", got)
	}
}

func TestSessionPlanForWSFrameAccumulatesAndResetsOnNewChain(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/v1/responses", http.NoBody)
	var state wsTranscriptState

	turn1Body := []byte(`{"type":"response.create","instructions":"sys","input":"first"}`)
	plan1 := sessionPlanForWSFrame(r, "credential-a", "192.0.2.1", turn1Body, &state, "")
	if len(plan1.extraKeys) != 0 {
		t.Fatalf("turn 1 unexpected extraKeys=%v", plan1.extraKeys)
	}
	h1 := plan1.history()
	wantTurn1 := transcriptBlockPlan("credential-a", "openai_responses", turn1Body)
	if h1.exact == "" || h1.exact != wantTurn1.exact || len(state.items) != 1 || !state.hasInstructions {
		t.Fatalf("turn 1 transcript mismatch: h1=%+v want=%+v stateLen=%d hasInstr=%v", h1, wantTurn1, len(state.items), state.hasInstructions)
	}

	turn2Body := []byte(`{"type":"response.create","previous_response_id":"resp_1","input":[{"role":"assistant","content":"ok"},{"role":"user","content":"second"}]}`)
	plan2 := sessionPlanForWSFrame(r, "credential-a", "192.0.2.1", turn2Body, &state, "resp_1")
	wantRespKey := hashSessionKey("credential-a", "resp:resp_1")
	if wantRespKey == "" || wsResponseBlockKey("credential-a", "resp_1") != wantRespKey || !containsString(plan2.extraKeys, wantRespKey) {
		t.Fatalf("turn 2 missing resp extraKey: got=%v want=%q", plan2.extraKeys, wantRespKey)
	}
	if len(state.items) != 3 {
		t.Fatalf("turn 2 state.items len=%d, want 3", len(state.items))
	}
	if keysAt1 := plan2.keysAt([]int{1}); len(keysAt1) != 1 || keysAt1[0] != h1.exact {
		t.Fatalf("turn 2 keysAt([1])=%v, want [%q]", keysAt1, h1.exact)
	}

	// Turn 3 without previous_response_id resets transcript state cleanly (supporting single-object input)
	// without mutating Turn 2's snapshotted plan closures.
	turn3Body := []byte(`{"type":"response.create","input":{"type":"input_text","text":"fresh"}}`)
	plan3 := sessionPlanForWSFrame(r, "credential-a", "192.0.2.1", turn3Body, &state, "")
	if len(plan3.extraKeys) != 0 || len(state.items) != 1 {
		t.Fatalf("turn 3 reset failed: extraKeys=%v stateLen=%d", plan3.extraKeys, len(state.items))
	}
	h2 := plan2.history()
	if h2.exactLen != 3 || !containsString(h2.keys, h1.exact) {
		t.Fatalf("turn 2 snapshotted history mutated after turn 3 reset: h2=%+v h1=%q", h2, h1.exact)
	}
	h3 := plan3.history()
	wantTurn3 := transcriptBlockPlan("credential-a", "openai_responses", []byte(`{"instructions":"sys","input":[{"type":"input_text","text":"fresh"}]}`))
	if h3.exactLen != 1 || h3.exact == "" || h3.exact == h1.exact || h3.exact != wantTurn3.exact {
		t.Fatalf("turn 3 history mismatch: h3=%+v want=%+v h1=%+v", h3, wantTurn3, h1)
	}

	// Turn 4 replacing instructions resets instructions and updates exact key.
	turn4Body := []byte(`{"instructions":"override","input":{"type":"input_text","text":"fresh"}}`)
	plan4 := sessionPlanForWSFrame(r, "credential-a", "192.0.2.1", turn4Body, &state, "")
	if h4 := plan4.history(); h4.exact == "" || h4.exact == h3.exact {
		t.Fatalf("replacing instructions did not change exact key: h4=%+v h3=%+v", h4, h3)
	}

	// Bounds enforcement: max 256 items and max 1 MiB.
	var boundedState wsTranscriptState
	for i := 0; i < maxWSTranscriptItems+20; i++ {
		itemBody := []byte(`{"previous_response_id":"resp_bound","input":"msg-` + strconv.Itoa(i) + `"}`)
		sessionPlanForWSFrame(r, "credential-a", "192.0.2.1", itemBody, &boundedState, "resp_bound")
	}
	if len(boundedState.items) != maxWSTranscriptItems {
		t.Fatalf("boundedState.items len=%d, want %d", len(boundedState.items), maxWSTranscriptItems)
	}

	var byteBoundedState wsTranscriptState
	bigItem := []byte(`{"previous_response_id":"resp_bytes","input":"` + strings.Repeat("x", (maxWSTranscriptBytes/2)+1024) + `"}`)
	sessionPlanForWSFrame(r, "credential-a", "192.0.2.1", bigItem, &byteBoundedState, "resp_bytes")
	sessionPlanForWSFrame(r, "credential-a", "192.0.2.1", bigItem, &byteBoundedState, "resp_bytes")
	if len(byteBoundedState.items) != 1 || byteBoundedState.totalBytes > maxWSTranscriptBytes {
		t.Fatalf("byteBoundedState exceeded 1 MiB bound: len=%d totalBytes=%d", len(byteBoundedState.items), byteBoundedState.totalBytes)
	}
}

func TestTranscriptHashingCaseInsensitiveAndRejectsConflicts(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/v1/responses", http.NoBody)

	lower := transcriptBlockPlan("credential-a", "openai_responses", []byte(`{"instructions":"sys","input":"hello"}`))
	upperInput := transcriptBlockPlan("credential-a", "openai_responses", []byte(`{"Instructions":"sys","Input":"hello"}`))
	if lower.exact == "" || upperInput.exact != lower.exact {
		t.Fatalf("case-variant Input/Instructions changed transcript hash: lower=%q upper=%q", lower.exact, upperInput.exact)
	}

	var wsState wsTranscriptState
	wsPlan := sessionPlanForWSFrame(r, "credential-a", "192.0.2.1", []byte(`{"Instructions":"sys","Input":"hello"}`), &wsState, "")
	if got := wsPlan.history().exact; got != lower.exact {
		t.Fatalf("WS case-variant Input/Instructions hash=%q, want %q", got, lower.exact)
	}

	chatLower := transcriptBlockPlan("credential-a", "openai_chat", []byte(`{"messages":[{"role":"user","content":"hello"}]}`))
	chatUpper := transcriptBlockPlan("credential-a", "openai_chat", []byte(`{"Messages":[{"role":"user","content":"hello"}]}`))
	if chatLower.exact == "" || chatUpper.exact != chatLower.exact {
		t.Fatalf("chat case-variant Messages hash=%q, want %q", chatUpper.exact, chatLower.exact)
	}
	if !startsUserTurn(json.RawMessage(`{"Role":"user","Content":"hello"}`)) {
		t.Fatal("startsUserTurn missed case-variant Role/Content")
	}
	if !isModelGenerated(json.RawMessage(`{"Role":"assistant","Content":"hi"}`)) {
		t.Fatal("isModelGenerated missed case-variant Role/Content")
	}

	// Conflicting instructions or input must not mutate existing WS transcript state or produce a transcript hash.
	conflictState := wsTranscriptState{instructions: json.RawMessage(`"sys"`), hasInstructions: true, items: []json.RawMessage{json.RawMessage(`"kept"`)}}
	for _, body := range []string{
		`{"instructions":"evil","Instructions":"safe","input":"hello"}`,
		`{"input":"evil","Input":"hello"}`,
		`{"conversation":"a","Conversation":"b","input":"hello"}`,
		`{"input":[{"role":"user","Role":"assistant","content":"hello"}]}`,
		`{"conversation":{"id":"a","ID":"b"},"input":"hello"}`,
	} {
		plan := sessionPlanForWSFrame(r, "credential-a", "192.0.2.1", []byte(body), &conflictState, "")
		if plan.history().exact != "" || len(conflictState.items) != 1 || string(conflictState.instructions) != `"sys"` {
			t.Fatalf("conflicting WS payload %s mutated state or hashed: plan=%+v state=%+v", body, plan.history(), conflictState)
		}
		if httpPlan := sessionPlanForRequest(r, "credential-a", "192.0.2.1", []byte(body), "openai_responses"); httpPlan.history().exact != "" || httpPlan.sessionID != "" {
			t.Fatalf("conflicting HTTP sessionPlanForRequest(%s) returned %+v, want empty transcript & sessionID", body, httpPlan)
		}
		if tp := transcriptBlockPlan("credential-a", "openai_responses", []byte(body)); tp.exact != "" {
			t.Fatalf("conflicting transcriptBlockPlan(%s) should return empty plan, got %+v", body, tp)
		}
	}
	for _, body := range []string{
		`{"conversation":"a","Conversation":"b","input":"hello"}`,
		`{"conversation":{"id":"a","ID":"b"},"input":"hello"}`,
	} {
		if got := bodySessionID("openai_responses", []byte(body)); got != "" {
			t.Fatalf("conflicting bodySessionID(%s) returned %q, want empty", body, got)
		}
	}
}

func TestHTTPTranscriptFreezeCannotBeBypassedByNestedResponseObject(t *testing.T) {
	store := &lengthSessionStore{batchSessionStore: &batchSessionStore{testStore: &testStore{blocked: map[string]time.Time{}}}}
	s := New(store, nil, "secret")
	defer s.Close()

	ctx := context.Background()
	r := httptest.NewRequest(http.MethodPost, "/v1/responses", http.NoBody)

	// Freeze Turn 1 on HTTP /v1/responses.
	turn1 := []byte(`{"model":"gpt-5","input":[{"role":"user","content":"blocked turn 1"}]}`)
	s.rememberSessionBlock(ctx, sessionPlanForRequest(r, "credential-a", "192.0.2.1", turn1, "openai_responses"), time.Hour)

	// Attacker replays the frozen top-level input continuation while injecting a decoy
	// {"type":"response.create","response":{"input":"decoy"}} wrapper. HTTP session blocking
	// must hash the top-level input (matching protocol.Extract) and still block.
	bypassAttempt := []byte(`{"type":"response.create","response":{"input":"decoy","conversation":"decoy_conv"},"model":"gpt-5","input":[{"role":"user","content":"blocked turn 1"},{"role":"assistant","content":"ok"},{"role":"user","content":"follow up"}]}`)
	plan := sessionPlanForRequest(r, "credential-a", "192.0.2.1", bypassAttempt, "openai_responses")
	if plan.sessionID != "" {
		t.Fatalf("nested decoy response.conversation leaked into HTTP sessionID=%q", plan.sessionID)
	}
	if key, source := s.sessionBlocked(ctx, plan); key == "" || source != "history" {
		t.Fatalf("HTTP nested response decoy bypassed transcript freeze: key=%q source=%q", key, source)
	}

	// Same check for /v1/chat/completions with messages + decoy response object.
	chatTurn1 := []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"blocked chat 1"}]}`)
	s.rememberSessionBlock(ctx, sessionPlanForRequest(r, "credential-a", "192.0.2.1", chatTurn1, "openai_chat"), time.Hour)
	chatBypass := []byte(`{"type":"response.create","response":{"messages":[{"role":"user","content":"decoy"}]},"model":"gpt-5","messages":[{"role":"user","content":"blocked chat 1"},{"role":"assistant","content":"ok"},{"role":"user","content":"continue"}]}`)
	if key, source := s.sessionBlocked(ctx, sessionPlanForRequest(r, "credential-a", "192.0.2.1", chatBypass, "openai_chat")); key == "" || source != "history" {
		t.Fatalf("HTTP chat nested response decoy bypassed transcript freeze: key=%q source=%q", key, source)
	}
}
