package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"math/bits"
	"strings"
	"unicode/utf8"
)

const maxJSONDepth = 10000

var (
	errInvalidJSON     = errors.New("invalid JSON")
	errInvalidJSONType = errors.New("invalid JSON value type")
)

// FieldID identifies a known top-level JSON object field captured during a
// single-pass scan.
type FieldID uint8

// Top-level JSON fields tracked in ParsedJSON. Order matters: guarded fields
// occupy the lowest bits so ConflictMask reports conflicts deterministically.
const (
	FieldModel FieldID = iota
	FieldInput
	FieldMessages
	FieldPrompt
	FieldContents
	FieldInstructions
	FieldPreviousResponseID
	FieldConversation
	FieldConversationID
	FieldPromptCacheKey
	FieldMetadata
	FieldType
	FieldSession
	FieldResponse
	FieldStream
	FieldServiceTier
	FieldTemperature
	FieldTopP
	FieldTools
	FieldToolChoice
	FieldReasoningEffort
	FieldMaxTokens
	FieldMaxCompletionTokens
	FieldSeed
	FieldResponseFormat
	FieldReasoning
	FieldMaxOutputTokens
	FieldText
	FieldThinking
	FieldOutputConfig
	FieldSize
	FieldQuality
	FieldN
	FieldOutputFormat
	jsonFieldCount
)

var fieldNames = [jsonFieldCount]string{
	FieldModel:               "model",
	FieldInput:               "input",
	FieldMessages:            "messages",
	FieldPrompt:              "prompt",
	FieldContents:            "contents",
	FieldInstructions:        "instructions",
	FieldPreviousResponseID:  "previous_response_id",
	FieldConversation:        "conversation",
	FieldConversationID:      "conversation_id",
	FieldPromptCacheKey:      "prompt_cache_key",
	FieldMetadata:            "metadata",
	FieldType:                "type",
	FieldSession:             "session",
	FieldResponse:            "response",
	FieldStream:              "stream",
	FieldServiceTier:         "service_tier",
	FieldTemperature:         "temperature",
	FieldTopP:                "top_p",
	FieldTools:               "tools",
	FieldToolChoice:          "tool_choice",
	FieldReasoningEffort:     "reasoning_effort",
	FieldMaxTokens:           "max_tokens",
	FieldMaxCompletionTokens: "max_completion_tokens",
	FieldSeed:                "seed",
	FieldResponseFormat:      "response_format",
	FieldReasoning:           "reasoning",
	FieldMaxOutputTokens:     "max_output_tokens",
	FieldText:                "text",
	FieldThinking:            "thinking",
	FieldOutputConfig:        "output_config",
	FieldSize:                "size",
	FieldQuality:             "quality",
	FieldN:                   "n",
	FieldOutputFormat:        "output_format",
}

// Field bitmasks for single-instruction duplicate/case-conflict checks.
const (
	HTTPGuardedMask uint64 = (1 << FieldModel) |
		(1 << FieldInput) |
		(1 << FieldMessages) |
		(1 << FieldPrompt) |
		(1 << FieldContents) |
		(1 << FieldInstructions) |
		(1 << FieldPreviousResponseID) |
		(1 << FieldConversation) |
		(1 << FieldConversationID) |
		(1 << FieldPromptCacheKey) |
		(1 << FieldMetadata)

	WSGuardedMask uint64 = HTTPGuardedMask | (1 << FieldType)

	WSSeedMask uint64 = (1 << FieldModel) |
		(1 << FieldPreviousResponseID) |
		(1 << FieldInstructions) |
		(1 << FieldInput) |
		(1 << FieldConversation) |
		(1 << FieldConversationID) |
		(1 << FieldPromptCacheKey)

	SessionIDMask uint64 = (1 << FieldConversationID) |
		(1 << FieldPromptCacheKey) |
		(1 << FieldConversation) |
		(1 << FieldMetadata)

	TranscriptMask uint64 = (1 << FieldInstructions) |
		(1 << FieldInput) |
		(1 << FieldMessages) |
		SessionIDMask

	WSTranscriptMask uint64 = (1 << FieldInstructions) |
		(1 << FieldInput) |
		SessionIDMask
)

// ParsedJSON holds zero-copy top-level field slices and duplicate/case-conflict
// bitmasks produced by a single RFC 8259 scan of a JSON payload.
type ParsedJSON struct {
	isObject bool
	isNull   bool
	seen     uint64
	dup      uint64
	exact    uint64
	fields   [jsonFieldCount]json.RawMessage
}

// IsObject reports whether the top-level JSON value is an object.
func (p *ParsedJSON) IsObject() bool { return p != nil && p.isObject }

// IsNull reports whether the top-level JSON value is null.
func (p *ParsedJSON) IsNull() bool { return p != nil && p.isNull }

// Has reports whether a top-level field matching id (case-insensitively) was seen.
func (p *ParsedJSON) Has(id FieldID) bool {
	return p != nil && id < jsonFieldCount && (p.seen&(1<<id)) != 0
}

// Raw returns the trimmed zero-copy slice for a known top-level field.
func (p *ParsedJSON) Raw(id FieldID) (json.RawMessage, bool) {
	if !p.Has(id) {
		return nil, false
	}
	return p.fields[id], true
}

// HasConflict reports whether a known top-level field appeared more than once
// (including case-variant or Unicode-folded duplicates).
func (p *ParsedJSON) HasConflict(id FieldID) bool {
	return p != nil && id < jsonFieldCount && (p.dup&(1<<id)) != 0
}

// ConflictMask returns the canonical field name of the first conflicting field
// in mask, or "" when no field in mask is duplicated.
func (p *ParsedJSON) ConflictMask(mask uint64) string {
	if p == nil {
		return ""
	}
	d := p.dup & mask
	if d == 0 {
		return ""
	}
	idx := bits.TrailingZeros64(d)
	if idx >= int(jsonFieldCount) {
		return ""
	}
	return fieldNames[idx]
}

// ParseJSON scans body once, validating RFC 8259 JSON syntax and populating a ParsedJSON.
func ParseJSON(body []byte) (ParsedJSON, error) {
	var parsed ParsedJSON
	err := ParseJSONInto(body, &parsed)
	return parsed, err
}

// ParseJSONInto validates RFC 8259 JSON syntax in a single zero-allocation pass
// and populates dst with zero-copy top-level field slices and conflict bitmasks.
func ParseJSONInto(body []byte, dst *ParsedJSON) error {
	*dst = ParsedJSON{}
	i := skipWS(body, 0)
	if i >= len(body) {
		return errInvalidJSON
	}
	if body[i] != '{' {
		if body[i] == 'n' && i+4 <= len(body) &&
			body[i+1] == 'u' && body[i+2] == 'l' && body[i+3] == 'l' {
			if skipWS(body, i+4) != len(body) {
				return errInvalidJSON
			}
			dst.isNull = true
			return nil
		}
		end, err := skipJSONValueBytes(body, i)
		if err != nil {
			return err
		}
		if skipWS(body, end) != len(body) {
			return errInvalidJSON
		}
		return nil
	}

	dst.isObject = true
	i = skipWS(body, i+1)
	if i >= len(body) {
		return errInvalidJSON
	}
	if body[i] == '}' {
		if skipWS(body, i+1) != len(body) {
			return errInvalidJSON
		}
		return nil
	}

	for {
		if i >= len(body) || body[i] != '"' {
			return errInvalidJSON
		}
		keyStart := i
		keyEnd, complexKey, err := scanJSONString(body, i)
		if err != nil {
			return err
		}
		i = skipWS(body, keyEnd)
		if i >= len(body) || body[i] != ':' {
			return errInvalidJSON
		}
		valStart := skipWS(body, i+1)
		if valStart >= len(body) {
			return errInvalidJSON
		}
		valEnd, err := skipJSONValueBytes(body, valStart)
		if err != nil {
			return err
		}
		if id, isExact, matched := matchKnownField(body[keyStart:keyEnd], complexKey); matched {
			bit := uint64(1) << id
			if dst.seen&bit != 0 {
				dst.dup |= bit
			}
			dst.seen |= bit
			// Match encoding/json precedence: exact case wins over folded match;
			// identical precedence keeps the last occurrence.
			if isExact || dst.exact&bit == 0 {
				dst.fields[id] = body[valStart:valEnd]
				if isExact {
					dst.exact |= bit
				}
			}
		}
		i = skipWS(body, valEnd)
		if i >= len(body) {
			return errInvalidJSON
		}
		if body[i] == ',' {
			i = skipWS(body, i+1)
			continue
		}
		if body[i] == '}' {
			if skipWS(body, i+1) != len(body) {
				return errInvalidJSON
			}
			return nil
		}
		return errInvalidJSON
	}
}

// PeekTopLevelString scans a JSON object's top-level keys without heap allocations
// and returns the decoded string value of the matching field (case-insensitive,
// exact-case preferred, last occurrence wins).
func PeekTopLevelString(body []byte, field string) (string, bool) {
	rawMatch, ok := peekTopLevelRaw(body, field)
	if !ok || len(rawMatch) == 0 || rawMatch[0] != '"' {
		return "", false
	}
	s, err := DecodeJSONString(rawMatch)
	if err != nil {
		return "", false
	}
	return s, true
}

// PeekTopLevelStringFold checks whether a JSON object's top-level string field
// (trimmed, case-insensitive) matches any target in targets, returning the
// matched canonical target without allocating on plain ASCII strings.
func PeekTopLevelStringFold(body []byte, field string, targets ...string) (string, bool) {
	if len(targets) == 0 {
		return "", false
	}
	rawMatch, ok := peekTopLevelRaw(body, field)
	if !ok || len(rawMatch) < 2 || rawMatch[0] != '"' || rawMatch[len(rawMatch)-1] != '"' {
		return "", false
	}
	inner := rawMatch[1 : len(rawMatch)-1]
	if bytes.IndexByte(inner, '\\') < 0 && isASCIIBytes(inner) {
		trimmed := trimASCIIWS(inner)
		for _, target := range targets {
			if isASCIIString(target) && asciiEqualFoldAnyCase(trimmed, target) {
				return target, true
			}
		}
		return "", false
	}
	decoded, err := DecodeJSONString(rawMatch)
	if err != nil {
		return "", false
	}
	trimmed := strings.TrimSpace(decoded)
	for _, target := range targets {
		if strings.EqualFold(trimmed, target) {
			return target, true
		}
	}
	return "", false
}

func peekTopLevelRaw(body []byte, field string) ([]byte, bool) {
	i := skipWS(body, 0)
	if i >= len(body) || body[i] != '{' {
		return nil, false
	}
	i = skipWS(body, i+1)
	if i >= len(body) || body[i] == '}' {
		return nil, false
	}
	fieldASCII := isASCIIString(field)
	var rawMatch []byte
	exactMatched := false
	for {
		if i >= len(body) || body[i] != '"' {
			return nil, false
		}
		keyStart := i
		keyEnd, complexKey, err := scanJSONString(body, i)
		if err != nil {
			return nil, false
		}
		i = skipWS(body, keyEnd)
		if i >= len(body) || body[i] != ':' {
			return nil, false
		}
		valStart := skipWS(body, i+1)
		if valStart >= len(body) {
			return nil, false
		}
		valEnd, err := skipJSONValueBytes(body, valStart)
		if err != nil {
			return nil, false
		}
		matched, isExact := matchSingleKey(body[keyStart:keyEnd], complexKey, field, fieldASCII)
		if matched && (isExact || !exactMatched) {
			rawMatch = body[valStart:valEnd]
			if isExact {
				exactMatched = true
			}
		}
		i = skipWS(body, valEnd)
		if i >= len(body) {
			return nil, false
		}
		if body[i] == ',' {
			i = skipWS(body, i+1)
			continue
		}
		if body[i] == '}' {
			if skipWS(body, i+1) != len(body) {
				return nil, false
			}
			break
		}
		return nil, false
	}
	if len(rawMatch) == 0 {
		return nil, false
	}
	return rawMatch, true
}

func isASCIIBytes(b []byte) bool {
	for _, c := range b {
		if c >= 0x80 {
			return false
		}
	}
	return true
}

func trimASCIIWS(b []byte) []byte {
	start := 0
	for start < len(b) && (b[start] == ' ' || b[start] == '\t' || b[start] == '\r' || b[start] == '\n' || b[start] == '\v' || b[start] == '\f') {
		start++
	}
	end := len(b)
	for end > start && (b[end-1] == ' ' || b[end-1] == '\t' || b[end-1] == '\r' || b[end-1] == '\n' || b[end-1] == '\v' || b[end-1] == '\f') {
		end--
	}
	return b[start:end]
}

// DecodeJSONString decodes a JSON string token (or null as "").
// Fast-paths plain unescaped valid UTF-8 strings without encoding/json reflection.
func DecodeJSONString(raw json.RawMessage) (string, error) {
	raw = trimJSONWS(raw)
	if len(raw) == 0 {
		return "", errInvalidJSON
	}
	if isJSONNull(raw) {
		return "", nil
	}
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return "", errInvalidJSONType
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 && utf8.Valid(inner) {
		return string(inner), nil
	}
	var out string
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	return out, nil
}

func decodeJSONBool(raw json.RawMessage) (bool, error) {
	raw = trimJSONWS(raw)
	if len(raw) == 0 {
		return false, errInvalidJSON
	}
	if isJSONNull(raw) {
		return false, nil
	}
	if len(raw) == 4 && raw[0] == 't' && raw[1] == 'r' && raw[2] == 'u' && raw[3] == 'e' {
		return true, nil
	}
	if len(raw) == 5 && raw[0] == 'f' && raw[1] == 'a' && raw[2] == 'l' && raw[3] == 's' && raw[4] == 'e' {
		return false, nil
	}
	return false, errInvalidJSONType
}

func isJSONNull(raw []byte) bool {
	return len(raw) == 4 && raw[0] == 'n' && raw[1] == 'u' && raw[2] == 'l' && raw[3] == 'l'
}

func trimJSONWS(b []byte) []byte {
	start := 0
	for start < len(b) && isJSONWS(b[start]) {
		start++
	}
	end := len(b)
	for end > start && isJSONWS(b[end-1]) {
		end--
	}
	return b[start:end]
}

func isJSONWS(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

func skipWS(b []byte, i int) int {
	for i < len(b) && isJSONWS(b[i]) {
		i++
	}
	return i
}

func isHexByte(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// scanJSONString validates a JSON string starting at b[i] == '"' and returns the
// index immediately after the closing quote, plus whether the string contains any
// backslash escapes or non-ASCII bytes.
func scanJSONString(b []byte, i int) (end int, complexKey bool, err error) {
	i++
	for i < len(b) {
		c := b[i]
		if c >= 0x20 && c < 0x80 && c != '"' && c != '\\' {
			i++
			continue
		}
		if c == '"' {
			return i + 1, complexKey, nil
		}
		if c == '\\' {
			complexKey = true
			i++
			if i >= len(b) {
				return 0, false, errInvalidJSON
			}
			switch b[i] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				i++
			case 'u':
				if i+4 >= len(b) || !isHexByte(b[i+1]) || !isHexByte(b[i+2]) || !isHexByte(b[i+3]) || !isHexByte(b[i+4]) {
					return 0, false, errInvalidJSON
				}
				i += 5
			default:
				return 0, false, errInvalidJSON
			}
			continue
		}
		if c < 0x20 {
			return 0, false, errInvalidJSON
		}
		complexKey = true
		i++
	}
	return 0, false, errInvalidJSON
}

// skipJSONString validates a JSON string starting at b[i] == '"' and returns the
// index immediately after the closing quote.
func skipJSONString(b []byte, i int) (int, error) {
	i++
	for i < len(b) {
		c := b[i]
		if c != '"' && c != '\\' && c >= 0x20 {
			i++
			continue
		}
		if c == '"' {
			return i + 1, nil
		}
		if c < 0x20 {
			return 0, errInvalidJSON
		}
		// c == '\\'
		i++
		if i >= len(b) {
			return 0, errInvalidJSON
		}
		switch b[i] {
		case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			i++
		case 'u':
			if i+4 >= len(b) || !isHexByte(b[i+1]) || !isHexByte(b[i+2]) || !isHexByte(b[i+3]) || !isHexByte(b[i+4]) {
				return 0, errInvalidJSON
			}
			i += 5
		default:
			return 0, errInvalidJSON
		}
	}
	return 0, errInvalidJSON
}

func skipJSONNumber(b []byte, i int) (int, error) {
	if i < len(b) && b[i] == '-' {
		i++
		if i >= len(b) {
			return 0, errInvalidJSON
		}
	}
	switch {
	case b[i] == '0':
		i++
	case b[i] >= '1' && b[i] <= '9':
		i++
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	default:
		return 0, errInvalidJSON
	}
	if i < len(b) && b[i] == '.' {
		i++
		if i >= len(b) || b[i] < '0' || b[i] > '9' {
			return 0, errInvalidJSON
		}
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	if i < len(b) && (b[i] == 'e' || b[i] == 'E') {
		i++
		if i < len(b) && (b[i] == '+' || b[i] == '-') {
			i++
		}
		if i >= len(b) || b[i] < '0' || b[i] > '9' {
			return 0, errInvalidJSON
		}
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	return i, nil
}

// skipJSONValueBytes validates and skips one complete RFC 8259 JSON value
// starting at b[i] (after whitespace), using an iterative stack (zero recursion,
// zero heap allocation up to nesting depth 64, capped at maxJSONDepth).
func skipJSONValueBytes(b []byte, i int) (int, error) {
	if i >= len(b) {
		return 0, errInvalidJSON
	}
	// Fast path for primitives (avoids initializing container stack).
	switch b[i] {
	case '"':
		return skipJSONString(b, i)
	case 't':
		if i+4 <= len(b) && b[i+1] == 'r' && b[i+2] == 'u' && b[i+3] == 'e' {
			return i + 4, nil
		}
		return 0, errInvalidJSON
	case 'f':
		if i+5 <= len(b) && b[i+1] == 'a' && b[i+2] == 'l' && b[i+3] == 's' && b[i+4] == 'e' {
			return i + 5, nil
		}
		return 0, errInvalidJSON
	case 'n':
		if i+4 <= len(b) && b[i+1] == 'u' && b[i+2] == 'l' && b[i+3] == 'l' {
			return i + 4, nil
		}
		return 0, errInvalidJSON
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return skipJSONNumber(b, i)
	case '{', '[':
	default:
		return 0, errInvalidJSON
	}

	var stackBuf [64]byte
	stack := stackBuf[:0]
	var err error
	for {
		i = skipWS(b, i)
		if i >= len(b) {
			return 0, errInvalidJSON
		}
		switch b[i] {
		case '{':
			if len(stack) >= maxJSONDepth {
				return 0, errInvalidJSON
			}
			stack = append(stack, '{')
			i = skipWS(b, i+1)
			if i >= len(b) {
				return 0, errInvalidJSON
			}
			if b[i] == '}' {
				i++
				stack = stack[:len(stack)-1]
			} else {
				if b[i] != '"' {
					return 0, errInvalidJSON
				}
				i, err = skipJSONString(b, i)
				if err != nil {
					return 0, err
				}
				i = skipWS(b, i)
				if i >= len(b) || b[i] != ':' {
					return 0, errInvalidJSON
				}
				i++
				continue
			}
		case '[':
			if len(stack) >= maxJSONDepth {
				return 0, errInvalidJSON
			}
			stack = append(stack, '[')
			i = skipWS(b, i+1)
			if i >= len(b) {
				return 0, errInvalidJSON
			}
			if b[i] == ']' {
				i++
				stack = stack[:len(stack)-1]
			} else {
				continue
			}
		case '"':
			i, err = skipJSONString(b, i)
			if err != nil {
				return 0, err
			}
		case 't':
			if i+4 > len(b) || b[i+1] != 'r' || b[i+2] != 'u' || b[i+3] != 'e' {
				return 0, errInvalidJSON
			}
			i += 4
		case 'f':
			if i+5 > len(b) || b[i+1] != 'a' || b[i+2] != 'l' || b[i+3] != 's' || b[i+4] != 'e' {
				return 0, errInvalidJSON
			}
			i += 5
		case 'n':
			if i+4 > len(b) || b[i+1] != 'u' || b[i+2] != 'l' || b[i+3] != 'l' {
				return 0, errInvalidJSON
			}
			i += 4
		case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
			i, err = skipJSONNumber(b, i)
			if err != nil {
				return 0, err
			}
		default:
			return 0, errInvalidJSON
		}

		// After reading one value, close finished containers or advance to next entry.
		for len(stack) > 0 {
			i = skipWS(b, i)
			if i >= len(b) {
				return 0, errInvalidJSON
			}
			top := stack[len(stack)-1]
			if top == '{' {
				if b[i] == '}' {
					i++
					stack = stack[:len(stack)-1]
					continue
				}
				if b[i] != ',' {
					return 0, errInvalidJSON
				}
				i = skipWS(b, i+1)
				if i >= len(b) || b[i] != '"' {
					return 0, errInvalidJSON
				}
				i, err = skipJSONString(b, i)
				if err != nil {
					return 0, err
				}
				i = skipWS(b, i)
				if i >= len(b) || b[i] != ':' {
					return 0, errInvalidJSON
				}
				i++
				break
			}
			// top == '['
			if b[i] == ']' {
				i++
				stack = stack[:len(stack)-1]
				continue
			}
			if b[i] != ',' {
				return 0, errInvalidJSON
			}
			i++
			break
		}
		if len(stack) == 0 {
			return i, nil
		}
	}
}

type jsonSpan struct {
	start int
	end   int
}

// lastArrayElement returns the raw slice of the final element in a JSON array
// without allocating or decoding preceding elements.
func lastArrayElement(raw []byte) ([]byte, bool) {
	i := skipWS(raw, 0)
	if i >= len(raw) || raw[i] != '[' {
		return nil, false
	}
	i = skipWS(raw, i+1)
	if i >= len(raw) || raw[i] == ']' {
		return nil, false
	}
	var lastStart, lastEnd int
	for {
		elemStart := skipWS(raw, i)
		if elemStart >= len(raw) {
			return nil, false
		}
		elemEnd, err := skipJSONValueBytes(raw, elemStart)
		if err != nil {
			return nil, false
		}
		lastStart, lastEnd = elemStart, elemEnd
		i = skipWS(raw, elemEnd)
		if i >= len(raw) {
			return nil, false
		}
		if raw[i] == ',' {
			i++
			continue
		}
		if raw[i] == ']' {
			if skipWS(raw, i+1) != len(raw) {
				return nil, false
			}
			return raw[lastStart:lastEnd], true
		}
		return nil, false
	}
}

// arrayElementSpans collects zero-copy [start, end) byte offsets for every
// element in a JSON array.
func arrayElementSpans(raw []byte) ([]jsonSpan, bool) {
	i := skipWS(raw, 0)
	if i >= len(raw) || raw[i] != '[' {
		return nil, false
	}
	i = skipWS(raw, i+1)
	if i >= len(raw) {
		return nil, false
	}
	if raw[i] == ']' {
		return nil, skipWS(raw, i+1) == len(raw)
	}
	var spans []jsonSpan
	for {
		elemStart := skipWS(raw, i)
		if elemStart >= len(raw) {
			return nil, false
		}
		elemEnd, err := skipJSONValueBytes(raw, elemStart)
		if err != nil {
			return nil, false
		}
		spans = append(spans, jsonSpan{start: elemStart, end: elemEnd})
		i = skipWS(raw, elemEnd)
		if i >= len(raw) {
			return nil, false
		}
		if raw[i] == ',' {
			i++
			continue
		}
		if raw[i] == ']' {
			if skipWS(raw, i+1) != len(raw) {
				return nil, false
			}
			return spans, true
		}
		return nil, false
	}
}

// countArrayElements returns the number of elements in a JSON array without
// copying element bytes. Returns 0 for non-arrays or invalid arrays.
func countArrayElements(raw []byte) int {
	i := skipWS(raw, 0)
	if i >= len(raw) || raw[i] != '[' {
		return 0
	}
	i = skipWS(raw, i+1)
	if i >= len(raw) || raw[i] == ']' {
		return 0
	}
	count := 0
	for {
		elemStart := skipWS(raw, i)
		if elemStart >= len(raw) {
			return 0
		}
		elemEnd, err := skipJSONValueBytes(raw, elemStart)
		if err != nil {
			return 0
		}
		count++
		i = skipWS(raw, elemEnd)
		if i >= len(raw) {
			return 0
		}
		if raw[i] == ',' {
			i++
			continue
		}
		if raw[i] == ']' {
			if skipWS(raw, i+1) != len(raw) {
				return 0
			}
			return count
		}
		return 0
	}
}

func asciiEqualFoldBytes(b []byte, lowerTarget string) bool {
	if len(b) != len(lowerTarget) {
		return false
	}
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerTarget[i] {
			return false
		}
	}
	return true
}

func asciiEqualFoldAnyCase(b []byte, target string) bool {
	if len(b) != len(target) {
		return false
	}
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		t := target[i]
		if t >= 'A' && t <= 'Z' {
			t += 'a' - 'A'
		}
		if c != t {
			return false
		}
	}
	return true
}

func matchSingleKey(rawQuotedKey []byte, complexKey bool, target string, targetASCII bool) (matched, exact bool) {
	if !complexKey && targetASCII {
		inner := rawQuotedKey[1 : len(rawQuotedKey)-1]
		if !asciiEqualFoldAnyCase(inner, target) {
			return false, false
		}
		return true, string(inner) == target
	}
	var decoded string
	if json.Unmarshal(rawQuotedKey, &decoded) != nil {
		return false, false
	}
	if !strings.EqualFold(decoded, target) {
		return false, false
	}
	return true, decoded == target
}

func matchKnownField(rawQuotedKey []byte, complexKey bool) (id FieldID, exact, matched bool) {
	if complexKey {
		var decoded string
		if json.Unmarshal(rawQuotedKey, &decoded) != nil {
			return 0, false, false
		}
		for i, name := range fieldNames {
			if strings.EqualFold(decoded, name) {
				return FieldID(i), decoded == name, true
			}
		}
		return 0, false, false
	}
	key := rawQuotedKey[1 : len(rawQuotedKey)-1]
	switch len(key) {
	case 1:
		if asciiEqualFoldBytes(key, "n") {
			return FieldN, key[0] == 'n', true
		}
	case 4:
		switch {
		case asciiEqualFoldBytes(key, "type"):
			return FieldType, string(key) == "type", true
		case asciiEqualFoldBytes(key, "seed"):
			return FieldSeed, string(key) == "seed", true
		case asciiEqualFoldBytes(key, "text"):
			return FieldText, string(key) == "text", true
		case asciiEqualFoldBytes(key, "size"):
			return FieldSize, string(key) == "size", true
		}
	case 5:
		switch {
		case asciiEqualFoldBytes(key, "model"):
			return FieldModel, string(key) == "model", true
		case asciiEqualFoldBytes(key, "input"):
			return FieldInput, string(key) == "input", true
		case asciiEqualFoldBytes(key, "top_p"):
			return FieldTopP, string(key) == "top_p", true
		case asciiEqualFoldBytes(key, "tools"):
			return FieldTools, string(key) == "tools", true
		}
	case 6:
		switch {
		case asciiEqualFoldBytes(key, "prompt"):
			return FieldPrompt, string(key) == "prompt", true
		case asciiEqualFoldBytes(key, "stream"):
			return FieldStream, string(key) == "stream", true
		}
	case 7:
		switch {
		case asciiEqualFoldBytes(key, "session"):
			return FieldSession, string(key) == "session", true
		case asciiEqualFoldBytes(key, "quality"):
			return FieldQuality, string(key) == "quality", true
		}
	case 8:
		switch {
		case asciiEqualFoldBytes(key, "messages"):
			return FieldMessages, string(key) == "messages", true
		case asciiEqualFoldBytes(key, "contents"):
			return FieldContents, string(key) == "contents", true
		case asciiEqualFoldBytes(key, "metadata"):
			return FieldMetadata, string(key) == "metadata", true
		case asciiEqualFoldBytes(key, "response"):
			return FieldResponse, string(key) == "response", true
		case asciiEqualFoldBytes(key, "thinking"):
			return FieldThinking, string(key) == "thinking", true
		}
	case 9:
		if asciiEqualFoldBytes(key, "reasoning") {
			return FieldReasoning, string(key) == "reasoning", true
		}
	case 10:
		if asciiEqualFoldBytes(key, "max_tokens") {
			return FieldMaxTokens, string(key) == "max_tokens", true
		}
	case 11:
		switch {
		case asciiEqualFoldBytes(key, "temperature"):
			return FieldTemperature, string(key) == "temperature", true
		case asciiEqualFoldBytes(key, "tool_choice"):
			return FieldToolChoice, string(key) == "tool_choice", true
		}
	case 12:
		switch {
		case asciiEqualFoldBytes(key, "instructions"):
			return FieldInstructions, string(key) == "instructions", true
		case asciiEqualFoldBytes(key, "conversation"):
			return FieldConversation, string(key) == "conversation", true
		case asciiEqualFoldBytes(key, "service_tier"):
			return FieldServiceTier, string(key) == "service_tier", true
		}
	case 13:
		switch {
		case asciiEqualFoldBytes(key, "output_config"):
			return FieldOutputConfig, string(key) == "output_config", true
		case asciiEqualFoldBytes(key, "output_format"):
			return FieldOutputFormat, string(key) == "output_format", true
		}
	case 15:
		switch {
		case asciiEqualFoldBytes(key, "conversation_id"):
			return FieldConversationID, string(key) == "conversation_id", true
		case asciiEqualFoldBytes(key, "response_format"):
			return FieldResponseFormat, string(key) == "response_format", true
		}
	case 16:
		switch {
		case asciiEqualFoldBytes(key, "prompt_cache_key"):
			return FieldPromptCacheKey, string(key) == "prompt_cache_key", true
		case asciiEqualFoldBytes(key, "reasoning_effort"):
			return FieldReasoningEffort, string(key) == "reasoning_effort", true
		}
	case 17:
		if asciiEqualFoldBytes(key, "max_output_tokens") {
			return FieldMaxOutputTokens, string(key) == "max_output_tokens", true
		}
	case 20:
		if asciiEqualFoldBytes(key, "previous_response_id") {
			return FieldPreviousResponseID, string(key) == "previous_response_id", true
		}
	case 21:
		if asciiEqualFoldBytes(key, "max_completion_tokens") {
			return FieldMaxCompletionTokens, string(key) == "max_completion_tokens", true
		}
	}
	return 0, false, false
}
