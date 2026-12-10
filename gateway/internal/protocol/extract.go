// Package protocol extracts current user text from supported AI request formats.
package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"strconv"
	"strings"
)

// Request contains only the current user text and key request parameters.
type Request struct {
	SessionID  string     `json:"session_id,omitempty"`
	Parameters Parameters `json:"parameters"`
	Text       string     `json:"text"`
	Protocol   string     `json:"protocol"`
	Model      string     `json:"model"`
	Stream     bool       `json:"stream"`
	HasNonText bool       `json:"has_non_text_input"`
}

// ErrUnsupported indicates a path outside the supported AI endpoints.
var ErrUnsupported = errors.New("unsupported AI endpoint")

// Endpoint identifies a monitored request format independently of its upstream host.
type Endpoint struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
}

// Endpoints is the catalog of monitored API request formats.
var Endpoints = []Endpoint{
	{"openai_chat", "Chat Completions", "/v1/chat/completions"},
	{"openai_responses", "Responses", "/v1/responses"},
	{"anthropic", "Messages", "/v1/messages"},
	{"openai_images", "Images", "/v1/images/generations"},
}

// Monitored distinguishes audited formats from transparent passthrough traffic.
func Monitored(name string) bool {
	for _, endpoint := range Endpoints {
		if endpoint.ID == Group(name) {
			return true
		}
	}
	return false
}

// Supported reports whether the route has a known request extractor.
func Supported(path string) bool {
	return Name(path) != ""
}

// Name returns the protocol label for a supported route.
func Name(path string) string {
	switch path {
	case "/v1/chat/completions":
		return "openai_chat"
	case "/v1/responses":
		return "openai_responses"
	case "/v1/messages":
		return "anthropic"
	case "/v1/images/generations":
		return "openai_images_generations"
	case "/v1/images/edits":
		return "openai_images_edits"
	case "/v1/images/variations":
		return "openai_images_variations"
	default:
		if geminiModel(path) != "" {
			return "gemini"
		}
		return ""
	}
}

// Extract reads the final current user input without scanning history.
func Extract(path string, body []byte) (Request, error) {
	return ExtractWithContentType(path, "application/json", body)
}

// guardedTopLevelKeys are checked for duplicate or case-conflicting JSON keys
// so Go's case-insensitive last-key-wins decoding cannot disagree with upstream parsers.
var guardedTopLevelKeys = []string{
	"model",
	"input",
	"messages",
	"prompt",
	"contents",
	"instructions",
	"previous_response_id",
	"conversation",
	"conversation_id",
	"prompt_cache_key",
	"metadata",
}

// ExtractWithContentType extracts only text needed by the classifier. Multipart
// image bytes are deliberately skipped; only the prompt field is retained.
func ExtractWithContentType(path, contentType string, body []byte) (Request, error) {
	if !Supported(path) {
		return Request{}, ErrUnsupported
	}
	isMultipartImages := strings.HasPrefix(strings.ToLower(contentType), "multipart/") &&
		(path == "/v1/images/edits" || path == "/v1/images/variations")
	if isMultipartImages {
		out := Request{Protocol: Name(path), HasNonText: true}
		model, prompt, stream, parameters, err := multipartImageFields(contentType, body)
		if err != nil {
			return Request{}, err
		}
		out.Model = model
		out.Text = prompt
		out.Stream = stream
		out.Parameters = parameters
		if path == "/v1/images/variations" {
			out.Text = ""
		}
		return out, nil
	}
	var parsed ParsedJSON
	if err := ParseJSONInto(body, &parsed); err != nil {
		return Request{}, err
	}
	return ExtractParsed(path, &parsed)
}

// ExtractParsed extracts the current user text and request parameters from a
// pre-scanned JSON payload without rescanning or re-unmarshaling the full body.
func ExtractParsed(path string, parsed *ParsedJSON) (Request, error) {
	if !Supported(path) {
		return Request{}, ErrUnsupported
	}
	if parsed == nil || (!parsed.isObject && !parsed.isNull) {
		return Request{}, errInvalidJSONType
	}
	if conflict := parsed.ConflictMask(HTTPGuardedMask); conflict != "" {
		return Request{}, conflictingFieldError{field: conflict}
	}
	if nested := parsed.NestedConflict(); nested != "" {
		return Request{}, conflictingFieldError{field: nested}
	}
	var model, prompt string
	var stream bool
	if raw, ok := parsed.Raw(FieldModel); ok {
		var err error
		model, err = DecodeJSONString(raw)
		if err != nil {
			return Request{}, err
		}
	}
	if raw, ok := parsed.Raw(FieldPrompt); ok {
		var err error
		prompt, err = DecodeJSONString(raw)
		if err != nil {
			return Request{}, err
		}
	}
	if raw, ok := parsed.Raw(FieldStream); ok {
		var err error
		stream, err = decodeJSONBool(raw)
		if err != nil {
			return Request{}, err
		}
	}
	out := Request{
		Model:      model,
		Stream:     stream,
		Protocol:   Name(path),
		Parameters: extractParametersParsed(path, parsed),
	}
	switch path {
	case "/v1/chat/completions":
		if raw, ok := parsed.Raw(FieldMessages); ok {
			out.Text, out.HasNonText = lastMessage(raw, "text")
		}
	case "/v1/responses":
		if raw, ok := parsed.Raw(FieldInput); ok {
			if len(raw) > 0 && raw[0] == '"' {
				if text, err := DecodeJSONString(raw); err == nil {
					out.Text = strings.TrimSpace(text)
				}
			} else {
				out.Text, out.HasNonText = lastResponsesInput(raw)
			}
		}
	case "/v1/messages":
		if raw, ok := parsed.Raw(FieldMetadata); ok {
			out.SessionID = AnthropicSessionID(raw)
		}
		if raw, ok := parsed.Raw(FieldMessages); ok {
			out.Text, out.HasNonText = lastAnthropicUserMessage(raw)
		}
	case "/v1/images/generations":
		out.Text = strings.TrimSpace(prompt)
		out.HasNonText = false
	case "/v1/images/edits", "/v1/images/variations":
		out.HasNonText = true
		out.Text = strings.TrimSpace(prompt)
		if path == "/v1/images/variations" {
			out.Text = ""
		}
	default:
		out.Model = geminiModel(path)
		out.Stream = strings.HasSuffix(path, ":streamGenerateContent")
		if raw, ok := parsed.Raw(FieldContents); ok {
			out.Text, out.HasNonText = lastGeminiContent(raw)
		}
	}
	return out, nil
}

func multipartImageFields(contentType string, body []byte) (model, prompt string, stream bool, options Parameters, err error) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return "", "", false, options, err
	}
	if mediaType != "multipart/form-data" || params["boundary"] == "" {
		return "", "", false, options, nil
	}
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	seenModel := false
	seenPrompt := false
	for {
		part, err := reader.NextPart()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return "", "", false, options, err
		}
		name := part.FormName()
		if (name != "model" && name != "prompt" && name != "stream" && name != "size" && name != "quality" && name != "n" && name != "output_format") || part.FileName() != "" {
			_ = part.Close()
			continue
		}
		data, readErr := io.ReadAll(part)
		_ = part.Close()
		value := string(data)
		if readErr != nil {
			continue
		}
		switch name {
		case "model":
			if seenModel {
				return "", "", false, options, conflictingFieldError{field: "model"}
			}
			seenModel = true
			model = strings.TrimSpace(value)
		case "prompt":
			if seenPrompt {
				return "", "", false, options, conflictingFieldError{field: "prompt"}
			}
			seenPrompt = true
			prompt = strings.TrimSpace(value)
		case "stream":
			stream, _ = strconv.ParseBool(strings.TrimSpace(value))
		case "size":
			options.ImageSize = strings.TrimSpace(value)
		case "quality":
			options.ImageQuality = strings.TrimSpace(value)
		case "n":
			if count, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64); err == nil {
				options.ImageCount = &count
			}
		case "output_format":
			options.ImageOutputFormat = strings.TrimSpace(value)
		}
	}
	return model, prompt, stream, options, nil
}

func geminiModel(path string) string {
	const prefix = "/v1beta/models/"
	if !strings.HasPrefix(path, prefix) {
		return ""
	}
	name := strings.TrimPrefix(path, prefix)
	for _, suffix := range []string{":generateContent", ":streamGenerateContent"} {
		if strings.HasSuffix(name, suffix) && len(name) > len(suffix) {
			return strings.TrimSuffix(name, suffix)
		}
	}
	return ""
}

func lastMessage(raw json.RawMessage, textType string) (string, bool) {
	lastRaw, ok := lastArrayElement(raw)
	if !ok {
		return "", false
	}
	var last struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(lastRaw, &last) != nil {
		return "", false
	}
	if !strings.EqualFold(strings.TrimSpace(last.Role), "user") {
		return "", false
	}
	return messageContent(last.Content, textType)
}

// lastResponsesInput follows the Responses input shape used by sub2api. The
// final item is the only candidate: it may be a role=user message, a bare
// input_text item without a role, or a single input object. Assistant/tool and
// reasoning items are not searched past, so a continuation cannot re-submit an
// earlier user prompt for review.
func lastResponsesInput(raw json.RawMessage) (string, bool) {
	trimmed := trimJSONWS(raw)
	if len(trimmed) == 0 {
		return "", false
	}
	if trimmed[0] == '[' {
		lastRaw, ok := lastArrayElement(trimmed)
		if !ok {
			return "", false
		}
		return responsesItemContent(lastRaw)
	}
	if trimmed[0] == '{' {
		return responsesItemContent(trimmed)
	}
	return "", false
}

func responsesItemContent(raw json.RawMessage) (string, bool) {
	var item struct {
		Role    string          `json:"role"`
		Type    string          `json:"type"`
		Text    string          `json:"text"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &item) != nil {
		return "", false
	}
	role := strings.ToLower(strings.TrimSpace(item.Role))
	if role != "" && role != "user" {
		return "", false
	}

	texts := make([]string, 0, 2)
	nonText := false
	if len(item.Content) > 0 {
		text, hasNonText := responsesContent(item.Content)
		if text != "" {
			texts = append(texts, text)
		}
		nonText = nonText || hasNonText
	}
	typ := strings.ToLower(strings.TrimSpace(item.Type))
	if typ == "" || typ == "input_text" || typ == "text" {
		if text := strings.TrimSpace(item.Text); text != "" {
			texts = append(texts, text)
		}
	} else if typ != "message" {
		switch typ {
		case "input_image", "image", "input_file", "file", "input_audio", "audio":
			// A user input item carrying an image, file, or audio is a legitimate
			// current input, but it still has no text to send to Jev.
			nonText = true
		case "function_call_output", "reasoning", "function_call", "computer_call", "computer_call_output":
			// These are continuation/tool items. Do not walk backwards to an
			// earlier user prompt.
			return "", false
		default:
			return "", false
		}
	}
	return strings.Join(texts, "\n"), nonText
}

func responsesContent(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", false
	}
	if trimmed[0] == '"' {
		var text string
		if json.Unmarshal(trimmed, &text) == nil {
			return strings.TrimSpace(text), false
		}
		return "", false
	}
	if trimmed[0] == '[' {
		var parts []json.RawMessage
		if json.Unmarshal(trimmed, &parts) != nil {
			return "", false
		}
		texts := make([]string, 0, len(parts))
		nonText := false
		for _, part := range parts {
			text, hasNonText := responsesContent(part)
			if text != "" {
				texts = append(texts, text)
			}
			nonText = nonText || hasNonText
		}
		return strings.Join(texts, "\n"), nonText
	}
	var part struct {
		Type    string          `json:"type"`
		Text    string          `json:"text"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(trimmed, &part) != nil {
		return "", false
	}
	typ := strings.ToLower(strings.TrimSpace(part.Type))
	if typ == "" || typ == "input_text" || typ == "text" {
		return strings.TrimSpace(part.Text), false
	}
	if typ == "message" && len(part.Content) > 0 {
		return responsesContent(part.Content)
	}
	if typ != "" {
		return "", true
	}
	return "", false
}

// lastAnthropicUserMessage mirrors Anthropic's request convention used by
// sub2api: a request may append one or more system entries after the current
// user turn. Those entries are request context, not a new model/tool turn, so
// skip only trailing system entries and then require the immediately preceding
// message to be user. An assistant or tool turn still makes this request
// ineligible for review.
func lastAnthropicUserMessage(raw json.RawMessage) (string, bool) {
	lastRaw, ok := lastArrayElement(raw)
	if !ok {
		return "", false
	}
	type anthropicMessage struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	var last anthropicMessage
	if json.Unmarshal(lastRaw, &last) != nil {
		return "", false
	}
	if !strings.EqualFold(strings.TrimSpace(last.Role), "system") {
		if !strings.EqualFold(strings.TrimSpace(last.Role), "user") {
			return "", false
		}
		return messageContent(last.Content, "text")
	}
	// Rare slow path: trailing system entries present. Scan zero-copy spans and
	// walk backwards past only trailing system entries.
	spans, ok := arrayElementSpans(raw)
	if !ok || len(spans) == 0 {
		return "", false
	}
	for i := len(spans) - 2; i >= 0; i-- {
		var msg anthropicMessage
		if json.Unmarshal(raw[spans[i].start:spans[i].end], &msg) != nil {
			return "", false
		}
		role := strings.TrimSpace(msg.Role)
		if strings.EqualFold(role, "system") {
			continue
		}
		if !strings.EqualFold(role, "user") {
			return "", false
		}
		return messageContent(msg.Content, "text")
	}
	return "", false
}

func messageContent(raw json.RawMessage, textType string) (string, bool) {
	trimmed := trimJSONWS(raw)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		if text, err := DecodeJSONString(trimmed); err == nil {
			return strings.TrimSpace(text), false
		}
		return "", false
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(trimmed, &parts) != nil {
		return "", false
	}
	texts := make([]string, 0, len(parts))
	nonText := false
	for _, part := range parts {
		partType := strings.ToLower(strings.TrimSpace(part.Type))
		if partType == textType || partType == "" || partType == "input_text" {
			if text := strings.TrimSpace(part.Text); text != "" {
				texts = append(texts, text)
			}
		} else {
			nonText = true
		}
	}
	return strings.Join(texts, "\n"), nonText
}

func lastGeminiContent(raw json.RawMessage) (string, bool) {
	lastRaw, ok := lastArrayElement(raw)
	if !ok {
		return "", false
	}
	var last struct {
		Role  string            `json:"role"`
		Parts []json.RawMessage `json:"parts"`
	}
	if json.Unmarshal(lastRaw, &last) != nil {
		return "", false
	}
	role := strings.ToLower(strings.TrimSpace(last.Role))
	if role != "" && role != "user" {
		return "", false
	}
	texts := make([]string, 0, len(last.Parts))
	nonText := false
	for _, rawPart := range last.Parts {
		var part map[string]json.RawMessage
		if json.Unmarshal(rawPart, &part) != nil {
			nonText = true
			continue
		}
		if rawText, ok := part["text"]; ok {
			var value string
			if json.Unmarshal(rawText, &value) == nil && strings.TrimSpace(value) != "" {
				texts = append(texts, strings.TrimSpace(value))
			}
			if len(part) > 1 {
				nonText = true
			}
		} else if len(bytes.TrimSpace(rawPart)) > 0 {
			nonText = true
		}
	}
	return strings.Join(texts, "\n"), nonText
}

// Group is the operator-facing scope; the original operation stays on events.
func Group(name string) string {
	switch name {
	case "openai_images_generations", "openai_images_edits":
		return "openai_images"
	}
	return name
}

// ImageOperation preserves generation/edit detail within the unified Images group.
func ImageOperation(name string) string {
	switch name {
	case "openai_images_generations":
		return "generation"
	case "openai_images_edits":
		return "edit"
	}
	return ""
}
