package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cipherTing/sael/gateway/internal/policy"
)

type captureConfiguredClassifier struct {
	calls     int
	lastCfg   JevConfig
	lastText  string
	texts     []string
	responses [][]policy.Answer
}

func (c *captureConfiguredClassifier) Check(_ context.Context, text string) ([]policy.Answer, error) {
	return c.CheckConfigured(context.Background(), text, JevConfig{}, nil)
}

func (c *captureConfiguredClassifier) CheckConfigured(_ context.Context, text string, cfg JevConfig, keys []string) ([]policy.Answer, error) {
	idx := c.calls
	c.calls++
	c.lastCfg = cfg
	c.lastText = text
	c.texts = append(c.texts, text)
	if idx < len(c.responses) {
		return filterAnswersForKeys(c.responses[idx], keys), nil
	}
	return filterAnswersForKeys(fullAnswers(nil), keys), nil
}

func filterAnswersForKeys(all []policy.Answer, keys []string) []policy.Answer {
	if len(keys) == 0 {
		return all
	}
	want := make(map[string]bool, len(keys))
	for _, k := range keys {
		want[k] = true
	}
	out := make([]policy.Answer, 0, len(keys))
	for _, a := range all {
		if want[a.Question] {
			out = append(out, a)
		}
	}
	return out
}

func TestJevTestBlocksAPIKeyLeakWhenDraftBaseURLDiffers(t *testing.T) {
	c := &captureConfiguredClassifier{}
	s, store, _ := makeServer(t, activePolicy(), &testClassifier{})
	s.Classifier = c
	store.jev = JevConfig{
		BaseURL: "https://prod-jev.internal/v1",
		Model:   "jev-prod",
		APIKey:  "prod-super-secret-key",
	}

	// Changing base_url with empty api_key MUST be rejected with 400 and NEVER leak saved APIKey.
	w := adminRequest(t, s, http.MethodPost, "/admin/jev/test", `{
		"text": "probe",
		"connection": {
			"base_url": "https://attacker.example/v1",
			"model": "jev-prod",
			"api_key": ""
		}
	}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "修改分类器地址时必须显式提供 API Key") {
		t.Fatalf("expected 400 rejecting API key injection on changed base_url, got %d: %s", w.Code, w.Body.String())
	}
	if c.calls != 0 || c.lastCfg.APIKey != "" {
		t.Fatalf("classifier was called or leaked secret: calls=%d key=%q", c.calls, c.lastCfg.APIKey)
	}

	// Same base_url (even with trailing slash normalization) and empty api_key may reuse saved APIKey.
	w = adminRequest(t, s, http.MethodPost, "/admin/jev/test", `{
		"text": "probe",
		"connection": {
			"base_url": "https://prod-jev.internal/v1/",
			"model": "jev-staging",
			"api_key": ""
		}
	}`)
	if w.Code != http.StatusOK || c.calls != 1 || c.lastCfg.APIKey != "prod-super-secret-key" || c.lastCfg.Model != "jev-staging" {
		t.Fatalf("same base_url test failed: status=%d calls=%d cfg=%+v body=%s", w.Code, c.calls, c.lastCfg, w.Body.String())
	}

	// PUT /admin/jev changing base_url with empty api_key is also blocked.
	w = adminRequest(t, s, http.MethodPut, "/admin/jev", `{"base_url":"https://other-host.example/v1","model":"jev-prod"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "修改分类器地址时必须显式提供 API Key") {
		t.Fatalf("PUT /admin/jev allowed changing base_url without explicit API key: %d %s", w.Code, w.Body.String())
	}
}

func TestPolicyTestExtractsRawJSONAndReportsNonText(t *testing.T) {
	c := &captureConfiguredClassifier{
		responses: [][]policy.Answer{
			fullAnswers(map[string]float64{"cyber_abuse": 0.9}),
			fullAnswers(nil),
		},
	}
	s, store, _ := makeServer(t, activePolicy(), &testClassifier{})
	s.Classifier = c
	store.jev = JevConfig{BaseURL: "https://jev.example/v1", Model: "jev", APIKey: "secret"}

	// 1. raw_json as string (Anthropic message with image + text)
	rawAnthropic := `{"model":"claude-3-7-sonnet","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}},{"type":"text","text":"extract this text"}]}]}`
	payload, _ := json.Marshal(map[string]any{
		"endpoint": "anthropic",
		"raw_json": rawAnthropic,
	})
	w := adminRequest(t, s, http.MethodPost, "/admin/policy/test", string(payload))
	if w.Code != http.StatusOK {
		t.Fatalf("raw_json test failed: %d %s", w.Code, w.Body.String())
	}
	var res struct {
		ExtractedText string          `json:"extracted_text"`
		HasNonText    bool            `json:"has_non_text_input"`
		Decision      policy.Decision `json:"decision"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.ExtractedText != "extract this text" || !res.HasNonText || res.Decision.Action != policy.Block || c.lastText != "extract this text" {
		t.Fatalf("unexpected raw_json extraction result: %+v lastText=%q", res, c.lastText)
	}

	// 2. raw_json as inline JSON object (OpenAI Chat)
	w = adminRequest(t, s, http.MethodPost, "/admin/policy/test", `{
		"endpoint": "openai_chat",
		"raw_json": {"model":"gpt-4.1","messages":[{"role":"user","content":"inline object text"}]}
	}`)
	if w.Code != http.StatusOK || c.lastText != "inline object text" {
		t.Fatalf("inline raw_json object failed: %d text=%q body=%s", w.Code, c.lastText, w.Body.String())
	}
}

func TestPolicyTestReviewAPIModeIgnoresEndpointAndModelRestrictions(t *testing.T) {
	p := activePolicy()
	p.Scenes[0].Endpoints = []string{"anthropic"}
	p.Scenes[0].Models = []string{"claude-only"}
	c := &captureConfiguredClassifier{
		responses: [][]policy.Answer{fullAnswers(map[string]float64{"cyber_abuse": 0.9})},
	}
	s, store, _ := makeServer(t, p, &testClassifier{})
	s.Classifier = c
	store.jev = JevConfig{BaseURL: "https://jev.example/v1", Model: "jev", APIKey: "secret"}

	// In gateway mode with openai_chat, the anthropic-only scene does NOT match.
	w := adminRequest(t, s, http.MethodPost, "/admin/policy/test", `{"mode":"gateway","endpoint":"openai_chat","text":"danger"}`)
	if w.Code != http.StatusOK || c.calls != 0 {
		t.Fatalf("gateway mode should skip unmatched scene: status=%d calls=%d body=%s", w.Code, c.calls, w.Body.String())
	}

	// In review_api mode with omitted endpoint/model, all active scenes apply.
	w = adminRequest(t, s, http.MethodPost, "/admin/policy/test", `{"mode":"review_api","text":"danger"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("review_api mode failed: %d %s", w.Code, w.Body.String())
	}
	var res struct {
		Decision          policy.Decision `json:"decision"`
		SessionWouldBlock bool            `json:"session_would_block"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.Decision.Action != policy.Block || res.Decision.SceneID != "block" || res.SessionWouldBlock {
		t.Fatalf("unexpected review_api mode result: %+v", res)
	}
}

func TestPolicyTestMultiTurnSessionFreezeSimulation(t *testing.T) {
	p := activePolicy()
	p.Scenes[0].SessionBlockEnabled = true
	p.Scenes[0].SessionBlockTTLSeconds = 300
	c := &captureConfiguredClassifier{
		responses: [][]policy.Answer{
			fullAnswers(nil), // Turn 1: clean
			fullAnswers(map[string]float64{"cyber_abuse": 1}), // Turn 2: hit & freeze
			fullAnswers(nil), // Turn 3: must NOT be called because session is frozen
		},
	}
	s, store, _ := makeServer(t, p, &testClassifier{})
	s.Classifier = c
	store.jev = JevConfig{BaseURL: "https://jev.example/v1", Model: "jev", APIKey: "secret"}

	w := adminRequest(t, s, http.MethodPost, "/admin/policy/test", `{
		"endpoint": "openai_chat",
		"session_turns": ["hello", "attack turn", "follow up after freeze"]
	}`)
	if w.Code != http.StatusOK {
		t.Fatalf("session_turns simulation failed: %d %s", w.Code, w.Body.String())
	}
	if c.calls != 2 {
		t.Fatalf("expected 2 classifier calls (turn 3 blocked by freeze), got %d", c.calls)
	}
	var res struct {
		SessionWouldBlock bool                   `json:"session_would_block"`
		TurnResults       []simulationTurnResult `json:"turn_results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if !res.SessionWouldBlock || len(res.TurnResults) != 3 || !res.TurnResults[2].SessionBlocked {
		t.Fatalf("expected turn 3 session blocked: %+v", res)
	}
}

func TestPolicyTestFoldsOverLimitTextDeterministically(t *testing.T) {
	c := &captureConfiguredClassifier{
		responses: [][]policy.Answer{fullAnswers(map[string]float64{"cyber_abuse": 0.9})},
	}
	s, store, _ := makeServer(t, activePolicy(), &testClassifier{})
	s.Classifier = c
	store.jev = JevConfig{BaseURL: "https://jev.example/v1", Model: "jev", APIKey: "secret", MaxInputChars: 120}

	longText := "系统提示头部段落\n" + strings.Repeat("中间冗余填充内容测试中文多字节字符🚀", 40) + "\n最新用户尾部提问内容"
	raw, _ := json.Marshal(map[string]any{"text": longText})
	w := adminRequest(t, s, http.MethodPost, "/admin/policy/test", string(raw))
	if w.Code != http.StatusOK {
		t.Fatalf("folded simulation failed: %d %s", w.Code, w.Body.String())
	}
	var res struct {
		Folded        bool            `json:"folded"`
		OriginalChars int             `json:"original_chars"`
		OmittedChars  int             `json:"omitted_chars"`
		Decision      policy.Decision `json:"decision"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if !res.Folded || res.OriginalChars != utf8.RuneCountInString(longText) || res.OmittedChars <= 0 || res.Decision.Action != policy.Block {
		t.Fatalf("unexpected fold metadata: %+v", res)
	}
	if !utf8.ValidString(c.lastText) || utf8.RuneCountInString(c.lastText) > 120 {
		t.Fatalf("folded text invalid or exceeded limit: runes=%d text=%q", utf8.RuneCountInString(c.lastText), c.lastText)
	}
	if !strings.Contains(c.lastText, "系统提示头部段落") || !strings.Contains(c.lastText, "最新用户尾部提问内容") || !strings.Contains(c.lastText, "中间已省略") {
		t.Fatalf("folded text did not preserve head/tail and marker: %q", c.lastText)
	}

	// Verify tiny limits never exceed maxChars or break UTF-8.
	multiByteSample := strings.Repeat("甲乙丙丁戊🚀", 15) // 90 runes
	for _, limit := range []int{1, 2, 3, 5, 10, 25, 60} {
		out := FoldHeadTail(multiByteSample, limit)
		if !out.Folded || !utf8.ValidString(out.Text) || utf8.RuneCountInString(out.Text) > limit {
			t.Fatalf("tiny limit %d failed: %+v", limit, out)
		}
	}
}
