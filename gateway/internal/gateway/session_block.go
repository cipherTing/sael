package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cipherTing/sael/gateway/internal/protocol"
)

const (
	maxTranscriptLookupKeys = 256
	maxWSTranscriptItems    = 256
	maxWSTranscriptBytes    = 1 << 20
)

type wsTranscriptState struct {
	instructions    json.RawMessage
	hasInstructions bool
	items           []json.RawMessage
	totalBytes      int
}

// SessionBlockLengthStore indexes frozen transcript item lengths per scope so
// long conversations query only the lengths with active freezes.
type SessionBlockLengthStore interface {
	PutSessionBlockLengths(ctx context.Context, scope string, lengths []int, until time.Time) error
	SessionBlockLengths(ctx context.Context, scope string, now time.Time) ([]int, error)
}

var (
	sessionUserAgentProductPattern = regexp.MustCompile(`([A-Za-z0-9._-]+)/[A-Za-z0-9._-]+`)
	sessionUserAgentVersionPattern = regexp.MustCompile(`\bv?\d+(?:\.\d+){1,3}\b`)
)

type transcriptPlan struct {
	exact           string
	keys            []string
	preLatest       string
	scope           string
	lookupTruncated bool
	exactLen        int
	preLatestLen    int
}

type sessionBlockPlan struct {
	sessionID  string
	explicit   string
	extraKeys  []string
	transcript transcriptPlan
	derive     func() transcriptPlan
	keysAt     func([]int) []string
}

func hashSessionKey(credential, session string) string {
	credential, session = strings.TrimSpace(credential), sanitizeSessionID(session)
	if credential == "" || session == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("sael-session:v1|credential=" + credential + "|session=" + session))
	return hex.EncodeToString(sum[:])
}

func sessionScopeKey(credential, clientIP, userAgent string) string {
	credential = strings.TrimSpace(credential)
	clientIP = strings.TrimSpace(clientIP)
	userAgent = normalizeUserAgent(userAgent)
	if credential == "" || clientIP == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("sael-session-scope:v1|credential=" + credential + "|ip=" + clientIP + "|ua=" + userAgent))
	return "scope:" + hex.EncodeToString(sum[:])
}

func normalizeUserAgent(value string) string {
	products := sessionUserAgentProductPattern.FindAllStringSubmatch(value, -1)
	if len(products) == 0 {
		value = strings.ToLower(strings.Join(strings.Fields(value), " "))
		return strings.Join(strings.Fields(sessionUserAgentVersionPattern.ReplaceAllString(value, "")), " ")
	}
	names := make([]string, 0, len(products))
	for _, product := range products {
		names = append(names, strings.ToLower(product[1]))
	}
	slices.Sort(names)
	return strings.Join(slices.Compact(names), "+")
}

func sessionPlanForParsedRequest(r *http.Request, credential, clientIP string, parsed *protocol.ParsedJSON, protocolName string) sessionBlockPlan {
	plan := sessionBlockPlan{}
	session := requestSession(r, "")
	if session == "" && parsed != nil {
		session = bodySessionIDFromParsed(protocolName, parsed)
	}
	plan.sessionID = session
	plan.explicit = hashSessionKey(credential, session)
	plan.transcript.scope = sessionScopeKey(credential, clientIP, r.UserAgent())
	if parsed != nil && parsed.IsObject() && parsed.ConflictMask(protocol.TranscriptMask) == "" && parsed.NestedConflict() == "" {
		rawInstr, hasInstr := parsed.Raw(protocol.FieldInstructions)
		seqField := protocol.FieldMessages
		if protocolName == "openai_responses" {
			seqField = protocol.FieldInput
		}
		if rawSeq, hasSeq := parsed.Raw(seqField); hasSeq {
			scope := plan.transcript.scope
			plan.derive = sync.OnceValue(func() transcriptPlan {
				seq, ok := transcriptSequenceFromRaw(protocolName, rawSeq)
				if !ok || len(seq) == 0 {
					return transcriptPlan{scope: scope}
				}
				transcript := transcriptBlockPlanFromSequence(credential, protocolName, rawInstr, hasInstr, seq)
				transcript.scope = scope
				return transcript
			})
			plan.keysAt = func(lengths []int) []string {
				if len(lengths) == 0 || strings.TrimSpace(credential) == "" {
					return nil
				}
				seq, ok := transcriptSequenceFromRaw(protocolName, rawSeq)
				if !ok || len(seq) == 0 {
					return nil
				}
				return transcriptKeysAtFromSequence(credential, protocolName, rawInstr, hasInstr, seq, lengths)
			}
		}
	}
	return plan
}

func wsResponseBlockKey(credential, responseID string) string {
	responseID = strings.TrimSpace(responseID)
	if responseID == "" || strings.TrimSpace(credential) == "" {
		return ""
	}
	return hashSessionKey(credential, "resp:"+responseID)
}

func sessionPlanForParsedWSFrame(r *http.Request, credential, clientIP string, parsed *protocol.ParsedJSON, state *wsTranscriptState, prevRespID string) sessionBlockPlan {
	if state == nil {
		state = &wsTranscriptState{}
	}
	prevRespID = strings.TrimSpace(prevRespID)
	hasObject := parsed != nil && parsed.IsObject()

	var frameItems []json.RawMessage
	if hasObject {
		if parsed.ConflictMask(protocol.WSTranscriptMask) != "" || parsed.NestedConflict() != "" {
			return sessionBlockPlan{}
		}
		if rawInstr, ok := parsed.Raw(protocol.FieldInstructions); ok {
			state.instructions = slices.Clone(rawInstr)
			state.hasInstructions = true
		}
		if rawInput, ok := parsed.Raw(protocol.FieldInput); ok {
			frameItems = wsInputSequenceFromRaw(rawInput)
		}
	}
	if prevRespID == "" {
		state.items = nil
		state.totalBytes = 0
	}
	if len(frameItems) > 0 {
		appendBoundedWSItems(state, frameItems)
	}

	var userAgent string
	session := ""
	if r != nil {
		userAgent = r.UserAgent()
		session = requestSession(r, "")
	}
	if session == "" && hasObject {
		session = bodySessionIDFromParsed("openai_responses", parsed)
	}
	scope := sessionScopeKey(credential, clientIP, userAgent)

	// state.instructions and every element of state.items are immutable clones once
	// stored, and resets replace state.items with nil without mutating prior elements.
	// Capping slice capacity prevents any future append from aliasing this snapshot.
	snapshotInstructions := state.instructions
	snapshotHasInstructions := state.hasInstructions
	snapshotItems := state.items[:len(state.items):len(state.items)]

	plan := sessionBlockPlan{
		sessionID: session,
		explicit:  hashSessionKey(credential, session),
		transcript: transcriptPlan{
			scope: scope,
		},
		derive: sync.OnceValue(func() transcriptPlan {
			transcript := transcriptBlockPlanFromSequence(credential, "openai_responses", snapshotInstructions, snapshotHasInstructions, snapshotItems)
			transcript.scope = scope
			return transcript
		}),
		keysAt: func(lengths []int) []string {
			if strings.TrimSpace(credential) == "" {
				return nil
			}
			return transcriptKeysAtFromSequence(credential, "openai_responses", snapshotInstructions, snapshotHasInstructions, snapshotItems, lengths)
		},
	}
	if key := wsResponseBlockKey(credential, prevRespID); key != "" {
		plan.extraKeys = []string{key}
	}
	return plan
}

func wsInputSequenceFromRaw(rawInput json.RawMessage) []json.RawMessage {
	if seq, ok := transcriptSequenceFromRaw("openai_responses", rawInput); ok {
		return seq
	}
	trimmed := bytes.TrimSpace(rawInput)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		return []json.RawMessage{trimmed}
	}
	return nil
}

func appendBoundedWSItems(state *wsTranscriptState, items []json.RawMessage) {
	for _, item := range items {
		if len(state.items) >= maxWSTranscriptItems {
			return
		}
		trimmed := bytes.TrimSpace(item)
		if len(trimmed) == 0 {
			continue
		}
		if state.totalBytes+len(trimmed) > maxWSTranscriptBytes {
			return
		}
		cloned := slices.Clone(trimmed)
		state.items = append(state.items, cloned)
		state.totalBytes += len(cloned)
	}
}

func (p sessionBlockPlan) history() transcriptPlan {
	if p.derive != nil {
		return p.derive()
	}
	return p.transcript
}

func decodeTranscriptInput(protocolName string, body []byte) (instructions json.RawMessage, hasInstructions bool, sequence []json.RawMessage, ok bool) {
	var parsed protocol.ParsedJSON
	if protocol.ParseJSONInto(body, &parsed) != nil || !parsed.IsObject() {
		return nil, false, nil, false
	}
	if parsed.ConflictMask(protocol.TranscriptMask) != "" || parsed.NestedConflict() != "" {
		return nil, false, nil, false
	}
	seqField := protocol.FieldMessages
	if protocolName == "openai_responses" {
		seqField = protocol.FieldInput
	}
	rawSeq, hasSeq := parsed.Raw(seqField)
	if !hasSeq {
		return nil, false, nil, false
	}
	seq, seqOK := transcriptSequenceFromRaw(protocolName, rawSeq)
	if !seqOK || len(seq) == 0 {
		return nil, false, nil, false
	}
	instr, hasInstr := parsed.Raw(protocol.FieldInstructions)
	return instr, hasInstr, seq, true
}

func transcriptSeed(credential, protocolName string, instructions json.RawMessage, hasInstructions bool) (string, bool) {
	credential = strings.TrimSpace(credential)
	if credential == "" {
		return "", false
	}
	seed := "sael-transcript:v1|credential=" + credential + "|protocol=" + protocolName
	if hasInstructions && len(instructions) > 0 {
		var text *string
		if json.Unmarshal(instructions, &text) != nil || text == nil || strings.TrimSpace(*text) != "" {
			seed += "|instructions=" + string(canonicalJSONBytes(instructions))
		}
	}
	return seed, true
}

func transcriptBlockPlan(credential, protocolName string, body []byte) transcriptPlan {
	if strings.TrimSpace(credential) == "" {
		return transcriptPlan{}
	}
	instructions, hasInstructions, sequence, ok := decodeTranscriptInput(protocolName, body)
	if !ok {
		return transcriptPlan{}
	}
	return transcriptBlockPlanFromSequence(credential, protocolName, instructions, hasInstructions, sequence)
}

var transcriptItemPrefix = []byte("|item=")

func transcriptBlockPlanFromSequence(credential, protocolName string, instructions json.RawMessage, hasInstructions bool, sequence []json.RawMessage) transcriptPlan {
	seed, ok := transcriptSeed(credential, protocolName, instructions, hasInstructions)
	if !ok || len(sequence) == 0 {
		return transcriptPlan{}
	}
	h := sha256.New()
	_, _ = h.Write([]byte(seed))
	plan := transcriptPlan{keys: make([]string, 0, minInt(len(sequence), maxTranscriptLookupKeys))}
	hasModelItem := false
	last := ""
	itemLen := 0
	var sumBuf [sha256.Size]byte
	for _, item := range sequence {
		canonical := canonicalJSONBytes(item)
		if len(bytes.TrimSpace(canonical)) == 0 {
			continue
		}
		if startsUserTurn(item) && hasModelItem && last != "" {
			plan.preLatest = last
			plan.preLatestLen = itemLen
		}
		_, _ = h.Write(transcriptItemPrefix)
		_, _ = h.Write(canonical)
		last = hex.EncodeToString(h.Sum(sumBuf[:0]))
		itemLen++
		if len(plan.keys) < maxTranscriptLookupKeys {
			plan.keys = append(plan.keys, last)
		} else {
			plan.lookupTruncated = true
			copy(plan.keys, plan.keys[1:])
			plan.keys[len(plan.keys)-1] = last
		}
		if isModelGenerated(item) {
			hasModelItem = true
		}
	}
	if itemLen > 0 {
		plan.exact = last
		plan.exactLen = itemLen
	}
	return plan
}

func transcriptKeysAt(credential, protocolName string, body []byte, lengths []int) []string {
	if len(lengths) == 0 || strings.TrimSpace(credential) == "" {
		return nil
	}
	instructions, hasInstructions, sequence, ok := decodeTranscriptInput(protocolName, body)
	if !ok {
		return nil
	}
	return transcriptKeysAtFromSequence(credential, protocolName, instructions, hasInstructions, sequence, lengths)
}

func transcriptKeysAtFromSequence(credential, protocolName string, instructions json.RawMessage, hasInstructions bool, sequence []json.RawMessage, lengths []int) []string {
	if len(lengths) == 0 || len(sequence) == 0 {
		return nil
	}
	targets := make([]int, 0, len(lengths))
	for _, length := range lengths {
		if length > 0 {
			targets = append(targets, length)
		}
	}
	if len(targets) == 0 {
		return nil
	}
	slices.Sort(targets)
	targets = slices.Compact(targets)
	seed, ok := transcriptSeed(credential, protocolName, instructions, hasInstructions)
	if !ok {
		return nil
	}
	maxLength := targets[len(targets)-1]
	h := sha256.New()
	_, _ = h.Write([]byte(seed))
	keys := make([]string, 0, minInt(len(targets), len(sequence)))
	targetIdx := 0
	itemLen := 0
	var sumBuf [sha256.Size]byte
	for _, item := range sequence {
		canonical := canonicalJSONBytes(item)
		if len(bytes.TrimSpace(canonical)) == 0 {
			continue
		}
		_, _ = h.Write(transcriptItemPrefix)
		_, _ = h.Write(canonical)
		itemLen++
		if itemLen == targets[targetIdx] {
			keys = append(keys, hex.EncodeToString(h.Sum(sumBuf[:0])))
			targetIdx++
			if targetIdx >= len(targets) || itemLen >= maxLength {
				break
			}
		}
	}
	return keys
}

func transcriptSequenceFromRaw(protocolName string, rawField json.RawMessage) ([]json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(rawField)
	if len(trimmed) == 0 {
		return nil, false
	}
	if trimmed[0] == '[' {
		var values []json.RawMessage
		if json.Unmarshal(trimmed, &values) == nil {
			return values, true
		}
		return nil, false
	}
	if protocolName == "openai_responses" && trimmed[0] == '"' {
		if text, err := protocol.DecodeJSONString(trimmed); err == nil && strings.TrimSpace(text) != "" {
			return []json.RawMessage{trimmed}, true
		}
	}
	return nil, false
}

func bodySessionID(protocolName string, body []byte) string {
	var parsed protocol.ParsedJSON
	if protocol.ParseJSONInto(body, &parsed) != nil {
		return ""
	}
	return bodySessionIDFromParsed(protocolName, &parsed)
}

func bodySessionIDFromParsed(protocolName string, parsed *protocol.ParsedJSON) string {
	if parsed == nil || !parsed.IsObject() {
		return ""
	}
	if parsed.ConflictMask(protocol.SessionIDMask) != "" || parsed.NestedConflict() != "" {
		return ""
	}
	for _, field := range []protocol.FieldID{protocol.FieldConversationID, protocol.FieldPromptCacheKey} {
		if raw, ok := parsed.Raw(field); ok && len(raw) > 0 && raw[0] == '"' {
			if value, err := protocol.DecodeJSONString(raw); err == nil {
				if value = sanitizeSessionID(value); value != "" {
					return value
				}
			}
		}
	}
	if raw, ok := parsed.Raw(protocol.FieldConversation); ok && len(raw) > 0 {
		switch raw[0] {
		case '"':
			if id, err := protocol.DecodeJSONString(raw); err == nil {
				return sanitizeSessionID(id)
			}
		case '{':
			var conversation struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(raw, &conversation) == nil {
				if value := sanitizeSessionID(conversation.ID); value != "" {
					return value
				}
			}
		}
	}
	if protocolName == "anthropic" {
		if raw, ok := parsed.Raw(protocol.FieldMetadata); ok {
			return sanitizeSessionID(protocol.AnthropicSessionID(raw))
		}
	}
	return ""
}

func rawFieldCI(m map[string]json.RawMessage, name string) (json.RawMessage, bool) {
	if val, ok := m[name]; ok {
		return val, true
	}
	for k, val := range m {
		if strings.EqualFold(k, name) {
			return val, true
		}
	}
	return nil, false
}

func canonicalJSONBytes(raw json.RawMessage) []byte {
	trimmed := bytes.TrimSpace(raw)
	if isAlreadyCanonicalJSONString(trimmed) {
		return trimmed
	}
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

// isAlreadyCanonicalJSONString reports whether b is a JSON string literal whose
// bytes are guaranteed to match json.Marshal(decoded) byte-for-byte.
func isAlreadyCanonicalJSONString(b []byte) bool {
	if len(b) < 2 || b[0] != '"' || b[len(b)-1] != '"' {
		return false
	}
	for _, c := range b[1 : len(b)-1] {
		if c < 0x20 || c >= 0x80 || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
			return false
		}
	}
	return true
}

func startsUserTurn(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	var item map[string]json.RawMessage
	if json.Unmarshal(trimmed, &item) != nil {
		return false
	}
	var role, typ string
	if rawRole, ok := rawFieldCI(item, "role"); ok {
		_ = json.Unmarshal(rawRole, &role)
	}
	if rawType, ok := rawFieldCI(item, "type"); ok {
		_ = json.Unmarshal(rawType, &typ)
	}
	if strings.EqualFold(strings.TrimSpace(role), "user") {
		var content []json.RawMessage
		if rawContent, ok := rawFieldCI(item, "content"); ok && json.Unmarshal(rawContent, &content) == nil {
			for _, part := range content {
				var block map[string]json.RawMessage
				if json.Unmarshal(part, &block) != nil {
					return true
				}
				var blockType string
				if rawBlockType, ok := rawFieldCI(block, "type"); ok {
					_ = json.Unmarshal(rawBlockType, &blockType)
				}
				switch strings.ToLower(strings.TrimSpace(blockType)) {
				case "tool_result", "function_call_output", "custom_tool_call_output", "computer_call_output":
					continue
				default:
					return true
				}
			}
			return false
		}
		return true
	}
	return strings.EqualFold(strings.TrimSpace(typ), "input_text")
}

func isModelGenerated(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	var item map[string]json.RawMessage
	if json.Unmarshal(trimmed, &item) != nil {
		return false
	}
	var role, typ string
	if rawRole, ok := rawFieldCI(item, "role"); ok {
		_ = json.Unmarshal(rawRole, &role)
	}
	if rawType, ok := rawFieldCI(item, "type"); ok {
		_ = json.Unmarshal(rawType, &typ)
	}
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "assistant", "model":
		return true
	}
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "output_text", "function_call", "tool_call", "custom_tool_call", "computer_call":
		return true
	default:
		return false
	}
}

func sanitizeSessionID(raw string) string {
	if !utf8.ValidString(raw) {
		return ""
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	count := 0
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return ""
		}
		count++
		if count > 255 {
			return ""
		}
	}
	return trimmed
}

func (s *Server) sessionBlocked(ctx context.Context, plan sessionBlockPlan) (key, source string) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	now := time.Now().UTC()
	explicitKeys := make([]string, 0, 1+len(plan.extraKeys))
	if plan.explicit != "" {
		explicitKeys = append(explicitKeys, plan.explicit)
	}
	for _, extra := range plan.extraKeys {
		if extra != "" && !slices.Contains(explicitKeys, extra) {
			explicitKeys = append(explicitKeys, extra)
		}
	}
	if len(explicitKeys) > 0 {
		key, err := s.Store.FindSessionBlock(ctx, explicitKeys, now)
		if err != nil {
			slog.Warn("explicit session freeze lookup failed", "error", err)
			return "", ""
		}
		if key != "" {
			return key, "explicit"
		}
	}
	if plan.transcript.scope == "" {
		return "", ""
	}
	active, err := s.Store.SessionBlockActive(ctx, plan.transcript.scope, now)
	if err != nil {
		slog.Warn("session freeze scope lookup failed", "error", err)
		return "", ""
	}
	if !active {
		return "", ""
	}
	var candidates []string
	if lengthStore, ok := s.Store.(SessionBlockLengthStore); ok && plan.keysAt != nil {
		lengths, err := lengthStore.SessionBlockLengths(ctx, plan.transcript.scope, now)
		if err != nil {
			slog.Warn("session freeze length lookup failed", "error", err)
			return "", ""
		}
		if len(lengths) > 0 {
			candidates = plan.keysAt(lengths)
			if len(candidates) == 0 {
				return "", ""
			}
		} else {
			candidates = plan.history().keys
		}
	} else {
		transcript := plan.history()
		if transcript.lookupTruncated {
			return "transcript_lookup_limit_exceeded", "history"
		}
		candidates = transcript.keys
	}
	if len(candidates) == 0 {
		return "", ""
	}
	key, err = s.Store.FindSessionBlock(ctx, candidates, now)
	if err != nil {
		slog.Warn("session freeze batch lookup failed", "error", err)
		return "", ""
	}
	if key != "" {
		return key, "history"
	}
	return "", ""
}

func (s *Server) rememberSessionBlock(ctx context.Context, plan sessionBlockPlan, ttl time.Duration) {
	if ttl <= 0 {
		return
	}
	transcript := plan.history()
	keys := make([]string, 0, 4+len(plan.extraKeys))
	if plan.explicit != "" {
		keys = append(keys, plan.explicit)
	}
	for _, extra := range plan.extraKeys {
		if extra != "" && !slices.Contains(keys, extra) {
			keys = append(keys, extra)
		}
	}
	if transcript.exact != "" {
		keys = append(keys, transcript.exact)
	}
	if transcript.preLatest != "" && transcript.preLatest != transcript.exact {
		keys = append(keys, transcript.preLatest)
	}
	until := time.Now().UTC().Add(ttl)
	// Write the scope marker only after all exact keys succeed. A scope without
	// its exact blocks could turn a storage failure into a broad overflow block.
	scope := transcript.scope
	writeFailed := false
	for _, key := range keys {
		if key == "" {
			continue
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		if err := s.Store.PutSessionBlock(ctx, key, until); err != nil {
			slog.Warn("session freeze write failed", "error", err)
			writeFailed = true
		}
		cancel()
	}
	if scope != "" && transcript.exact != "" && !writeFailed {
		if lengthStore, ok := s.Store.(SessionBlockLengthStore); ok {
			var lengths []int
			if transcript.exactLen > 0 {
				lengths = append(lengths, transcript.exactLen)
			}
			if transcript.preLatestLen > 0 && transcript.preLatestLen != transcript.exactLen {
				lengths = append(lengths, transcript.preLatestLen)
			}
			if len(lengths) > 0 {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
				if err := lengthStore.PutSessionBlockLengths(ctx, scope, lengths, until); err != nil {
					slog.Warn("session freeze lengths write failed", "error", err)
					writeFailed = true
				}
				cancel()
			}
		}
		if !writeFailed {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			if err := s.Store.PutSessionBlock(ctx, scope, until); err != nil {
				slog.Warn("session freeze scope write failed", "error", err)
			}
			cancel()
		}
	}
}

func requestSession(r *http.Request, bodySession string) string {
	for _, name := range []string{"session-id", "session_id", "X-Session-Id", "X-Claude-Code-Session-Id", "conversation_id", "X-Session-Affinity", "X-OpenCode-Session", "X-Conversation-ID"} {
		if value := sanitizeSessionID(r.Header.Get(name)); value != "" {
			return value
		}
	}
	return sanitizeSessionID(bodySession)
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
