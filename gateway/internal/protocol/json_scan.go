package protocol

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/maphash"
	"math/bits"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxJSONDepth       = 10000
	linearKeyLimit     = 32
	initialStackCap    = 32
	initialKeyArenaCap = 64
)

var jsonKeyHashSeed = maphash.MakeSeed()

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
	FieldSystemInstruction
	FieldGenerationConfig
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
	FieldSystemInstruction:   "systemInstruction",
	FieldGenerationConfig:    "generationConfig",
}

// Field bitmasks for single-instruction duplicate/case-conflict checks.
const (
	HTTPGuardedMask uint64 = (1 << FieldModel) |
		(1 << FieldInput) |
		(1 << FieldMessages) |
		(1 << FieldPrompt) |
		(1 << FieldContents) |
		(1 << FieldInstructions) |
		(1 << FieldSystemInstruction) |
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
		(1 << FieldSystemInstruction) |
		(1 << FieldInput) |
		(1 << FieldMessages) |
		(1 << FieldContents) |
		SessionIDMask

	WSTranscriptMask uint64 = (1 << FieldInstructions) |
		(1 << FieldInput) |
		SessionIDMask
)

// ParsedJSON holds zero-copy top-level field slices and duplicate/case-conflict
// bitmasks produced by a single RFC 8259 scan of a JSON payload.
type ParsedJSON struct {
	isObject       bool
	isNull         bool
	seen           uint64
	dup            uint64
	exact          uint64
	nestedConflict string
	fields         [jsonFieldCount]json.RawMessage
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

// NestedConflict returns the path of the first duplicate or case-conflicting key
// detected inside any nested JSON object, or "" when no nested conflict was found.
func (p *ParsedJSON) NestedConflict() string {
	if p == nil {
		return ""
	}
	return p.nestedConflict
}

// stripUTF8BOM strips a single optional leading UTF-8 BOM (0xEF 0xBB 0xBF).
func stripUTF8BOM(b []byte) []byte {
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return b[3:]
	}
	return b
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
	body = stripUTF8BOM(body)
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
		if body[i] == '[' {
			end, nestedConflict, err := scanNestedValue(body, i, false, 0, 0, false, false, maxJSONDepth)
			if err != nil {
				return err
			}
			if skipWS(body, end) != len(body) {
				return errInvalidJSON
			}
			dst.nestedConflict = nestedConflict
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
		var valEnd int
		if dst.nestedConflict == "" && (body[valStart] == '{' || body[valStart] == '[') {
			rootFreeform := isFreeformMember(body[keyStart:keyEnd], complexKey, false)
			var nestedConflict string
			valEnd, nestedConflict, err = scanNestedValue(
				body,
				valStart,
				true,
				keyStart,
				keyEnd,
				complexKey,
				rootFreeform,
				maxJSONDepth-1,
			)
			if err != nil {
				return err
			}
			if nestedConflict != "" {
				dst.nestedConflict = nestedConflict
			}
		} else {
			valEnd, err = skipJSONValueBytesDepth(body, valStart, maxJSONDepth-1)
			if err != nil {
				return err
			}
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
	body = stripUTF8BOM(body)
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

// ForEachJSONArrayElement iterates over top-level elements of a JSON array
// without copying element bytes. It returns false if raw is not a valid JSON
// array; returning false from fn stops iteration early and returns true.
func ForEachJSONArrayElement(raw []byte, fn func(valRaw []byte) bool) bool {
	raw = stripUTF8BOM(raw)
	i := skipWS(raw, 0)
	if i >= len(raw) || raw[i] != '[' {
		return false
	}
	i = skipWS(raw, i+1)
	if i >= len(raw) {
		return false
	}
	if raw[i] == ']' {
		return skipWS(raw, i+1) == len(raw)
	}
	for {
		valStart := i
		valEnd, err := skipJSONValueBytes(raw, valStart)
		if err != nil {
			return false
		}
		if !fn(raw[valStart:valEnd]) {
			return true
		}
		i = skipWS(raw, valEnd)
		if i >= len(raw) {
			return false
		}
		if raw[i] == ',' {
			i = skipWS(raw, i+1)
			continue
		}
		if raw[i] == ']' {
			return skipWS(raw, i+1) == len(raw)
		}
		return false
	}
}

// SplitJSONArray splits a JSON array into zero-copy element slices.
func SplitJSONArray(raw []byte) ([]json.RawMessage, bool) {
	raw = stripUTF8BOM(raw)
	i := skipWS(raw, 0)
	if i >= len(raw) || raw[i] != '[' {
		return nil, false
	}
	i = skipWS(raw, i+1)
	if i >= len(raw) {
		return nil, false
	}
	if raw[i] == ']' {
		if skipWS(raw, i+1) != len(raw) {
			return nil, false
		}
		return []json.RawMessage{}, true
	}
	out := make([]json.RawMessage, 0, 8)
	for {
		valStart := i
		valEnd, err := skipJSONValueBytes(raw, valStart)
		if err != nil {
			return nil, false
		}
		out = append(out, raw[valStart:valEnd])
		i = skipWS(raw, valEnd)
		if i >= len(raw) {
			return nil, false
		}
		if raw[i] == ',' {
			i = skipWS(raw, i+1)
			continue
		}
		if raw[i] == ']' {
			if skipWS(raw, i+1) != len(raw) {
				return nil, false
			}
			return out, true
		}
		return nil, false
	}
}

// ForEachJSONObjectField iterates over top-level fields of a JSON object
// without heap allocations, passing zero-copy key (including quotes), whether
// the key contains escapes or non-ASCII bytes, and trimmed value slices.
func ForEachJSONObjectField(raw []byte, fn func(keyRaw []byte, complexKey bool, valRaw []byte) bool) bool {
	raw = stripUTF8BOM(raw)
	i := skipWS(raw, 0)
	if i >= len(raw) || raw[i] != '{' {
		return false
	}
	i = skipWS(raw, i+1)
	if i >= len(raw) {
		return false
	}
	if raw[i] == '}' {
		return skipWS(raw, i+1) == len(raw)
	}
	for {
		if i >= len(raw) || raw[i] != '"' {
			return false
		}
		keyStart := i
		keyEnd, complexKey, err := scanJSONString(raw, i)
		if err != nil {
			return false
		}
		i = skipWS(raw, keyEnd)
		if i >= len(raw) || raw[i] != ':' {
			return false
		}
		valStart := skipWS(raw, i+1)
		if valStart >= len(raw) {
			return false
		}
		valEnd, err := skipJSONValueBytes(raw, valStart)
		if err != nil {
			return false
		}
		if !fn(raw[keyStart:keyEnd], complexKey, raw[valStart:valEnd]) {
			return true
		}
		i = skipWS(raw, valEnd)
		if i >= len(raw) {
			return false
		}
		if raw[i] == ',' {
			i = skipWS(raw, i+1)
			continue
		}
		if raw[i] == '}' {
			return skipWS(raw, i+1) == len(raw)
		}
		return false
	}
}

// IsValidJSONNumber reports whether raw is a complete RFC 8259 JSON number.
func IsValidJSONNumber(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	end, err := skipJSONNumber(raw, 0)
	return err == nil && end == len(raw)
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
	const (
		highBits  = 0x8080808080808080
		ones      = 0x0101010101010101
		spaceMask = 0x2020202020202020
		quoteMask = 0x2222222222222222
		slashMask = 0x5C5C5C5C5C5C5C5C
	)
	i++
	for i < len(b) {
		for i+8 <= len(b) {
			w := binary.LittleEndian.Uint64(b[i:])
			q := w ^ quoteMask
			s := w ^ slashMask
			if ((w | (w - spaceMask) | ((q - ones) & ^q) | ((s - ones) & ^s)) & highBits) != 0 {
				break
			}
			i += 8
		}
		end := min(i+8, len(b))
		for i < end {
			c := b[i]
			if c == '"' {
				return i + 1, nil
			}
			if c == '\\' || c < 0x20 {
				break
			}
			i++
		}
		if i == end {
			continue
		}
		if b[i] < 0x20 {
			return 0, errInvalidJSON
		}
		// b[i] == '\\'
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
	return skipJSONValueBytesDepth(b, i, maxJSONDepth)
}

func skipJSONValueBytesDepth(b []byte, i, maxDepth int) (int, error) {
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
			if len(stack) >= maxDepth {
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
			if len(stack) >= maxDepth {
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

type keyEntry struct {
	hash    uint64
	start   int
	end     int
	complex bool
}

type keyHashTable struct {
	primary  map[uint64]keyEntry
	overflow []keyEntry
}

type scanFrame struct {
	keyTable   *keyHashTable
	keyStart   int
	keyEnd     int
	arrayIndex int
	keyBase    int
	keyCount   int
	kind       byte
	freeform   bool
	keyComplex bool
}

// scanNestedValue validates one RFC 8259 container value starting at b[i] ('{' or '[')
// using an iterative stack (zero recursion) and records the first duplicate or
// case-conflicting key inside any nested object.
func scanNestedValue(
	b []byte,
	i int,
	rootHasKey bool,
	rootKeyStart, rootKeyEnd int,
	rootKeyComplex bool,
	rootFreeform bool,
	maxDepth int,
) (end int, conflictPath string, err error) {
	var stackBuf [initialStackCap]scanFrame
	stack := stackBuf[:0]
	var keyBuf [initialKeyArenaCap]keyEntry
	keys := keyBuf[:0]

	for {
		i = skipWS(b, i)
		if i >= len(b) {
			return 0, "", errInvalidJSON
		}
		switch b[i] {
		case '{':
			if len(stack) >= maxDepth {
				return 0, "", errInvalidJSON
			}
			i = skipWS(b, i+1)
			if i >= len(b) {
				return 0, "", errInvalidJSON
			}
			if b[i] == '}' {
				i++
			} else {
				if b[i] != '"' {
					return 0, "", errInvalidJSON
				}
				childFreeform := nestedChildFreeform(b, stack, rootFreeform, conflictPath == "")
				keyStart := i
				var keyEnd int
				var keyComplex bool
				if conflictPath == "" {
					keyEnd, keyComplex, err = scanJSONString(b, i)
				} else {
					keyEnd, err = skipJSONString(b, i)
				}
				if err != nil {
					return 0, "", err
				}
				i = skipWS(b, keyEnd)
				if i >= len(b) || b[i] != ':' {
					return 0, "", errInvalidJSON
				}
				i++
				keyBase := len(keys)
				keyCount := 0
				if conflictPath == "" {
					h, ok := hashNestedKey(b[keyStart:keyEnd], keyComplex, !childFreeform)
					if !ok {
						return 0, "", errInvalidJSON
					}
					keys = append(keys, keyEntry{
						hash:    h,
						start:   keyStart,
						end:     keyEnd,
						complex: keyComplex,
					})
					keyCount = 1
				}
				stack = append(stack, scanFrame{
					kind:       '{',
					freeform:   childFreeform,
					keyStart:   keyStart,
					keyEnd:     keyEnd,
					keyComplex: keyComplex,
					keyBase:    keyBase,
					keyCount:   keyCount,
				})
				continue
			}
		case '[':
			if len(stack) >= maxDepth {
				return 0, "", errInvalidJSON
			}
			i = skipWS(b, i+1)
			if i >= len(b) {
				return 0, "", errInvalidJSON
			}
			if b[i] == ']' {
				i++
			} else {
				childFreeform := nestedChildFreeform(b, stack, rootFreeform, conflictPath == "")
				stack = append(stack, scanFrame{
					kind:     '[',
					freeform: childFreeform,
				})
				continue
			}
		case '"':
			i, err = skipJSONString(b, i)
			if err != nil {
				return 0, "", err
			}
		case 't':
			if i+4 > len(b) || b[i+1] != 'r' || b[i+2] != 'u' || b[i+3] != 'e' {
				return 0, "", errInvalidJSON
			}
			i += 4
		case 'f':
			if i+5 > len(b) || b[i+1] != 'a' || b[i+2] != 'l' || b[i+3] != 's' || b[i+4] != 'e' {
				return 0, "", errInvalidJSON
			}
			i += 5
		case 'n':
			if i+4 > len(b) || b[i+1] != 'u' || b[i+2] != 'l' || b[i+3] != 'l' {
				return 0, "", errInvalidJSON
			}
			i += 4
		case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
			i, err = skipJSONNumber(b, i)
			if err != nil {
				return 0, "", err
			}
		default:
			return 0, "", errInvalidJSON
		}

		// After reading one value, close finished containers or advance to next entry.
		for len(stack) > 0 {
			i = skipWS(b, i)
			if i >= len(b) {
				return 0, "", errInvalidJSON
			}
			top := &stack[len(stack)-1]
			if top.kind == '{' {
				if b[i] == '}' {
					i++
					keys = keys[:top.keyBase]
					top.keyTable = nil
					stack = stack[:len(stack)-1]
					continue
				}
				if b[i] != ',' {
					return 0, "", errInvalidJSON
				}
				i = skipWS(b, i+1)
				if i >= len(b) || b[i] != '"' {
					return 0, "", errInvalidJSON
				}
				if conflictPath != "" {
					i, err = skipJSONString(b, i)
					if err != nil {
						return 0, "", err
					}
					i = skipWS(b, i)
					if i >= len(b) || b[i] != ':' {
						return 0, "", errInvalidJSON
					}
					i++
					break
				}
				keyStart := i
				var keyEnd int
				var keyComplex bool
				keyEnd, keyComplex, err = scanJSONString(b, i)
				if err != nil {
					return 0, "", err
				}
				top.keyStart = keyStart
				top.keyEnd = keyEnd
				top.keyComplex = keyComplex
				var dup keyEntry
				var found bool
				keys, dup, found, err = recordNestedKey(b, top, keys, keyStart, keyEnd, keyComplex)
				if err != nil {
					return 0, "", err
				}
				if found {
					conflictPath = formatConflictPath(b, rootHasKey, rootKeyStart, rootKeyEnd, rootKeyComplex, stack, dup)
				}
				i = skipWS(b, keyEnd)
				if i >= len(b) || b[i] != ':' {
					return 0, "", errInvalidJSON
				}
				i++
				break
			}
			// top.kind == '['
			if b[i] == ']' {
				i++
				stack = stack[:len(stack)-1]
				continue
			}
			if b[i] != ',' {
				return 0, "", errInvalidJSON
			}
			top.arrayIndex++
			i++
			break
		}
		if len(stack) == 0 {
			return i, conflictPath, nil
		}
	}
}

func nestedChildFreeform(b []byte, stack []scanFrame, rootFreeform, needFreeform bool) bool {
	if !needFreeform {
		return false
	}
	if len(stack) == 0 {
		return rootFreeform
	}
	parent := &stack[len(stack)-1]
	if parent.kind == '[' || parent.freeform {
		return parent.freeform
	}
	return isFreeformMember(b[parent.keyStart:parent.keyEnd], parent.keyComplex, true)
}

func recordNestedKey(
	b []byte,
	frame *scanFrame,
	keys []keyEntry,
	keyStart, keyEnd int,
	keyComplex bool,
) (outKeys []keyEntry, dup keyEntry, found bool, err error) {
	fold := !frame.freeform
	h, ok := hashNestedKey(b[keyStart:keyEnd], keyComplex, fold)
	if !ok {
		return keys, keyEntry{}, false, errInvalidJSON
	}
	entry := keyEntry{
		hash:    h,
		start:   keyStart,
		end:     keyEnd,
		complex: keyComplex,
	}
	if frame.keyTable == nil {
		existing := keys[frame.keyBase : frame.keyBase+frame.keyCount]
		for idx := range existing {
			if existing[idx].hash == h && nestedKeyEqual(b, existing[idx], entry, fold) {
				return keys, existing[idx], true, nil
			}
		}
		if frame.keyCount < linearKeyLimit {
			keys = append(keys, entry)
			frame.keyCount++
			return keys, keyEntry{}, false, nil
		}
		tbl := &keyHashTable{
			primary: make(map[uint64]keyEntry, linearKeyLimit*2),
		}
		for idx := range existing {
			e := existing[idx]
			if _, exists := tbl.primary[e.hash]; exists {
				tbl.overflow = append(tbl.overflow, e)
			} else {
				tbl.primary[e.hash] = e
			}
		}
		if _, exists := tbl.primary[h]; exists {
			tbl.overflow = append(tbl.overflow, entry)
		} else {
			tbl.primary[h] = entry
		}
		frame.keyTable = tbl
		keys = keys[:frame.keyBase]
		frame.keyCount = 0
		return keys, keyEntry{}, false, nil
	}
	tbl := frame.keyTable
	if existing, exists := tbl.primary[h]; exists {
		if nestedKeyEqual(b, existing, entry, fold) {
			return keys, existing, true, nil
		}
		for idx := range tbl.overflow {
			if tbl.overflow[idx].hash == h && nestedKeyEqual(b, tbl.overflow[idx], entry, fold) {
				return keys, tbl.overflow[idx], true, nil
			}
		}
		tbl.overflow = append(tbl.overflow, entry)
		return keys, keyEntry{}, false, nil
	}
	tbl.primary[h] = entry
	return keys, keyEntry{}, false, nil
}

// foldRune maps every Unicode rune in a SimpleFold equivalence class to the
// canonical (minimum code point) rune of that class, so any two runes that
// match under strings.EqualFold produce the exact same folded rune.
func foldRune(r rune) rune {
	if r < utf8.RuneSelf {
		if r >= 'a' && r <= 'z' {
			return r - ('a' - 'A')
		}
		return r
	}
	minR := r
	for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
		if next < minR {
			minR = next
		}
	}
	return minR
}

func hashNestedKey(rawQuotedKey []byte, complexKey, fold bool) (uint64, bool) {
	inner := rawQuotedKey[1 : len(rawQuotedKey)-1]
	if !complexKey {
		if !fold {
			return maphash.Bytes(jsonKeyHashSeed, inner), true
		}
		return hashFoldedASCII(inner), true
	}
	if bytes.IndexByte(inner, '\\') < 0 && utf8.Valid(inner) {
		if !fold {
			return maphash.Bytes(jsonKeyHashSeed, inner), true
		}
		return hashFoldedUTF8(inner), true
	}
	var decoded string
	if err := json.Unmarshal(rawQuotedKey, &decoded); err != nil {
		return 0, false
	}
	if !fold {
		return maphash.String(jsonKeyHashSeed, decoded), true
	}
	return hashFoldedUTF8String(decoded), true
}

func hashFoldedASCII(b []byte) uint64 {
	var buf [64]byte
	if len(b) <= len(buf) {
		for i, c := range b {
			if c >= 'a' && c <= 'z' {
				c -= 'a' - 'A'
			}
			buf[i] = c
		}
		return maphash.Bytes(jsonKeyHashSeed, buf[:len(b)])
	}
	var h maphash.Hash
	h.SetSeed(jsonKeyHashSeed)
	for len(b) > 0 {
		n := min(len(b), len(buf))
		for i := 0; i < n; i++ {
			c := b[i]
			if c >= 'a' && c <= 'z' {
				c -= 'a' - 'A'
			}
			buf[i] = c
		}
		_, _ = h.Write(buf[:n])
		b = b[n:]
	}
	return h.Sum64()
}

func hashFoldedUTF8(b []byte) uint64 {
	var h maphash.Hash
	h.SetSeed(jsonKeyHashSeed)
	var buf [64]byte
	n := 0
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		b = b[size:]
		fr := foldRune(r)
		if n+utf8.UTFMax > len(buf) {
			_, _ = h.Write(buf[:n])
			n = 0
		}
		n += utf8.EncodeRune(buf[n:], fr)
	}
	if n > 0 {
		_, _ = h.Write(buf[:n])
	}
	return h.Sum64()
}

func hashFoldedUTF8String(s string) uint64 {
	var h maphash.Hash
	h.SetSeed(jsonKeyHashSeed)
	var buf [64]byte
	n := 0
	for _, r := range s {
		fr := foldRune(r)
		if n+utf8.UTFMax > len(buf) {
			_, _ = h.Write(buf[:n])
			n = 0
		}
		n += utf8.EncodeRune(buf[n:], fr)
	}
	if n > 0 {
		_, _ = h.Write(buf[:n])
	}
	return h.Sum64()
}

func nestedKeyEqual(b []byte, a, c keyEntry, fold bool) bool {
	rawA := b[a.start:a.end]
	rawC := b[c.start:c.end]
	if !a.complex && !c.complex {
		innerA := rawA[1 : len(rawA)-1]
		innerC := rawC[1 : len(rawC)-1]
		if !fold {
			return bytes.Equal(innerA, innerC)
		}
		return asciiEqualFoldBytesPair(innerA, innerC)
	}
	decA, okA := decodeNestedKeyString(rawA, a.complex)
	if !okA {
		return false
	}
	decC, okC := decodeNestedKeyString(rawC, c.complex)
	if !okC {
		return false
	}
	if !fold {
		return decA == decC
	}
	return strings.EqualFold(decA, decC)
}

func asciiEqualFoldBytesPair(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca := a[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		cb := b[i]
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func decodeNestedKeyString(rawQuotedKey []byte, complexKey bool) (string, bool) {
	inner := rawQuotedKey[1 : len(rawQuotedKey)-1]
	if !complexKey || (bytes.IndexByte(inner, '\\') < 0 && utf8.Valid(inner)) {
		return string(inner), true
	}
	var decoded string
	if err := json.Unmarshal(rawQuotedKey, &decoded); err != nil {
		return "", false
	}
	return decoded, true
}

func formatConflictPath(
	b []byte,
	rootHasKey bool,
	rootKeyStart, rootKeyEnd int,
	rootKeyComplex bool,
	stack []scanFrame,
	existing keyEntry,
) string {
	var sb strings.Builder
	if rootHasKey {
		key, _ := decodeNestedKeyString(b[rootKeyStart:rootKeyEnd], rootKeyComplex)
		sb.WriteString(key)
	}
	for idx := 0; idx < len(stack)-1; idx++ {
		fr := &stack[idx]
		if fr.kind == '[' {
			sb.WriteByte('[')
			sb.WriteString(strconv.Itoa(fr.arrayIndex))
			sb.WriteByte(']')
			continue
		}
		if sb.Len() > 0 || rootHasKey {
			sb.WriteByte('.')
		}
		key, _ := decodeNestedKeyString(b[fr.keyStart:fr.keyEnd], fr.keyComplex)
		sb.WriteString(key)
	}
	if sb.Len() > 0 || rootHasKey {
		sb.WriteByte('.')
	}
	key, _ := decodeNestedKeyString(b[existing.start:existing.end], existing.complex)
	sb.WriteString(key)
	return sb.String()
}

// isFreeformMember reports whether an object key introduces a freeform subtree
// (JSON Schema property maps, tool arguments/inputs/responses, arbitrary headers/labels)
// where nested object keys are compared case-sensitively rather than case-folded.
// "input" and "response" are only freeform when nested (isNested == true).
func isFreeformMember(rawQuotedKey []byte, complexKey, isNested bool) bool {
	inner := rawQuotedKey[1 : len(rawQuotedKey)-1]
	if !complexKey || (bytes.IndexByte(inner, '\\') < 0 && utf8.Valid(inner)) {
		return isFreeformMemberNameBytes(inner, isNested)
	}
	var decoded string
	if json.Unmarshal(rawQuotedKey, &decoded) != nil {
		return false
	}
	return isFreeformMemberName(decoded, isNested)
}

func isFreeformMemberNameBytes(key []byte, isNested bool) bool {
	switch len(key) {
	case 4:
		return string(key) == "args" || string(key) == "enum"
	case 5:
		return string(key) == "$defs" || string(key) == "const" || (isNested && string(key) == "input")
	case 6:
		return string(key) == "labels"
	case 7:
		return string(key) == "default" || string(key) == "headers"
	case 8:
		return string(key) == "examples" || (isNested && string(key) == "response")
	case 9:
		return string(key) == "arguments" || string(key) == "variables"
	case 10:
		return string(key) == "properties"
	case 11:
		return string(key) == "definitions"
	case 12:
		return string(key) == "dependencies"
	case 16:
		return string(key) == "dependentSchemas"
	case 17:
		return string(key) == "patternProperties" || string(key) == "dependentRequired"
	default:
		return false
	}
}

func isFreeformMemberName(key string, isNested bool) bool {
	switch key {
	case "properties",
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
		"labels":
		return true
	case "input", "response":
		return isNested
	default:
		return false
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
		if strings.EqualFold(decoded, "system_instruction") {
			return FieldSystemInstruction, decoded == "system_instruction", true
		}
		if strings.EqualFold(decoded, "generation_config") {
			return FieldGenerationConfig, decoded == "generation_config", true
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
		case asciiEqualFoldBytes(key, "generationconfig"):
			return FieldGenerationConfig, string(key) == "generationConfig", true
		}
	case 17:
		switch {
		case asciiEqualFoldBytes(key, "max_output_tokens"):
			return FieldMaxOutputTokens, string(key) == "max_output_tokens", true
		case asciiEqualFoldBytes(key, "systeminstruction"):
			return FieldSystemInstruction, string(key) == "systemInstruction", true
		case asciiEqualFoldBytes(key, "generation_config"):
			return FieldGenerationConfig, string(key) == "generation_config", true
		}
	case 18:
		if asciiEqualFoldBytes(key, "system_instruction") {
			return FieldSystemInstruction, string(key) == "system_instruction", true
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
