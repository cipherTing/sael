package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hash"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cipherTing/sael/gateway/internal/privacy"
	"github.com/cipherTing/sael/gateway/internal/protocol"
)

const (
	maxTranscriptLookupKeys      = 256
	maxWSTranscriptItems         = 256
	maxWSTranscriptBytes         = 1 << 20
	maxAsyncTranscriptCloneBytes = 1 << 20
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
	detach     func(maxCloneBytes int) func() transcriptPlan
}

func transcriptFieldsForProtocol(protocolName string) (seqField, instrField protocol.FieldID) {
	switch protocolName {
	case "openai_responses":
		return protocol.FieldInput, protocol.FieldInstructions
	case "gemini":
		return protocol.FieldContents, protocol.FieldSystemInstruction
	default:
		return protocol.FieldMessages, protocol.FieldInstructions
	}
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
		seqField, instrField := transcriptFieldsForProtocol(protocolName)
		rawInstr, hasInstr := parsed.Raw(instrField)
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
			plan.detach = func(maxCloneBytes int) func() transcriptPlan {
				if maxCloneBytes <= 0 || len(rawSeq)+len(rawInstr) > maxCloneBytes {
					return nil
				}
				clonedSeq := slices.Clone(rawSeq)
				var clonedInstr json.RawMessage
				if hasInstr {
					clonedInstr = slices.Clone(rawInstr)
				}
				return sync.OnceValue(func() transcriptPlan {
					seq, ok := transcriptSequenceFromRaw(protocolName, clonedSeq)
					if !ok || len(seq) == 0 {
						return transcriptPlan{scope: scope}
					}
					transcript := transcriptBlockPlanFromSequence(credential, protocolName, clonedInstr, hasInstr, seq)
					transcript.scope = scope
					return transcript
				})
			}
		}
	}
	return plan
}

// detachForAsync strips closures that pin large HTTP request bodies before
// handing a sessionBlockPlan to an asynchronous non-blocking review goroutine.
func (p sessionBlockPlan) detachForAsync(hasSessionSource bool) sessionBlockPlan {
	out := p
	out.keysAt = nil
	detach := out.detach
	out.detach = nil
	if hasSessionSource || out.explicit != "" {
		out.derive = nil
		return out
	}
	if detach != nil {
		out.derive = detach(maxAsyncTranscriptCloneBytes)
	}
	return out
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
	seqField, instrField := transcriptFieldsForProtocol(protocolName)
	rawSeq, hasSeq := parsed.Raw(seqField)
	if !hasSeq {
		return nil, false, nil, false
	}
	seq, seqOK := transcriptSequenceFromRaw(protocolName, rawSeq)
	if !seqOK || len(seq) == 0 {
		return nil, false, nil, false
	}
	instr, hasInstr := parsed.Raw(instrField)
	return instr, hasInstr, seq, true
}

var transcriptInstructionsPrefix = []byte("|instructions=")

func isBlankJSONString(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '"' || trimmed[len(trimmed)-1] != '"' {
		return false
	}
	text, err := protocol.DecodeJSONString(trimmed)
	return err == nil && strings.TrimSpace(text) == ""
}

func writeTranscriptSeed(cw *canonicalHashWriter, h hash.Hash, credential, protocolName string, instructions json.RawMessage, hasInstructions bool) bool {
	credential = strings.TrimSpace(credential)
	if credential == "" {
		return false
	}
	cw.writeString("sael-transcript:v1|credential=")
	cw.writeString(credential)
	cw.writeString("|protocol=")
	cw.writeString(protocolName)
	cw.flush()
	if hasInstructions && len(instructions) > 0 && !isBlankJSONString(instructions) {
		cw.writeCanonicalWithHashFallback(h, transcriptInstructionsPrefix, instructions)
	}
	return true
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
	if len(sequence) == 0 {
		return transcriptPlan{}
	}
	h := sha256.New()
	var cw canonicalHashWriter
	cw.init(h)
	if !writeTranscriptSeed(&cw, h, credential, protocolName, instructions, hasInstructions) {
		return transcriptPlan{}
	}
	plan := transcriptPlan{keys: make([]string, 0, minInt(len(sequence), maxTranscriptLookupKeys))}
	hasModelItem := false
	last := ""
	itemLen := 0
	var sumBuf [sha256.Size]byte
	for _, item := range sequence {
		if len(bytes.TrimSpace(item)) == 0 {
			continue
		}
		if startsUserTurn(item) && hasModelItem && last != "" {
			plan.preLatest = last
			plan.preLatestLen = itemLen
		}
		cw.writeCanonicalWithHashFallback(h, transcriptItemPrefix, item)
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
	h := sha256.New()
	var cw canonicalHashWriter
	cw.init(h)
	if !writeTranscriptSeed(&cw, h, credential, protocolName, instructions, hasInstructions) {
		return nil
	}
	maxLength := targets[len(targets)-1]
	keys := make([]string, 0, minInt(len(targets), len(sequence)))
	targetIdx := 0
	itemLen := 0
	var sumBuf [sha256.Size]byte
	for _, item := range sequence {
		if len(bytes.TrimSpace(item)) == 0 {
			continue
		}
		cw.writeCanonicalWithHashFallback(h, transcriptItemPrefix, item)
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
		return protocol.SplitJSONArray(trimmed)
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

func matchObjectKeyCI(rawKey []byte, complexKey bool, target string) (matched, exact bool) {
	if !complexKey {
		inner := rawKey[1 : len(rawKey)-1]
		if len(inner) != len(target) {
			return false, false
		}
		exact = true
		for i := 0; i < len(inner); i++ {
			a, b := inner[i], target[i]
			if a == b {
				continue
			}
			exact = false
			if a >= 'A' && a <= 'Z' {
				a += 'a' - 'A'
			}
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if a != b {
				return false, false
			}
		}
		return true, exact
	}
	decoded, err := protocol.DecodeJSONString(rawKey)
	if err != nil {
		return false, false
	}
	if decoded == target {
		return true, true
	}
	return strings.EqualFold(decoded, target), false
}

func jsonStringMatchesFold(raw []byte, targets ...string) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '"' || trimmed[len(trimmed)-1] != '"' {
		return false
	}
	inner := trimmed[1 : len(trimmed)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		asciiOnly := true
		for _, c := range inner {
			if c >= 0x80 {
				asciiOnly = false
				break
			}
		}
		if asciiOnly {
			s := bytes.TrimSpace(inner)
			for _, t := range targets {
				if len(s) != len(t) {
					continue
				}
				match := true
				for i := 0; i < len(s); i++ {
					a, b := s[i], t[i]
					if a >= 'A' && a <= 'Z' {
						a += 'a' - 'A'
					}
					if b >= 'A' && b <= 'Z' {
						b += 'a' - 'A'
					}
					if a != b {
						match = false
						break
					}
				}
				if match {
					return true
				}
			}
			return false
		}
	}
	decoded, err := protocol.DecodeJSONString(trimmed)
	if err != nil {
		return false
	}
	val := strings.TrimSpace(decoded)
	for _, t := range targets {
		if strings.EqualFold(val, t) {
			return true
		}
	}
	return false
}

func geminiPartsHasUserContent(partsRaw []byte) (hasUser, validArr bool) {
	validArr = protocol.ForEachJSONArrayElement(partsRaw, func(part []byte) bool {
		trimmed := bytes.TrimSpace(part)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			hasUser = true
			return false
		}
		var hasFuncResp, hasOther bool
		ok := protocol.ForEachJSONObjectField(trimmed, func(keyRaw []byte, complexKey bool, _ []byte) bool {
			if m1, _ := matchObjectKeyCI(keyRaw, complexKey, "functionResponse"); m1 {
				hasFuncResp = true
				return true
			}
			if m2, _ := matchObjectKeyCI(keyRaw, complexKey, "function_response"); m2 {
				hasFuncResp = true
				return true
			}
			hasOther = true
			return false
		})
		if !ok || !hasFuncResp || hasOther {
			hasUser = true
			return false
		}
		return true
	})
	return hasUser, validArr
}

func startsUserTurn(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	var (
		roleRaw, typeRaw, contentRaw, partsRaw       []byte
		roleExact, typeExact, contentExact, partExct bool
	)
	if !protocol.ForEachJSONObjectField(trimmed, func(keyRaw []byte, complexKey bool, valRaw []byte) bool {
		if m, ex := matchObjectKeyCI(keyRaw, complexKey, "role"); m && (ex || !roleExact) {
			roleRaw, roleExact = valRaw, ex || roleExact
		} else if m, ex := matchObjectKeyCI(keyRaw, complexKey, "type"); m && (ex || !typeExact) {
			typeRaw, typeExact = valRaw, ex || typeExact
		} else if m, ex := matchObjectKeyCI(keyRaw, complexKey, "content"); m && (ex || !contentExact) {
			contentRaw, contentExact = valRaw, ex || contentExact
		} else if m, ex := matchObjectKeyCI(keyRaw, complexKey, "parts"); m && (ex || !partExct) {
			partsRaw, partExct = valRaw, ex || partExct
		}
		return true
	}) {
		return false
	}
	if jsonStringMatchesFold(roleRaw, "user") {
		if len(contentRaw) > 0 && contentRaw[0] == '[' {
			foundUser := false
			validArr := protocol.ForEachJSONArrayElement(contentRaw, func(part []byte) bool {
				p := bytes.TrimSpace(part)
				if len(p) == 0 || p[0] != '{' {
					foundUser = true
					return false
				}
				if _, isToolOut := protocol.PeekTopLevelStringFold(p, "type", "tool_result", "function_call_output", "custom_tool_call_output", "computer_call_output"); isToolOut {
					return true
				}
				foundUser = true
				return false
			})
			if validArr {
				return foundUser
			}
		}
		if len(partsRaw) > 0 && partsRaw[0] == '[' {
			if hasUser, validArr := geminiPartsHasUserContent(partsRaw); validArr {
				return hasUser
			}
		}
		return true
	}
	// Gemini contents objects may omit "role" (defaulting to user turn) unless
	// all parts are functionResponse / function_response entries.
	if (len(roleRaw) == 0 || jsonStringMatchesFold(roleRaw, "")) && len(partsRaw) > 0 && partsRaw[0] == '[' {
		if hasUser, validArr := geminiPartsHasUserContent(partsRaw); validArr {
			return hasUser
		}
	}
	return jsonStringMatchesFold(typeRaw, "input_text")
}

func isModelGenerated(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	var (
		roleRaw, typeRaw     []byte
		roleExact, typeExact bool
	)
	if !protocol.ForEachJSONObjectField(trimmed, func(keyRaw []byte, complexKey bool, valRaw []byte) bool {
		if m, ex := matchObjectKeyCI(keyRaw, complexKey, "role"); m && (ex || !roleExact) {
			roleRaw, roleExact = valRaw, ex || roleExact
		} else if m, ex := matchObjectKeyCI(keyRaw, complexKey, "type"); m && (ex || !typeExact) {
			typeRaw, typeExact = valRaw, ex || typeExact
		}
		return true
	}) {
		return false
	}
	if jsonStringMatchesFold(roleRaw, "assistant", "model") {
		return true
	}
	return jsonStringMatchesFold(typeRaw, "output_text", "function_call", "tool_call", "custom_tool_call", "computer_call")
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
			if ctx.Err() == nil {
				slog.Warn("explicit session freeze lookup failed", "error", err)
			}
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
		if ctx.Err() == nil {
			slog.Warn("session freeze scope lookup failed", "error", err)
		}
		return "", ""
	}
	if !active {
		return "", ""
	}
	var candidates []string
	if lengthStore, ok := s.Store.(SessionBlockLengthStore); ok && plan.keysAt != nil {
		lengths, err := lengthStore.SessionBlockLengths(ctx, plan.transcript.scope, now)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("session freeze length lookup failed", "error", err)
			}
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
		if ctx.Err() == nil {
			slog.Warn("session freeze batch lookup failed", "error", err)
		}
		return "", ""
	}
	if key != "" {
		return key, "history"
	}
	return "", ""
}

type sessionBlockMetaContext struct {
	SceneID      string
	SceneName    string
	Reason       string
	MaskedKey    string
	SessionID    string
	CredentialID string
}

func (s *Server) rememberSessionBlock(ctx context.Context, plan sessionBlockPlan, ttl time.Duration) {
	s.rememberSessionBlockWithMeta(ctx, plan, ttl, sessionBlockMetaContext{})
}

func (s *Server) rememberSessionBlockWithMeta(ctx context.Context, plan sessionBlockPlan, ttl time.Duration, metaCtx sessionBlockMetaContext) {
	if ttl <= 0 {
		return
	}
	now := time.Now().UTC()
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
	until := now.Add(ttl)
	// Write the scope marker only after all exact keys succeed. A scope without
	// its exact blocks could turn a storage failure into a broad overflow block.
	scope := transcript.scope
	writeFailed := false
	allKeys := make([]string, 0, len(keys)+1)
	for _, key := range keys {
		if key == "" {
			continue
		}
		allKeys = append(allKeys, key)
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
			} else {
				allKeys = append(allKeys, scope)
			}
			cancel()
		}
	}
	if !writeFailed && len(allKeys) > 0 {
		if metaStore, ok := s.Store.(SessionBlockMetaStore); ok {
			primaryID := allKeys[0]
			blockScope := "explicit"
			if plan.explicit != "" {
				primaryID = plan.explicit
				blockScope = "explicit"
			} else if transcript.exact != "" {
				primaryID = transcript.exact
				blockScope = "history"
			}
			sessionID := strings.TrimSpace(metaCtx.SessionID)
			if sessionID == "" {
				sessionID = strings.TrimSpace(plan.sessionID)
			}
			if sessionID != "" {
				sessionID = privacy.RedactText(sessionID)
			}
			credentialID := strings.TrimSpace(metaCtx.CredentialID)
			keyPreview := metaCtx.MaskedKey
			if keyPreview == "" {
				if sessionID != "" {
					keyPreview = shortSessionRef(sessionID)
				} else {
					keyPreview = shortSessionRef(primaryID)
				}
			}
			reason := strings.TrimSpace(metaCtx.Reason)
			if reason == "" {
				reason = "session_blocked"
			}
			meta := SessionBlockMeta{
				ID:           primaryID,
				Scope:        blockScope,
				KeyPreview:   keyPreview,
				SessionID:    sessionID,
				CredentialID: credentialID,
				SceneID:      metaCtx.SceneID,
				SceneName:    metaCtx.SceneName,
				Reason:       reason,
				BlockedAt:    now,
				ExpiresAt:    until,
				KeyCount:     len(allKeys),
				Keys:         allKeys,
			}
			mCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			if err := metaStore.PutSessionBlockMeta(mCtx, meta); err != nil {
				slog.Warn("session freeze metadata write failed", "error", err)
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
