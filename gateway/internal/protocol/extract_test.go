package protocol

import (
	"bytes"
	"errors"
	"fmt"
	"mime/multipart"
	"net/textproto"
	"strings"
	"testing"
	"unicode"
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

func TestUTF8BOMStripping(t *testing.T) {
	bom := "\xef\xbb\xbf"

	// Valid BOM-prefixed payloads across all scanning entry points.
	body := []byte(bom + `{"model":"gpt-5","type":"response.created","input":"hello"}`)
	var parsed ParsedJSON
	if err := ParseJSONInto(body, &parsed); err != nil {
		t.Fatalf("ParseJSONInto with BOM failed: %v", err)
	}
	if !parsed.IsObject() || parsed.NestedConflict() != "" {
		t.Fatalf("unexpected ParsedJSON state: isObject=%v nested=%q", parsed.IsObject(), parsed.NestedConflict())
	}
	if model, err := ExtractModel("/v1/responses", "application/json", body); err != nil || model != "gpt-5" {
		t.Fatalf("ExtractModel with BOM got model=%q err=%v", model, err)
	}
	if req, err := Extract("/v1/responses", body); err != nil || req.Model != "gpt-5" || req.Text != "hello" {
		t.Fatalf("Extract with BOM got %+v err=%v", req, err)
	}
	if conflict, err := ConflictingTopLevelKeys(body, guardedTopLevelKeys...); err != nil || conflict != "" {
		t.Fatalf("ConflictingTopLevelKeys with BOM got conflict=%q err=%v", conflict, err)
	}
	if typ, ok := PeekTopLevelString(body, "type"); !ok || typ != "response.created" {
		t.Fatalf("PeekTopLevelString with BOM got typ=%q ok=%v", typ, ok)
	}
	if typ, ok := PeekTopLevelStringFold(body, "type", "response.created", "error"); !ok || typ != "response.created" {
		t.Fatalf("PeekTopLevelStringFold with BOM got typ=%q ok=%v", typ, ok)
	}

	// BOM + whitespace and BOM + null.
	if req, err := Extract("/v1/responses", []byte(bom+"  \n\t{\"model\":\"gpt-5\",\"input\":\"hi\"}")); err != nil || req.Text != "hi" {
		t.Fatalf("Extract BOM+ws got %+v err=%v", req, err)
	}
	if req, err := Extract("/v1/responses", []byte(bom+"null")); err != nil || req.Text != "" {
		t.Fatalf("Extract BOM+null got %+v err=%v", req, err)
	}

	// BOM + top-level and nested conflicts still caught.
	conflictModel := []byte(bom + `{"model":"gpt-5","Model":"safe","input":"hi"}`)
	if conflict, err := ConflictingTopLevelKeys(conflictModel, guardedTopLevelKeys...); err != nil || conflict != "model" {
		t.Fatalf("ConflictingTopLevelKeys BOM conflict got %q err=%v", conflict, err)
	}
	if _, err := ExtractModel("/v1/responses", "application/json", conflictModel); !errors.Is(err, ErrConflictingModel) {
		t.Fatalf("ExtractModel BOM conflict err=%v, want ErrConflictingModel", err)
	}
	conflictNested := []byte(bom + `{"model":"gpt-5","input":[{"role":"user","Role":"assistant","content":"hi"}]}`)
	if _, err := Extract("/v1/responses", conflictNested); !errors.Is(err, ErrConflictingField) {
		t.Fatalf("Extract BOM nested conflict err=%v, want ErrConflictingField", err)
	}

	// Double BOM, whitespace before BOM, truncated BOM, and BOM-only must be rejected.
	invalidBOMs := [][]byte{
		[]byte(bom + bom + `{"model":"gpt-5"}`),
		[]byte(" " + bom + `{"model":"gpt-5"}`),
		[]byte("\xef\xbb" + `{"model":"gpt-5"}`),
		[]byte(bom),
	}
	for _, raw := range invalidBOMs {
		if err := ParseJSONInto(raw, &parsed); err == nil {
			t.Fatalf("ParseJSONInto(%q) unexpectedly succeeded", raw)
		}
		if _, err := ExtractModel("/v1/responses", "application/json", raw); err == nil {
			t.Fatalf("ExtractModel(%q) unexpectedly succeeded", raw)
		}
		if _, ok := PeekTopLevelString(raw, "model"); ok {
			t.Fatalf("PeekTopLevelString(%q) unexpectedly succeeded", raw)
		}
		if _, ok := PeekTopLevelStringFold(raw, "model", "gpt-5"); ok {
			t.Fatalf("PeekTopLevelStringFold(%q) unexpectedly succeeded", raw)
		}
	}
	if _, err := ConflictingTopLevelKeys([]byte(bom+bom+`{"model":"gpt-5"}`), "model"); err == nil {
		t.Fatal("ConflictingTopLevelKeys accepted double BOM")
	}
}

func TestNestedKeyConflictDetection(t *testing.T) {
	cases := []struct {
		name     string
		path     string
		body     string
		wantPath string
	}{
		{
			name:     "responses_input_role_case_variant",
			path:     "/v1/responses",
			body:     `{"model":"gpt-5","input":[{"role":"user","Role":"assistant","content":"hi"}]}`,
			wantPath: "input[0].role",
		},
		{
			name:     "responses_input_text_exact_dup",
			path:     "/v1/responses",
			body:     `{"model":"gpt-5","input":[{"type":"input_text","text":"safe","text":"evil"}]}`,
			wantPath: "input[0].text",
		},
		{
			name:     "responses_input_nested_content_text",
			path:     "/v1/responses",
			body:     `{"model":"gpt-5","input":[{"role":"user","content":[{"type":"input_text","text":"safe","Text":"evil"}]}]}`,
			wantPath: "input[0].content[0].text",
		},
		{
			name:     "chat_messages_role_case_variant",
			path:     "/v1/chat/completions",
			body:     `{"model":"gpt-5","messages":[{"role":"user","Role":"system","content":"hi"}]}`,
			wantPath: "messages[0].role",
		},
		{
			name:     "chat_messages_second_item_text",
			path:     "/v1/chat/completions",
			body:     `{"model":"gpt-5","messages":[{"role":"user","content":"ok"},{"text":"a","Text":"b"}]}`,
			wantPath: "messages[1].text",
		},
		{
			name:     "anthropic_metadata_user_id",
			path:     "/v1/messages",
			body:     `{"model":"claude-3","metadata":{"user_id":"a","User_Id":"b"},"messages":[{"role":"user","content":"hi"}]}`,
			wantPath: "metadata.user_id",
		},
		{
			name:     "responses_conversation_id",
			path:     "/v1/responses",
			body:     `{"model":"gpt-5","conversation":{"id":"c1","ID":"c2"},"input":"hi"}`,
			wantPath: "conversation.id",
		},
		{
			name:     "ws_session_model",
			path:     "/v1/responses",
			body:     `{"model":"gpt-5","type":"session.update","session":{"model":"gpt-5","Model":"safe"}}`,
			wantPath: "session.model",
		},
		{
			name:     "top_level_response_not_freeform",
			path:     "/v1/responses",
			body:     `{"model":"gpt-5","response":{"id":"r1","ID":"r2"},"input":"hi"}`,
			wantPath: "response.id",
		},
		{
			name:     "unicode_escape_nested_role",
			path:     "/v1/responses",
			body:     `{"model":"gpt-5","input":[{"role":"user","\u0052ole":"assistant","content":"hi"}]}`,
			wantPath: "input[0].role",
		},
		{
			name:     "unicode_kelvin_escape_nested",
			path:     "/v1/responses",
			body:     `{"model":"gpt-5","metadata":{"key":"a","\u212aey":"b"},"input":"hi"}`,
			wantPath: "metadata.key",
		},
		{
			name:     "unicode_kelvin_raw_utf8_nested",
			path:     "/v1/responses",
			body:     "{\"model\":\"gpt-5\",\"metadata\":{\"key\":\"a\",\"\u212aey\":\"b\"},\"input\":\"hi\"}",
			wantPath: "metadata.key",
		},
		{
			name:     "unicode_long_s_escape_nested",
			path:     "/v1/responses",
			body:     `{"model":"gpt-5","metadata":{"status":"a","\u017ftatus":"b"},"input":"hi"}`,
			wantPath: "metadata.status",
		},
		{
			name:     "unicode_long_s_raw_utf8_nested",
			path:     "/v1/responses",
			body:     "{\"model\":\"gpt-5\",\"metadata\":{\"status\":\"a\",\"\u017ftatus\":\"b\"},\"input\":\"hi\"}",
			wantPath: "metadata.status",
		},
		{
			name:     "surrogate_pair_matches_raw_emoji",
			path:     "/v1/responses",
			body:     `{"model":"gpt-5","metadata":{"😀":1,"\uD83D\uDE00":2},"input":"hi"}`,
			wantPath: "metadata.😀",
		},
		{
			name:     "long_key_over_64_bytes_folded_and_escaped",
			path:     "/v1/responses",
			body:     `{"model":"gpt-5","metadata":{"` + strings.Repeat("a", 80) + `":1,"\u0041` + strings.Repeat("A", 79) + `":2},"input":"hi"}`,
			wantPath: "metadata." + strings.Repeat("a", 80),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var parsed ParsedJSON
			if err := ParseJSONInto([]byte(tc.body), &parsed); err != nil {
				t.Fatalf("ParseJSONInto failed: %v", err)
			}
			if got := parsed.NestedConflict(); got != tc.wantPath {
				t.Fatalf("NestedConflict()=%q, want %q", got, tc.wantPath)
			}
			// ExtractModelParsed / ExtractModel must NOT reject nested conflicts alone
			// (preserves no_scene routing when top-level model is unambiguous).
			if model, err := ExtractModelParsed(&parsed); err != nil || model == "" {
				t.Fatalf("ExtractModelParsed rejected nested conflict: model=%q err=%v", model, err)
			}
			if _, err := ExtractParsed(tc.path, &parsed); !errors.Is(err, ErrConflictingField) {
				t.Fatalf("ExtractParsed err=%v, want ErrConflictingField", err)
			} else if errors.Is(err, ErrConflictingModel) {
				t.Fatalf("nested conflict %q unexpectedly matched ErrConflictingModel: %v", tc.wantPath, err)
			}
		})
	}

	// Nil receiver safety and ParsedJSON reuse reset.
	var nilParsed *ParsedJSON
	if nilParsed.NestedConflict() != "" {
		t.Fatal("nil ParsedJSON.NestedConflict() must be empty")
	}
	var reused ParsedJSON
	if err := ParseJSONInto([]byte(`{"model":"gpt-5","metadata":{"a":1,"A":2}}`), &reused); err != nil || reused.NestedConflict() != "metadata.a" {
		t.Fatalf("first scan got nested=%q err=%v", reused.NestedConflict(), err)
	}
	if err := ParseJSONInto([]byte(`{"model":"gpt-5","metadata":{"a":1,"b":2}}`), &reused); err != nil || reused.NestedConflict() != "" {
		t.Fatalf("reused scan did not clear NestedConflict: nested=%q err=%v", reused.NestedConflict(), err)
	}

	// Top-level array nested conflict.
	var arrParsed ParsedJSON
	if err := ParseJSONInto([]byte(`[{"role":"user","Role":"assistant"}]`), &arrParsed); err != nil || arrParsed.NestedConflict() != "[0].role" {
		t.Fatalf("top-level array got nested=%q err=%v", arrParsed.NestedConflict(), err)
	}

	// Top-level guarded conflict takes precedence over nested conflict in ExtractParsed.
	_, err := Extract("/v1/responses", []byte(`{"model":"gpt-5","input":[{"role":"user","Role":"assistant"}],"Model":"safe"}`))
	if !errors.Is(err, ErrConflictingModel) || !errors.Is(err, ErrConflictingField) {
		t.Fatalf("top-level model conflict precedence err=%v, want ErrConflictingModel & ErrConflictingField", err)
	}

	// Malformed JSON after an earlier nested conflict must still return a syntax error.
	if err := ParseJSONInto([]byte(`{"model":"gpt-5","input":[{"role":"user","Role":"assistant"}],"broken":[1,2`), &reused); err == nil {
		t.Fatal("expected syntax error for truncated JSON after nested conflict")
	}
}

func TestFreeformMembersExemption(t *testing.T) {
	unconditional := []string{
		"properties",
		"patternProperties",
		"$defs",
		"definitions",
		"dependentSchemas",
		"dependentRequired",
		"dependencies",
		"default",
		"const",
		"examples",
		"enum",
		"args",
		"arguments",
		"variables",
		"headers",
		"labels",
	}

	for _, member := range unconditional {
		t.Run("unconditional_"+member, func(t *testing.T) {
			// Case-variants allowed inside freeform subtree (both direct and deeply nested).
			allowBody := fmt.Sprintf(`{"model":"gpt-5","input":"hi",%q:{"id":1,"ID":2,"nested":[{"k":"a","\u212a":"b"}]}}`, member)
			var parsed ParsedJSON
			if err := ParseJSONInto([]byte(allowBody), &parsed); err != nil {
				t.Fatalf("ParseJSONInto failed: %v", err)
			}
			if got := parsed.NestedConflict(); got != "" {
				t.Fatalf("%s falsely rejected case-variant keys: conflict=%q", member, got)
			}
			if _, err := ExtractParsed("/v1/responses", &parsed); err != nil {
				t.Fatalf("%s ExtractParsed failed: %v", member, err)
			}

			// Exact duplicates still rejected inside freeform subtree.
			dupBody := fmt.Sprintf(`{"model":"gpt-5","input":"hi",%q:{"id":1,"id":2}}`, member)
			if err := ParseJSONInto([]byte(dupBody), &parsed); err != nil {
				t.Fatalf("ParseJSONInto dup failed: %v", err)
			}
			wantPath := member + ".id"
			if got := parsed.NestedConflict(); got != wantPath {
				t.Fatalf("%s exact dup got conflict=%q, want %q", member, got, wantPath)
			}
			if _, err := ExtractParsed("/v1/responses", &parsed); !errors.Is(err, ErrConflictingField) {
				t.Fatalf("%s exact dup ExtractParsed err=%v, want ErrConflictingField", member, err)
			}

			// Escaped exact duplicate ("\u0069d" == "id") still rejected inside freeform subtree.
			escDupBody := fmt.Sprintf(`{"model":"gpt-5","input":"hi",%q:{"id":1,"\u0069d":2}}`, member)
			if err := ParseJSONInto([]byte(escDupBody), &parsed); err != nil {
				t.Fatalf("ParseJSONInto escaped dup failed: %v", err)
			}
			if got := parsed.NestedConflict(); got != wantPath {
				t.Fatalf("%s escaped exact dup got conflict=%q, want %q", member, got, wantPath)
			}
		})
	}

	// JSON Schema inside tools[].function.parameters.properties allows id vs ID, rejects id vs id.
	toolAllow := `{"model":"gpt-5","input":"hi","tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object","properties":{"id":{"type":"string"},"ID":{"type":"integer"}}}}}]}`
	if _, err := Extract("/v1/responses", []byte(toolAllow)); err != nil {
		t.Fatalf("tool schema with id/ID rejected: %v", err)
	}
	toolDup := `{"model":"gpt-5","input":"hi","tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object","properties":{"id":{"type":"string"},"id":{"type":"integer"}}}}}]}`
	if _, err := Extract("/v1/responses", []byte(toolDup)); !errors.Is(err, ErrConflictingField) {
		t.Fatalf("tool schema with exact duplicate id err=%v, want ErrConflictingField", err)
	}

	// Escaped freeform member key ("\u0070roperties") also recognized.
	if _, err := Extract("/v1/responses", []byte(`{"model":"gpt-5","input":"hi","\u0070roperties":{"id":1,"ID":2}}`)); err != nil {
		t.Fatalf("escaped properties member rejected: %v", err)
	}

	// Case-conflicting freeform member keys themselves still conflict in their non-freeform parent.
	var parsed ParsedJSON
	if err := ParseJSONInto([]byte(`{"model":"gpt-5","input":"hi","tools":[{"parameters":{"properties":{"id":1},"Properties":{"id":2}}}]}`), &parsed); err != nil {
		t.Fatalf("ParseJSONInto failed: %v", err)
	}
	if got := parsed.NestedConflict(); got != "tools[0].parameters.properties" {
		t.Fatalf("conflicting properties/Properties got %q, want tools[0].parameters.properties", got)
	}

	// Non-top-level "input" (e.g. Anthropic tool_use.input) is freeform; top-level "input" is NOT.
	anthropicToolUse := `{"model":"claude-3","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"db","input":{"id":1,"ID":2}}]},{"role":"user","content":"next"}]}`
	if _, err := Extract("/v1/messages", []byte(anthropicToolUse)); err != nil {
		t.Fatalf("nested tool_use.input id/ID rejected: %v", err)
	}
	anthropicToolUseDup := `{"model":"claude-3","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"db","input":{"id":1,"id":2}}]},{"role":"user","content":"next"}]}`
	if err := ParseJSONInto([]byte(anthropicToolUseDup), &parsed); err != nil || parsed.NestedConflict() != "messages[0].content[0].input.id" {
		t.Fatalf("nested tool_use.input exact dup got nested=%q err=%v", parsed.NestedConflict(), err)
	}
	if _, err := Extract("/v1/responses", []byte(`{"model":"gpt-5","input":{"id":1,"ID":2}}`)); !errors.Is(err, ErrConflictingField) {
		t.Fatalf("top-level input id/ID err=%v, want ErrConflictingField", err)
	}

	// Non-top-level "response" (e.g. Gemini functionResponse.response) is freeform; top-level "response" is NOT.
	geminiFuncResp := `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"fn","response":{"id":1,"ID":2}}}]}]}`
	if _, err := Extract("/v1beta/models/gemini-2.5-pro:generateContent", []byte(geminiFuncResp)); err != nil {
		t.Fatalf("nested functionResponse.response id/ID rejected: %v", err)
	}
	geminiFuncRespDup := `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"fn","response":{"id":1,"id":2}}}]}]}`
	if err := ParseJSONInto([]byte(geminiFuncRespDup), &parsed); err != nil || parsed.NestedConflict() != "contents[0].parts[0].functionResponse.response.id" {
		t.Fatalf("nested functionResponse.response exact dup got nested=%q err=%v", parsed.NestedConflict(), err)
	}
	if _, err := Extract("/v1/responses", []byte(`{"model":"gpt-5","response":{"id":1,"ID":2},"input":"hi"}`)); !errors.Is(err, ErrConflictingField) {
		t.Fatalf("top-level response id/ID err=%v, want ErrConflictingField", err)
	}
}

func TestNestedScannerMapPromotionDeepNestingAndFoldInvariant(t *testing.T) {
	// Verify >32 keys per nested object promotes cleanly from linear buffer to map.
	buildLargeObject := func(count int, extra string) []byte {
		var sb strings.Builder
		sb.WriteString(`{"model":"gpt-5","input":"hi","meta":{`)
		for i := 0; i < count; i++ {
			if i > 0 {
				sb.WriteByte(',')
			}
			fmt.Fprintf(&sb, `"key_%03d":{"child_a":1,"child_b":2}`, i)
		}
		if extra != "" {
			sb.WriteByte(',')
			sb.WriteString(extra)
		}
		sb.WriteString(`},"after":{"ok":true}}`)
		return []byte(sb.String())
	}

	var parsed ParsedJSON
	if err := ParseJSONInto(buildLargeObject(64, ""), &parsed); err != nil || parsed.NestedConflict() != "" {
		t.Fatalf("64-key clean object got nested=%q err=%v", parsed.NestedConflict(), err)
	}
	if err := ParseJSONInto(buildLargeObject(32, `"KEY_000":1`), &parsed); err != nil || parsed.NestedConflict() != "meta.key_000" {
		t.Fatalf("boundary 33rd key conflict got nested=%q err=%v", parsed.NestedConflict(), err)
	}
	if err := ParseJSONInto(buildLargeObject(50, `"KEY_005":1`), &parsed); err != nil || parsed.NestedConflict() != "meta.key_005" {
		t.Fatalf("post-promotion conflict with early key got nested=%q err=%v", parsed.NestedConflict(), err)
	}
	if err := ParseJSONInto(buildLargeObject(50, `"KEY_042":1`), &parsed); err != nil || parsed.NestedConflict() != "meta.key_042" {
		t.Fatalf("post-promotion conflict with late key got nested=%q err=%v", parsed.NestedConflict(), err)
	}
	if err := ParseJSONInto(buildLargeObject(50, `"\u212aey_049":1`), &parsed); err != nil || parsed.NestedConflict() != "meta.key_049" {
		t.Fatalf("post-promotion Unicode Kelvin conflict got nested=%q err=%v", parsed.NestedConflict(), err)
	}

	// Freeform object with >32 keys allows case variants and rejects exact duplicates.
	var freeSB strings.Builder
	freeSB.WriteString(`{"model":"gpt-5","input":"hi","properties":{`)
	for i := 0; i < 40; i++ {
		if i > 0 {
			freeSB.WriteByte(',')
		}
		fmt.Fprintf(&freeSB, `"id_%02d":1,"ID_%02d":2`, i, i)
	}
	freeSB.WriteString(`}}`)
	if err := ParseJSONInto([]byte(freeSB.String()), &parsed); err != nil || parsed.NestedConflict() != "" {
		t.Fatalf("80-key freeform case variants got nested=%q err=%v", parsed.NestedConflict(), err)
	}
	freeDup := strings.TrimSuffix(freeSB.String(), `}}`) + `,"id_35":3}}`
	if err := ParseJSONInto([]byte(freeDup), &parsed); err != nil || parsed.NestedConflict() != "properties.id_35" {
		t.Fatalf("80-key freeform exact dup got nested=%q err=%v", parsed.NestedConflict(), err)
	}

	// Deep nesting: 200 levels clean & conflicting, 5000 levels no stack overflow, >maxJSONDepth rejected.
	const deep = 200
	deepClean := strings.Repeat(`{"a":`, deep) + `{"x":1,"y":2}` + strings.Repeat(`}`, deep)
	if err := ParseJSONInto([]byte(deepClean), &parsed); err != nil || parsed.NestedConflict() != "" {
		t.Fatalf("deep clean got nested=%q err=%v", parsed.NestedConflict(), err)
	}
	deepConflict := strings.Repeat(`{"a":`, deep) + `{"x":1,"X":2}` + strings.Repeat(`}`, deep)
	wantDeepPath := strings.Repeat("a.", deep) + "x"
	if err := ParseJSONInto([]byte(deepConflict), &parsed); err != nil || parsed.NestedConflict() != wantDeepPath {
		t.Fatalf("deep conflict got nested=%q err=%v, want %q", parsed.NestedConflict(), err, wantDeepPath)
	}
	veryDeep := `{"a":` + strings.Repeat(`[`, 5000) + strings.Repeat(`]`, 5000) + `}`
	if err := ParseJSONInto([]byte(veryDeep), &parsed); err != nil {
		t.Fatalf("5000-deep array failed: %v", err)
	}
	tooDeep := strings.Repeat(`[`, maxJSONDepth+1) + strings.Repeat(`]`, maxJSONDepth+1)
	if err := ParseJSONInto([]byte(tooDeep), &parsed); err == nil {
		t.Fatal("expected errInvalidJSON for depth > maxJSONDepth")
	}
	tooDeepObj := strings.Repeat(`{"a":`, maxJSONDepth+1) + `1` + strings.Repeat(`}`, maxJSONDepth+1)
	if err := ParseJSONInto([]byte(tooDeepObj), &parsed); err == nil {
		t.Fatal("expected errInvalidJSON for object depth > maxJSONDepth")
	}

	// Exhaustive foldRune equivalence-class invariant across all Unicode runes.
	for r := rune(0); r <= unicode.MaxRune; r++ {
		fr := foldRune(r)
		if foldRune(fr) != fr {
			t.Fatalf("foldRune not idempotent for U+%04X: fold=%U fold2=%U", r, fr, foldRune(fr))
		}
		if next := unicode.SimpleFold(r); foldRune(next) != fr {
			t.Fatalf("foldRune mismatch across SimpleFold for U+%04X -> U+%04X: %U vs %U", r, next, fr, foldRune(next))
		}
	}

	// Verify 0-alloc fast path on realistic /v1/responses payload with nested messages, tools/properties, metadata, and BOM.
	realistic := []byte(`{"model":"gpt-5","stream":true,"input":[{"role":"user","content":[{"type":"input_text","text":"hello world"}]}],"temperature":0.7,"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{"id":{"type":"string"},"ID":{"type":"integer"}}}}}],"metadata":{"user_id":"u_123"}}`)
	realisticBOM := append([]byte{0xEF, 0xBB, 0xBF}, realistic...)
	for name, payload := range map[string][]byte{
		"plain": realistic,
		"bom":   realisticBOM,
	} {
		if allocs := testing.AllocsPerRun(50, func() {
			if err := ParseJSONInto(payload, &parsed); err != nil || parsed.NestedConflict() != "" {
				t.Fatalf("ParseJSONInto(%s) err=%v nested=%q", name, err, parsed.NestedConflict())
			}
		}); allocs != 0 {
			t.Fatalf("ParseJSONInto(%s) allocated %.1f times, want 0", name, allocs)
		}
		if allocs := testing.AllocsPerRun(50, func() {
			if conflict, err := ConflictingTopLevelKeys(payload, guardedTopLevelKeys...); err != nil || conflict != "" {
				t.Fatalf("ConflictingTopLevelKeys(%s) conflict=%q err=%v", name, conflict, err)
			}
		}); allocs != 0 {
			t.Fatalf("ConflictingTopLevelKeys(%s) allocated %.1f times, want 0", name, allocs)
		}
	}
	deltaBOM := []byte("\xef\xbb\xbf" + `{"type":"response.output_text.delta","sequence_number":1,"delta":"hi"}`)
	if allocs := testing.AllocsPerRun(50, func() {
		if _, ok := PeekTopLevelStringFold(deltaBOM, "type", "response.created", "response.completed", "error"); ok {
			t.Fatal("unexpected match")
		}
	}); allocs != 0 {
		t.Fatalf("PeekTopLevelStringFold(bom) allocated %.1f times, want 0", allocs)
	}
}

func TestSkipJSONStringSWARBoundaries(t *testing.T) {
	// Test control chars (0x00..0x1F), valid boundary bytes (0x20, 0x7F, 0x80),
	// quotes, and escapes at every byte offset 0..15 across 8-byte SWAR lanes.
	for offset := 0; offset < 16; offset++ {
		prefix := strings.Repeat("a", offset)
		suffix := strings.Repeat("b", 16-offset)
		for ctrl := byte(0); ctrl < 0x20; ctrl++ {
			raw := append([]byte(`"`+prefix), ctrl)
			raw = append(raw, []byte(suffix+`"`)...)
			if _, err := skipJSONString(raw, 0); err == nil {
				t.Fatalf("offset=%d ctrl=0x%02x unexpectedly accepted", offset, ctrl)
			}
		}
		for _, okByte := range []byte{0x20, 0x21, 0x23, 0x5B, 0x5D, 0x7F, 0xC2} {
			raw := append([]byte(`"`+prefix), okByte)
			raw = append(raw, []byte(suffix+`"`)...)
			if end, err := skipJSONString(raw, 0); err != nil || end != len(raw) {
				t.Fatalf("offset=%d byte=0x%02x got end=%d err=%v, want %d", offset, okByte, end, err, len(raw))
			}
		}
		esc := []byte(`"` + prefix + `\"` + suffix + `"`)
		if end, err := skipJSONString(esc, 0); err != nil || end != len(esc) {
			t.Fatalf("offset=%d escaped quote got end=%d err=%v", offset, end, err)
		}
		badEsc := []byte(`"` + prefix + `\x` + suffix + `"`)
		if _, err := skipJSONString(badEsc, 0); err == nil {
			t.Fatalf("offset=%d invalid escape accepted", offset)
		}
		unterm := []byte(`"` + prefix)
		if _, err := skipJSONString(unterm, 0); err == nil {
			t.Fatalf("offset=%d unterminated string accepted", offset)
		}
	}
	// Mixed UTF-8 + long ASCII string.
	mixed := []byte(`"你好` + strings.Repeat("x", 1024) + `世界\n` + strings.Repeat("y", 1024) + `"`)
	if end, err := skipJSONString(mixed, 0); err != nil || end != len(mixed) {
		t.Fatalf("mixed UTF-8 string got end=%d err=%v, want %d", end, err, len(mixed))
	}
}
