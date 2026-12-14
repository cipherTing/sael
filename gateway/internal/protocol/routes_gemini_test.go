package protocol

import (
	"bytes"
	"mime/multipart"
	"testing"
)

func TestUnversionedRouteAliasesAreMonitoredAndExtracted(t *testing.T) {
	cases := []struct {
		name     string
		path     string
		body     string
		wantProt string
		wantText string
		wantMod  string
	}{
		{
			name:     "responses_no_v1",
			path:     "/responses",
			body:     `{"model":"gpt-6.2-sol","input":"hello responses","max_output_tokens":256}`,
			wantProt: "openai_responses",
			wantText: "hello responses",
			wantMod:  "gpt-6.2-sol",
		},
		{
			name:     "codex_direct_responses",
			path:     "/backend-api/codex/responses",
			body:     `{"model":"gpt-6.2-sol","input":[{"role":"user","content":[{"type":"input_text","text":"codex hi"}]}]}`,
			wantProt: "openai_responses",
			wantText: "codex hi",
			wantMod:  "gpt-6.2-sol",
		},
		{
			name:     "chat_completions_no_v1",
			path:     "/chat/completions",
			body:     `{"model":"deepseek-flash","messages":[{"role":"user","content":"hello chat"}],"max_tokens":128}`,
			wantProt: "openai_chat",
			wantText: "hello chat",
			wantMod:  "deepseek-flash",
		},
		{
			name:     "images_generations_no_v1",
			path:     "/images/generations",
			body:     `{"model":"gpt-image-2","prompt":"draw a harbor","size":"1024x1024"}`,
			wantProt: "openai_images_generations",
			wantText: "draw a harbor",
			wantMod:  "gpt-image-2",
		},
		{
			name:     "images_edits_no_v1_json",
			path:     "/images/edits",
			body:     `{"model":"gpt-image-2","prompt":"add clouds","quality":"high"}`,
			wantProt: "openai_images_edits",
			wantText: "add clouds",
			wantMod:  "gpt-image-2",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Name(tc.path); got != tc.wantProt {
				t.Fatalf("Name(%q) = %q, want %q", tc.path, got, tc.wantProt)
			}
			if !Monitored(Name(tc.path)) {
				t.Fatalf("Monitored(%q) = false, want true", Name(tc.path))
			}
			req, err := Extract(tc.path, []byte(tc.body))
			if err != nil {
				t.Fatalf("Extract(%q): %v", tc.path, err)
			}
			if req.Protocol != tc.wantProt || req.Text != tc.wantText || req.Model != tc.wantMod {
				t.Fatalf("got %+v, want protocol=%q text=%q model=%q", req, tc.wantProt, tc.wantText, tc.wantMod)
			}
			if tc.path == "/responses" && (req.Parameters.MaxOutputTokens == nil || *req.Parameters.MaxOutputTokens != 256) {
				t.Fatalf("missing responses parameters: %+v", req.Parameters)
			}
			if tc.path == "/chat/completions" && (req.Parameters.MaxTokens == nil || *req.Parameters.MaxTokens != 128) {
				t.Fatalf("missing chat parameters: %+v", req.Parameters)
			}
			if tc.path == "/images/generations" && req.Parameters.ImageSize != "1024x1024" {
				t.Fatalf("missing image parameters: %+v", req.Parameters)
			}
		})
	}

	if Monitored(Name("/v1/images/variations")) {
		t.Fatal("variations must remain unmonitored")
	}
}

func TestImagesEditsNoV1Multipart(t *testing.T) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("model", "gpt-image-2")
	_ = mw.WriteField("prompt", "paint mountains")
	_ = mw.Close()

	model, err := ExtractModel("/images/edits", mw.FormDataContentType(), body.Bytes())
	if err != nil || model != "gpt-image-2" {
		t.Fatalf("ExtractModel=/images/edits got (%q, %v)", model, err)
	}
	req, err := ExtractWithContentType("/images/edits", mw.FormDataContentType(), body.Bytes())
	if err != nil || req.Protocol != "openai_images_edits" || req.Model != "gpt-image-2" || req.Text != "paint mountains" || !req.HasNonText {
		t.Fatalf("ExtractWithContentType=/images/edits got (%+v, %v)", req, err)
	}
}

func TestGeminiMonitoredAndSub2APIAlignedParsing(t *testing.T) {
	if !Monitored("gemini") {
		t.Fatal("Monitored(gemini) = false, want true")
	}
	foundEndpoint := false
	for _, ep := range Endpoints {
		if ep.ID == "gemini" {
			foundEndpoint = true
			break
		}
	}
	if !foundEndpoint {
		t.Fatal("Endpoints catalog missing gemini")
	}

	validPaths := []struct {
		path       string
		wantModel  string
		wantStream bool
	}{
		{"/v1beta/models/gemini-4-neon:generateContent", "gemini-4-neon", false},
		{"/v1beta/models/gemini-4-neon:streamGenerateContent", "gemini-4-neon", true},
		{"/v1beta/models/gemini-2.5-pro/generateContent", "gemini-2.5-pro", false},
		{"/v1beta/models/gemini-2.5-pro/streamGenerateContent", "gemini-2.5-pro", true},
	}
	for _, tc := range validPaths {
		if got := Name(tc.path); got != "gemini" {
			t.Fatalf("Name(%q) = %q, want gemini", tc.path, got)
		}
		payload := []byte(`{"systemInstruction":{"parts":[{"text":"be helpful"}]},"contents":[{"role":"user","parts":[{"text":"hello gemini"},{"inline_data":{"mime_type":"image/png","data":"abc"}}]}],"generationConfig":{"temperature":0.4,"topP":0.9,"maxOutputTokens":512,"thinkingConfig":{"thinkingBudget":1024}}}`)
		var parsed ParsedJSON
		if err := ParseJSONInto(payload, &parsed); err != nil {
			t.Fatalf("ParseJSONInto: %v", err)
		}
		model, err := ExtractModelForPathParsed(tc.path, &parsed)
		if err != nil || model != tc.wantModel {
			t.Fatalf("ExtractModelForPathParsed(%q) = (%q, %v), want %q", tc.path, model, err, tc.wantModel)
		}
		req, err := ExtractParsed(tc.path, &parsed)
		if err != nil {
			t.Fatalf("ExtractParsed(%q): %v", tc.path, err)
		}
		if req.Protocol != "gemini" || req.Model != tc.wantModel || req.Stream != tc.wantStream || req.Text != "hello gemini" || !req.HasNonText {
			t.Fatalf("ExtractParsed(%q) = %+v", tc.path, req)
		}
		if req.Parameters.Temperature == nil || *req.Parameters.Temperature != 0.4 ||
			req.Parameters.TopP == nil || *req.Parameters.TopP != 0.9 ||
			req.Parameters.MaxOutputTokens == nil || *req.Parameters.MaxOutputTokens != 512 ||
			req.Parameters.ThinkingBudget == nil || *req.Parameters.ThinkingBudget != 1024 {
			t.Fatalf("unexpected gemini parameters: %+v", req.Parameters)
		}
	}

	ignoredPaths := []string{
		"/v1beta/models/gemini-4-neon:countTokens",
		"/v1beta/models/gemini-4-neon:embedContent",
		"/v1beta/models/:generateContent",
		"/v1beta/models/..:generateContent",
		"/v1beta/models/a/b:generateContent",
		"/v1beta/models/gemini-4-neon:generateContent/extra",
	}
	for _, p := range ignoredPaths {
		if got := Name(p); got != "" {
			t.Fatalf("Name(%q) = %q, want empty", p, got)
		}
	}
}

func TestMultipartImageFieldsRejectsMissingBoundaryAndTruncatedBody(t *testing.T) {
	if _, err := ExtractWithContentType("/v1/images/edits", "multipart/form-data", []byte("garbage")); err == nil {
		t.Fatal("expected error for multipart without boundary")
	}

	// Non-empty body that never contains the declared boundary must return an error.
	if _, err := ExtractModel("/images/edits", "multipart/form-data; boundary=missing", []byte("not-multipart")); err == nil {
		t.Fatal("expected ExtractModel error for multipart body without declared boundary")
	}
	if _, err := ExtractWithContentType("/images/edits", "multipart/form-data; boundary=missing", []byte("not-multipart")); err == nil {
		t.Fatal("expected ExtractWithContentType error for multipart body without declared boundary")
	}
	// Truncated multipart body mid-part must return an error instead of dropping prompt.
	truncated := []byte("--abc123\r\nContent-Disposition: form-data; name=\"prompt\"\r\n\r\nsecret dangerous prompt without closing boundary")
	if _, err := ExtractWithContentType("/v1/images/edits", "multipart/form-data; boundary=abc123", truncated); err == nil {
		t.Fatal("expected error for truncated multipart part")
	}
}
