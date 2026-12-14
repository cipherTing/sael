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
	{"gemini", "Gemini", "/v1beta/models"},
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
	case "/v1/chat/completions", "/chat/completions":
		return "openai_chat"
	case "/v1/responses", "/responses", "/backend-api/codex/responses":
		return "openai_responses"
	case "/v1/messages":
		return "anthropic"
	case "/v1/images/generations", "/images/generations":
		return "openai_images_generations"
	case "/v1/images/edits", "/images/edits":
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
	protocolName := Name(path)
	if protocolName == "" {
		return Request{}, ErrUnsupported
	}
	isMultipartImages := strings.HasPrefix(strings.ToLower(contentType), "multipart/") &&
		(protocolName == "openai_images_edits" || protocolName == "openai_images_variations")
	if isMultipartImages {
		out := Request{Protocol: protocolName, HasNonText: true}
		model, prompt, stream, parameters, err := multipartImageFields(contentType, body)
		if err != nil {
			return Request{}, err
		}
		out.Model = model
		out.Text = prompt
		out.Stream = stream
		out.Parameters = parameters
		if protocolName == "openai_images_variations" {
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
	protocolName := Name(path)
	out := Request{
		Model:      model,
		Stream:     stream,
		Protocol:   protocolName,
		Parameters: extractParametersParsed(path, parsed),
	}
	switch protocolName {
	case "openai_chat":
		if raw, ok := parsed.Raw(FieldMessages); ok {
			out.Text, out.HasNonText = lastMessage(raw, "text")
		}
	case "openai_responses":
		if raw, ok := parsed.Raw(FieldInput); ok {
			if len(raw) > 0 && raw[0] == '"' {
				if text, err := DecodeJSONString(raw); err == nil {
					out.Text = strings.TrimSpace(text)
				}
			} else {
				out.Text, out.HasNonText = lastResponsesInput(raw)
			}
		}
	case "anthropic":
		if raw, ok := parsed.Raw(FieldMetadata); ok {
			out.SessionID = AnthropicSessionID(raw)
		}
		if raw, ok := parsed.Raw(FieldMessages); ok {
			out.Text, out.HasNonText = lastAnthropicUserMessage(raw)
		}
	case "openai_images_generations":
		out.Text = strings.TrimSpace(prompt)
		out.HasNonText = false
	case "openai_images_edits", "openai_images_variations":
		out.HasNonText = true
		out.Text = strings.TrimSpace(prompt)
		if protocolName == "openai_images_variations" {
			out.Text = ""
		}
	case "gemini":
		gModel, gAction := parseGeminiModelAction(path)
		out.Model = gModel
		out.Stream = gAction == "streamGenerateContent"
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
		return "", "", false, options, errors.New("invalid multipart form data")
	}
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	seenModel := false
	seenPrompt := false
	seenParts := 0
	for {
		part, err := reader.NextPart()
		if err != nil {
			if errors.Is(err, io.EOF) {
				if seenParts == 0 && len(bytes.TrimSpace(body)) > 0 && !bytes.Contains(body, []byte("--"+params["boundary"])) {
					return "", "", false, options, errors.New("invalid multipart form data")
				}
				break
			}
			return "", "", false, options, err
		}
		seenParts++
		name := part.FormName()
		if (name != "model" && name != "prompt" && name != "stream" && name != "size" && name != "quality" && name != "n" && name != "output_format") || part.FileName() != "" {
			_ = part.Close()
			continue
		}
		data, readErr := io.ReadAll(part)
		_ = part.Close()
		if readErr != nil {
			return "", "", false, options, readErr
		}
		value := string(data)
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

func parseGeminiModelAction(path string) (model, action string) {
	const prefix = "/v1beta/models/"
	if !strings.HasPrefix(path, prefix) {
		return "", ""
	}
	rest := strings.TrimPrefix(path, prefix)
	if rest == "" {
		return "", ""
	}
	// Align with sub2api parseGeminiModelAction: standard {model}:{action} or fallback {model}/{action}.
	if i := strings.IndexByte(rest, ':'); i > 0 && i < len(rest)-1 {
		model, action = rest[:i], rest[i+1:]
	} else if i := strings.IndexByte(rest, '/'); i > 0 && i < len(rest)-1 {
		model, action = rest[:i], rest[i+1:]
	} else {
		return "", ""
	}
	if action != "generateContent" && action != "streamGenerateContent" {
		return "", ""
	}
	if !isSafeGeminiModelSegment(model) {
		return "", ""
	}
	return model, action
}

func isSafeGeminiModelSegment(model string) bool {
	if model == "" || model == "." || model == ".." || len(model) > 256 {
		return false
	}
	if strings.Contains(model, "..") {
		return false
	}
	for i := 0; i < len(model); i++ {
		c := model[i]
		if c <= 0x20 || c >= 0x7f || c == '/' || c == '\\' || c == '?' || c == '#' || c == '%' || c == ':' {
			return false
		}
	}
	return true
}

func geminiModel(path string) string {
	model, _ := parseGeminiModelAction(path)
	return model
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
		var rawText json.RawMessage
		hasText := false
		for k, v := range part {
			if strings.EqualFold(k, "text") {
				rawText = v
				hasText = true
				break
			}
		}
		if hasText {
			var value string
			if json.Unmarshal(rawText, &value) == nil {
				trimmed := strings.TrimSpace(value)
				if trimmed != "" && !strings.Contains(trimmed, "<system-reminder>") {
					texts = append(texts, trimmed)
				}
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
