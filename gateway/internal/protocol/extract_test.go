package protocol

import (
	"bytes"
	"errors"
	"mime/multipart"
	"net/textproto"
	"testing"
)

func TestExtractCurrentUserText(t *testing.T) {
	tests := []struct {
		name, path, body, text, protocol, model string
		stream, nonText                         bool
	}{
		{"chat string", "/v1/chat/completions", `{"model":"gpt-4.1","stream":true,"messages":[{"role":"user","content":"old"},{"role":"assistant","content":"reply"},{"role":"user","content":"new"}]}`, "new", "openai_chat", "gpt-4.1", true, false},
		{"chat mixed", "/v1/chat/completions", `{"model":"gpt-4.1","messages":[{"role":"user","content":[{"type":"text","text":"look"},{"type":"image_url","image_url":{"url":"https://example.test/a"}}]}]}`, "look", "openai_chat", "gpt-4.1", false, true},
		{"chat history only", "/v1/chat/completions", `{"messages":[{"role":"user","content":"old"},{"role":"assistant","content":"reply"}]}`, "", "openai_chat", "", false, false},
		{"responses string", "/v1/responses", `{"model":"gpt-4.1","input":"now"}`, "now", "openai_responses", "gpt-4.1", false, false},
		{"responses array", "/v1/responses", `{"input":[{"role":"user","content":[{"type":"input_text","text":"old"}]},{"role":"user","content":[{"type":"input_text","text":"new"},{"type":"input_image","image_url":"https://example.test/a"}]}]}`, "new", "openai_responses", "", false, true},
		{"responses typed input item", "/v1/responses", `{"input":[{"type":"input_text","text":"now"}]}`, "now", "openai_responses", "", false, false},
		{"responses typed input object", "/v1/responses", `{"input":{"type":"input_text","text":"now"}}`, "now", "openai_responses", "", false, false},
		{"responses message item without role", "/v1/responses", `{"input":[{"type":"message","content":[{"type":"input_text","text":"now"}]}]}`, "now", "openai_responses", "", false, false},
		{"responses tool only", "/v1/responses", `{"input":[{"role":"user","content":"old"},{"type":"function_call_output","output":"result"}]}`, "", "openai_responses", "", false, false},
		{"anthropic", "/v1/messages", `{"model":"claude-test","messages":[{"role":"user","content":"old"},{"role":"assistant","content":"reply"},{"role":"user","content":[{"type":"text","text":"now"},{"type":"tool_result","content":"ignore"}]}]}`, "now", "anthropic", "claude-test", false, true},
		{"anthropic trailing system", "/v1/messages", `{"model":"claude-test","messages":[{"role":"user","content":"now"},{"role":"system","content":"context"}]}`, "now", "anthropic", "claude-test", false, false},
		{"anthropic multiple trailing system", "/v1/messages", `{"messages":[{"role":"user","content":"now"},{"role":"system","content":"one"},{"role":"system","content":"two"}]}`, "now", "anthropic", "", false, false},
		{"anthropic assistant then system", "/v1/messages", `{"messages":[{"role":"user","content":"old"},{"role":"assistant","content":"reply"},{"role":"system","content":"context"}]}`, "", "anthropic", "", false, false},
		{"gemini", "/v1beta/models/gemini-test:streamGenerateContent", `{"contents":[{"role":"user","parts":[{"text":"old"}]},{"role":"model","parts":[{"text":"reply"}]},{"role":"user","parts":[{"text":"now"},{"inlineData":{"mimeType":"image/png","data":"abc"}}]}]}`, "now", "gemini", "gemini-test", true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Extract(tt.path, []byte(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			if got.Text != tt.text || got.Protocol != tt.protocol || got.Model != tt.model || got.Stream != tt.stream || got.HasNonText != tt.nonText {
				t.Fatalf("got %+v, want text=%q protocol=%q model=%q stream=%v nonText=%v", got, tt.text, tt.protocol, tt.model, tt.stream, tt.nonText)
			}
		})
	}
}

func TestExtractRejectsInvalidJSON(t *testing.T) {
	if _, err := Extract("/v1/chat/completions", []byte(`{"messages":`)); err == nil {
		t.Fatal("expected malformed JSON error")
	}
}

func TestExtractRejectsUnsupportedPath(t *testing.T) {
	if _, err := Extract("/other", []byte(`{}`)); err == nil {
		t.Fatal("expected unsupported path error")
	}
}

func TestImageGenerationPromptIsMonitored(t *testing.T) {
	got, err := ExtractWithContentType("/v1/images/generations", "application/json", []byte(`{"model":"gpt-image-1","prompt":"draw a quiet lake"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got.Protocol != "openai_images_generations" || got.Model != "gpt-image-1" || got.Text != "draw a quiet lake" || got.HasNonText {
		t.Fatalf("unexpected image generation request: %+v", got)
	}
}

func TestJSONImageEditReviewsPromptOnly(t *testing.T) {
	got, err := ExtractWithContentType("/v1/images/edits", "application/json", []byte(`{"model":"image-test","prompt":"add a tree","images":[{"image_url":"data:image/png;base64,private"}],"mask":"private"}`))
	if err != nil || got.Text != "add a tree" || !got.HasNonText || got.Model != "image-test" {
		t.Fatalf("missed edit prompt: %+v %v", got, err)
	}
}

func TestImageEditExtractsPromptAndIgnoresFiles(t *testing.T) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	_ = writer.WriteField("model", "gpt-image-1")
	_ = writer.WriteField("prompt", "add a sailboat")
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", `form-data; name="image"; filename="secret.png"`)
	header.Set("Content-Type", "image/png")
	part, err := writer.CreatePart(header)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write([]byte("image-bytes-must-not-be-sent-to-jev"))
	_ = writer.Close()

	got, err := ExtractWithContentType("/v1/images/edits", writer.FormDataContentType(), body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if got.Protocol != "openai_images_edits" || got.Model != "gpt-image-1" || got.Text != "add a sailboat" || !got.HasNonText {
		t.Fatalf("unexpected image edit request: %+v", got)
	}
}

func TestImageVariationIsMonitoredButHasNoPrompt(t *testing.T) {
	got, err := ExtractWithContentType("/v1/images/variations", "multipart/form-data; boundary=missing", []byte{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Protocol != "openai_images_variations" || got.Text != "" || !got.HasNonText {
		t.Fatalf("unexpected image variation request: %+v", got)
	}
}

func TestNonMonitoredEndpointIsNotInCatalog(t *testing.T) {
	if Monitored("openai_embeddings") || Supported("/v1/embeddings") {
		t.Fatal("unmonitored endpoint must remain transparent")
	}
}

func TestEndpointParametersKeepOnlySelectedRequestOptions(t *testing.T) {
	for _, tc := range []struct {
		path, body string
		check      func(Parameters) bool
	}{
		{"/v1/chat/completions", `{"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high","max_completion_tokens":200,"temperature":0,"tools":[{},{}],"response_format":{"type":"json_schema","schema":{"secret":"ignored"}}}`, func(p Parameters) bool {
			return p.ReasoningEffort == "high" && p.MaxCompletionTokens != nil && *p.MaxCompletionTokens == 200 && p.Temperature != nil && *p.Temperature == 0 && p.ToolCount == 2 && p.ResponseFormat == "json_schema"
		}},
		{"/v1/messages", `{"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"enabled","budget_tokens":4096},"output_config":{"effort":"max"},"max_tokens":8192}`, func(p Parameters) bool {
			return p.ThinkingType == "enabled" && p.ThinkingBudget != nil && *p.ThinkingBudget == 4096 && p.ReasoningEffort == "max"
		}},
		{"/v1/responses", `{"input":"hi","conversation":{"id":"conv_123"},"max_output_tokens":"invalid"}`, func(p Parameters) bool { return p.ConversationID == "conv_123" && p.MaxOutputTokens == nil }},
	} {
		t.Run(tc.path, func(t *testing.T) {
			got, err := Extract(tc.path, []byte(tc.body))
			if err != nil || !tc.check(got.Parameters) {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
}

func TestResponsesIgnoresOutputTextWithoutRole(t *testing.T) {
	for _, body := range []string{
		`{"input":[{"type":"output_text","text":"model reply"}]}`,
		`{"input":[{"role":"user","content":[{"type":"output_text","text":"leaked"}]}]}`,
		`{"input":{"type":"output_text","text":"bare output"}}`,
	} {
		got, err := Extract("/v1/responses", []byte(body))
		if err != nil || got.Text != "" {
			t.Fatalf("body=%s extracted %q err=%v, want empty text", body, got.Text, err)
		}
	}
}

func TestExtractModelRejectsConflictingModelKeys(t *testing.T) {
	for _, body := range []string{
		`{"model":"gpt-5","model":"safe-model","input":"hi"}`,
		`{"Model":"gpt-5","model":"safe-model","input":"hi"}`,
		`{"model":"same","model":"same","input":"hi"}`,
	} {
		if _, err := ExtractModel("/v1/responses", "application/json", []byte(body)); !errors.Is(err, ErrConflictingModel) {
			t.Fatalf("body=%s err=%v, want ErrConflictingModel", body, err)
		}
	}
	if got, err := ExtractModel("/v1/responses", "application/json", []byte(`{"model":"gpt-5","input":[{"model":"nested"}]}`)); err != nil || got != "gpt-5" {
		t.Fatalf("nested model key should be ignored: got=%q err=%v", got, err)
	}
}

func TestRoleNormalizationAndContentTypes(t *testing.T) {
	cases := []struct {
		name, path, body, want string
	}{
		{"chat uppercase role", "/v1/chat/completions", `{"messages":[{"role":" USER ","content":"hi"}]}`, "hi"},
		{"chat input_text part", "/v1/chat/completions", `{"messages":[{"role":"user","content":[{"type":"input_text","text":"hi"},{"type":"","text":"there"}]}]}`, "hi\nthere"},
		{"anthropic input_text part", "/v1/messages", `{"messages":[{"role":"user","content":[{"type":"input_text","text":"hi"}]}]}`, "hi"},
		{"gemini omitted role", "/v1beta/models/gemini-2.5-pro:generateContent", `{"contents":[{"parts":[{"text":"hi"}]}]}`, "hi"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Extract(tc.path, []byte(tc.body))
			if err != nil || got.Text != tc.want {
				t.Fatalf("got=%q err=%v, want %q", got.Text, err, tc.want)
			}
		})
	}
}

func TestAnthropicSessionIDExtractsJSONAndSuffixFormats(t *testing.T) {
	if got := AnthropicSessionID([]byte(`{"user_id":"{\"session_id\":\" sess-1 \"}"}`)); got != "sess-1" {
		t.Fatalf("json user_id=%q", got)
	}
	if got := AnthropicSessionID([]byte(`{"user_id":"user_123_session_11111111-2222-3333-4444-555555555555"}`)); got != "11111111-2222-3333-4444-555555555555" {
		t.Fatalf("suffix user_id=%q", got)
	}
}

func TestExtractRejectsConflictingTopLevelKeys(t *testing.T) {
	cases := []struct {
		name      string
		path      string
		body      string
		wantField string
		wantModel bool
	}{
		{"responses_case_conflict_input", "/v1/responses", `{"model":"gpt-5","input":"evil","Input":"hello"}`, "input", false},
		{"responses_duplicate_input", "/v1/responses", `{"model":"gpt-5","input":"evil","input":"hello"}`, "input", false},
		{"responses_duplicate_model", "/v1/responses", `{"model":"gpt-5","Model":"safe","input":"hello"}`, "model", true},
		{"responses_duplicate_instructions", "/v1/responses", `{"model":"gpt-5","instructions":"a","Instructions":"b","input":"hello"}`, "instructions", false},
		{"responses_duplicate_previous_response_id", "/v1/responses", `{"model":"gpt-5","previous_response_id":"r1","Previous_Response_Id":"r2","input":"hello"}`, "previous_response_id", false},
		{"responses_duplicate_conversation", "/v1/responses", `{"model":"gpt-5","conversation":"c1","Conversation":"c2","input":"hello"}`, "conversation", false},
		{"responses_duplicate_conversation_id", "/v1/responses", `{"model":"gpt-5","conversation_id":"c1","Conversation_Id":"c2","input":"hello"}`, "conversation_id", false},
		{"responses_duplicate_prompt_cache_key", "/v1/responses", `{"model":"gpt-5","prompt_cache_key":"k1","Prompt_Cache_Key":"k2","input":"hello"}`, "prompt_cache_key", false},
		{"chat_duplicate_messages", "/v1/chat/completions", `{"model":"gpt-5","messages":[{"role":"user","content":"evil"}],"Messages":[{"role":"user","content":"safe"}]}`, "messages", false},
		{"anthropic_duplicate_metadata", "/v1/messages", `{"model":"claude","metadata":{"user_id":"a"},"Metadata":{"user_id":"b"},"messages":[{"role":"user","content":"hi"}]}`, "metadata", false},
		{"images_duplicate_prompt", "/v1/images/generations", `{"model":"gpt-image-1","prompt":"evil","Prompt":"safe"}`, "prompt", false},
		{"gemini_duplicate_contents", "/v1beta/models/gemini-2.5-pro:generateContent", `{"contents":[{"role":"user","parts":[{"text":"evil"}]}],"Contents":[{"role":"user","parts":[{"text":"safe"}]}]}`, "contents", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Extract(tc.path, []byte(tc.body))
			if !errors.Is(err, ErrConflictingField) {
				t.Fatalf("Extract err=%v, want ErrConflictingField", err)
			}
			if errors.Is(err, ErrConflictingModel) != tc.wantModel {
				t.Fatalf("errors.Is(ErrConflictingModel)=%v, want %v (err=%v)", errors.Is(err, ErrConflictingModel), tc.wantModel, err)
			}
		})
	}

	// Single-pass ConflictingTopLevelKeys ignores nested conflicts and matches non-conflicting case variants.
	if conflict, err := ConflictingTopLevelKeys([]byte(`{"model":"gpt-5","Input":"hello","nested":{"input":"a","Input":"b"}}`), guardedTopLevelKeys...); err != nil || conflict != "" {
		t.Fatalf("nested conflict leaked: conflict=%q err=%v", conflict, err)
	}
	got, err := Extract("/v1/responses", []byte(`{"model":"gpt-5","Previous_Response_Id":"resp_1","Input":"hello"}`))
	if err != nil || got.Text != "hello" || got.Parameters.PreviousResponseID != "resp_1" {
		t.Fatalf("case-variant single-key extraction failed: got=%+v err=%v", got, err)
	}
}

func TestMultipartRejectsDuplicateModelParts(t *testing.T) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	_ = writer.WriteField("model", "gpt-image-1")
	_ = writer.WriteField("model", "safe-model")
	_ = writer.WriteField("prompt", "draw a lake")
	_ = writer.Close()

	if _, err := ExtractModel("/v1/images/edits", writer.FormDataContentType(), body.Bytes()); !errors.Is(err, ErrConflictingModel) {
		t.Fatalf("ExtractModel duplicate multipart model err=%v, want ErrConflictingModel", err)
	}
	if _, err := ExtractWithContentType("/v1/images/edits", writer.FormDataContentType(), body.Bytes()); !errors.Is(err, ErrConflictingModel) || !errors.Is(err, ErrConflictingField) {
		t.Fatalf("ExtractWithContentType duplicate multipart model err=%v, want ErrConflictingModel & ErrConflictingField", err)
	}
}

func TestJSONScannerEdgeCasesAndUnicodeConflicts(t *testing.T) {
	// Escaped and Unicode SimpleFold key conflicts must be caught identically to encoding/json.
	conflictCases := []struct {
		name      string
		path      string
		body      string
		wantModel bool
	}{
		{"unicode_escape_model", "/v1/responses", `{"model":"gpt-5","\u006dodel":"safe","input":"hi"}`, true},
		{"unicode_escape_uppercase_input", "/v1/responses", `{"model":"gpt-5","input":"evil","\u0049nput":"safe"}`, false},
		{"unicode_kelvin_prompt_cache_key", "/v1/responses", `{"model":"gpt-5","prompt_cache_key":"a","prompt_cache_\u212aey":"b","input":"hi"}`, false},
		{"unicode_long_s_messages", "/v1/chat/completions", `{"model":"gpt-5","messages":[{"role":"user","content":"a"}],"me\u017fsages":[{"role":"user","content":"b"}]}`, false},
	}
	for _, tc := range conflictCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Extract(tc.path, []byte(tc.body))
			if !errors.Is(err, ErrConflictingField) {
				t.Fatalf("Extract(%s) err=%v, want ErrConflictingField", tc.body, err)
			}
			if errors.Is(err, ErrConflictingModel) != tc.wantModel {
				t.Fatalf("errors.Is(ErrConflictingModel)=%v, want %v", errors.Is(err, ErrConflictingModel), tc.wantModel)
			}
		})
	}

	// Strict RFC 8259 syntax rejection (trailing garbage, trailing comma, bad numbers, control chars, non-object).
	invalidBodies := []string{
		``,
		`   `,
		`{"model":"gpt-5"} trailing`,
		`{"model":"gpt-5",}`,
		`{"model":"gpt-5","arr":[1,2,]}`,
		`{"model":"gpt-5","num":01}`,
		`{"model":"gpt-5","num":1.}`,
		`{"model":"gpt-5","num":1e}`,
		"{\"model\":\"gpt-5\",\"bad\":\"line\nbreak\"}",
		`{"model":"gpt-5","bad":"\x20"}`,
		`{"model":"gpt-5","bad":"\u123"}`,
		`{"model":"gpt-5","nested":{"a":[1,2}`,
		`["not","an","object"]`,
		`"just a string"`,
		`{"model":123,"input":"hi"}`,
		`{"model":"gpt-5","stream":"yes","input":"hi"}`,
	}
	for _, raw := range invalidBodies {
		if _, err := Extract("/v1/responses", []byte(raw)); err == nil {
			t.Fatalf("Extract(%q) unexpectedly succeeded", raw)
		}
	}

	// Top-level JSON null matches encoding/json struct decoding semantics.
	if got, err := Extract("/v1/responses", []byte("null")); err != nil || got.Text != "" || got.Model != "" {
		t.Fatalf("Extract(null) got=%+v err=%v", got, err)
	}

	// Single-pass escaped string decoding and PeekTopLevelString.
	got, err := Extract("/v1/responses", []byte(`{"model":"gpt-5","input":"hello\n\"world\" \u4f60\u597d"}`))
	if err != nil || got.Text != "hello\n\"world\" 你好" {
		t.Fatalf("escaped input got=%q err=%v", got.Text, err)
	}
	if typ, ok := PeekTopLevelString([]byte(`{"sequence_number":1,"type":"response.output_text.delta","delta":"hi"}`), "type"); !ok || typ != "response.output_text.delta" {
		t.Fatalf("PeekTopLevelString got=%q ok=%v", typ, ok)
	}
	if typ, ok := PeekTopLevelString([]byte(`{"Type":"response.created","response":{"id":"r1"}}`), "type"); !ok || typ != "response.created" {
		t.Fatalf("PeekTopLevelString case-variant got=%q ok=%v", typ, ok)
	}
	if _, ok := PeekTopLevelString([]byte(`{"type":123}`), "type"); ok {
		t.Fatal("PeekTopLevelString accepted non-string type")
	}

	// Verify 0-alloc fast path on ConflictingTopLevelKeys and ParseJSONInto.
	sample := []byte(`{"model":"gpt-5","stream":true,"input":"hello world","temperature":0.7,"tools":[{"type":"function"}]}`)
	var parsed ParsedJSON
	if allocs := testing.AllocsPerRun(50, func() {
		if err := ParseJSONInto(sample, &parsed); err != nil {
			t.Fatal(err)
		}
	}); allocs != 0 {
		t.Fatalf("ParseJSONInto allocated %.1f times, want 0", allocs)
	}
	if allocs := testing.AllocsPerRun(50, func() {
		if conflict, err := ConflictingTopLevelKeys(sample, guardedTopLevelKeys...); err != nil || conflict != "" {
			t.Fatalf("conflict=%q err=%v", conflict, err)
		}
	}); allocs != 0 {
		t.Fatalf("ConflictingTopLevelKeys allocated %.1f times, want 0", allocs)
	}
}
