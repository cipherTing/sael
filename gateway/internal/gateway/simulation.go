package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cipherTing/sael/gateway/internal/policy"
	"github.com/cipherTing/sael/gateway/internal/protocol"
)

type rawJSONInput string

func (r *rawJSONInput) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*r = ""
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*r = rawJSONInput(s)
		return nil
	}
	*r = rawJSONInput(string(trimmed))
	return nil
}

func protocolPathForEndpoint(endpoint string) string {
	switch endpoint {
	case "openai_chat":
		return "/v1/chat/completions"
	case "openai_responses":
		return "/v1/responses"
	case "anthropic":
		return "/v1/messages"
	case "openai_images", "openai_images_generations":
		return "/v1/images/generations"
	case "openai_images_edits":
		return "/v1/images/edits"
	case "openai_images_variations":
		return "/v1/images/variations"
	case "gemini":
		return "/v1beta/models/gemini-2.5-pro:generateContent"
	default:
		return "/v1/chat/completions"
	}
}

func applyReviewAPISimulationScope(p policy.Policy, endpoint string) policy.Policy {
	scenes := append([]policy.Scene(nil), p.Scenes...)
	for i := range scenes {
		if endpoint == "" {
			scenes[i].Endpoints = nil
		}
		scenes[i].Models = nil
	}
	p.Scenes = scenes
	return p
}

type simulationTurnResult struct {
	Turn           int                 `json:"turn"`
	Text           string              `json:"text"`
	Folded         bool                `json:"folded"`
	OriginalChars  int                 `json:"original_chars"`
	OmittedChars   int                 `json:"omitted_chars"`
	SessionBlocked bool                `json:"session_blocked"`
	Decision       policy.Decision     `json:"decision"`
	Trace          []policy.SceneTrace `json:"trace"`
	Scores         []policy.Answer     `json:"scores"`
	ClassifierMS   int64               `json:"classifier_ms"`
}

func (s *Server) testPolicy(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Text          string          `json:"text"`
		RawJSON       rawJSONInput    `json:"raw_json,omitempty"`
		ContentType   string          `json:"content_type,omitempty"`
		Mode          string          `json:"mode,omitempty"`
		SessionTurns  []string        `json:"session_turns,omitempty"`
		Endpoint      string          `json:"endpoint"`
		Model         string          `json:"model"`
		Policy        *policy.Policy  `json:"policy,omitempty"`
		ComparePolicy *policy.Policy  `json:"compare_policy,omitempty"`
		Scores        []policy.Answer `json:"scores,omitempty"`
		Connection    *JevConfig      `json:"connection,omitempty"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&input); err != nil {
		writeDecodeError(w, r, err, "测试参数格式错误")
		return
	}

	mode := strings.TrimSpace(input.Mode)
	if mode == "" {
		mode = "gateway"
	}
	if mode != "gateway" && mode != "review_api" {
		http.Error(w, "模拟模式无效", http.StatusBadRequest)
		return
	}
	if len(input.SessionTurns) > 20 {
		http.Error(w, "多轮仿真最多支持 20 轮对话", http.StatusBadRequest)
		return
	}

	input.Endpoint = strings.TrimSpace(input.Endpoint)
	if mode == "gateway" {
		if input.Endpoint == "" {
			input.Endpoint = "openai_chat"
		}
		if !protocol.Monitored(input.Endpoint) {
			http.Error(w, "请选择有效端点", http.StatusBadRequest)
			return
		}
	} else {
		if input.Endpoint != "" && !protocol.Monitored(input.Endpoint) {
			http.Error(w, "请选择有效端点", http.StatusBadRequest)
			return
		}
		input.Model = ""
	}

	hasRawJSON := strings.TrimSpace(string(input.RawJSON)) != ""
	var extractedText string
	var hasNonText bool
	if hasRawJSON {
		contentType := strings.TrimSpace(input.ContentType)
		if contentType == "" {
			contentType = "application/json"
		}
		extractEndpoint := input.Endpoint
		if extractEndpoint == "" {
			extractEndpoint = "openai_chat"
		}
		meta, err := protocol.ExtractWithContentType(protocolPathForEndpoint(extractEndpoint), contentType, []byte(input.RawJSON))
		if err != nil {
			http.Error(w, "无法从原始请求体提取用户输入: "+err.Error(), http.StatusBadRequest)
			return
		}
		extractedText = meta.Text
		hasNonText = meta.HasNonText
		if mode == "gateway" && input.Model == "" && meta.Model != "" {
			input.Model = meta.Model
		}
		if strings.TrimSpace(input.Text) == "" {
			input.Text = extractedText
		}
	}

	p, err := s.Store.Policy(r.Context())
	if err != nil {
		http.Error(w, "策略暂不可用", http.StatusServiceUnavailable)
		return
	}
	if input.Policy != nil {
		p = *input.Policy
	}
	p.Enabled = len(p.Scenes) > 0
	if err := policy.Validate(p); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if mode == "review_api" {
		p = applyReviewAPISimulationScope(p, input.Endpoint)
	}

	required := policy.RequiredQuestions(p, input.Endpoint, input.Model)
	if len(p.Scenes) == 0 && input.ComparePolicy == nil {
		for _, question := range policy.Questions {
			required = append(required, question.Key)
		}
	}
	if input.ComparePolicy != nil {
		comparePolicy := *input.ComparePolicy
		if err := policy.Validate(comparePolicy); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if mode == "review_api" {
			comparePolicy = applyReviewAPISimulationScope(comparePolicy, input.Endpoint)
		}
		needed := make(map[string]bool, len(required))
		for _, key := range required {
			needed[key] = true
		}
		for _, key := range policy.RequiredQuestions(comparePolicy, input.Endpoint, input.Model) {
			needed[key] = true
		}
		required = nil
		for _, question := range policy.Questions {
			if needed[question.Key] {
				required = append(required, question.Key)
			}
		}
	}

	resolveSettings := func() (JevConfig, int, string) {
		settings, jevErr := s.Store.Jev(r.Context())
		if jevErr != nil {
			return JevConfig{}, http.StatusServiceUnavailable, "Jev 配置暂不可用"
		}
		if input.Connection != nil {
			next := *input.Connection
			next.BaseURL = strings.TrimSpace(next.BaseURL)
			next.Model = strings.TrimSpace(next.Model)
			if strings.TrimSpace(next.APIKey) == "" {
				// CRITICAL SECURITY INVARIANT: Never inject saved production APIKey
				// when testing a draft base_url that differs from the saved URL.
				savedBase := strings.TrimRight(strings.TrimSpace(settings.BaseURL), "/")
				draftBase := strings.TrimRight(next.BaseURL, "/")
				if draftBase != savedBase {
					return JevConfig{}, http.StatusBadRequest, "修改分类器地址时必须显式提供 API Key"
				}
				next.APIKey = settings.APIKey
			}
			if next.TimeoutMS == 0 {
				next.TimeoutMS = int(settings.timeout().Milliseconds())
			}
			if next.MaxInputChars == 0 {
				next.MaxInputChars = settings.inputLimit()
			}
			settings = next
		}
		if err := settings.validate(); err != nil {
			return JevConfig{}, http.StatusBadRequest, err.Error()
		}
		return settings, 0, ""
	}

	classifyText := func(text string, settings JevConfig) ([]policy.Answer, FoldResult, int64, int, string) {
		foldRes := FoldHeadTail(text, settings.inputLimit())
		ctx, cancel := context.WithTimeout(r.Context(), settings.timeout())
		defer cancel()
		started := time.Now()
		var scores []policy.Answer
		var clsErr error
		selectedResponse := false
		if configured, ok := s.Classifier.(configuredClassifier); ok {
			selectedResponse = true
			scores, clsErr = configured.CheckConfigured(ctx, foldRes.Text, settings, required)
		} else {
			scores, clsErr = s.Classifier.Check(ctx, foldRes.Text)
		}
		elapsed := time.Since(started).Milliseconds()
		if clsErr == nil {
			if selectedResponse {
				clsErr = policy.ValidateAnswersFor(scores, required)
			} else {
				clsErr = policy.ValidateAnswers(scores)
			}
			if clsErr != nil {
				clsErr = fmt.Errorf("%w: %w", ErrInvalidClassifierResponse, clsErr)
			}
		}
		// Draft connection checks must not replace the saved connection's runtime state.
		if input.Connection == nil && !errors.Is(r.Context().Err(), context.Canceled) {
			s.recordClassifierLatency(elapsed)
			s.markClassifier(clsErr, errors.Is(ctx.Err(), context.DeadlineExceeded))
		}
		if clsErr != nil {
			if r.Context().Err() != nil {
				return nil, foldRes, elapsed, -1, ""
			}
			if errors.Is(ctx.Err(), context.DeadlineExceeded) || isTimeoutErr(clsErr) {
				return nil, foldRes, elapsed, http.StatusGatewayTimeout, "Jev 测试超时"
			}
			return nil, foldRes, elapsed, http.StatusBadGateway, "Jev 测试失败，请检查连接和返回结果"
		}
		return scores, foldRes, elapsed, 0, ""
	}

	// Multi-turn session freeze simulation path
	if len(input.SessionTurns) > 0 && input.Scores == nil {
		turns := make([]string, 0, len(input.SessionTurns))
		for _, turn := range input.SessionTurns {
			if strings.TrimSpace(turn) != "" {
				turns = append(turns, turn)
			}
		}
		if len(turns) == 0 {
			http.Error(w, "请输入测试文本", http.StatusBadRequest)
			return
		}
		var settings JevConfig
		if len(required) > 0 {
			var status int
			var msg string
			settings, status, msg = resolveSettings()
			if status != 0 {
				http.Error(w, msg, status)
				return
			}
		}
		results := make([]simulationTurnResult, 0, len(turns))
		var totalElapsed int64
		var lastScores []policy.Answer
		var lastDecision policy.Decision
		var lastTrace []policy.SceneTrace
		var lastFold FoldResult
		sessionWouldBlock := false

		for i, turnText := range turns {
			if sessionWouldBlock {
				blockedDecision := policy.Decision{Action: policy.Block, Reason: "session_blocked", Hits: []policy.Hit{}}
				results = append(results, simulationTurnResult{
					Turn:           i + 1,
					Text:           turnText,
					OriginalChars:  utf8.RuneCountInString(turnText),
					SessionBlocked: true,
					Decision:       blockedDecision,
					Trace:          []policy.SceneTrace{},
					Scores:         []policy.Answer{},
				})
				lastDecision = blockedDecision
				continue
			}
			if len(required) == 0 {
				d, tr, _ := policy.EvaluateDetailed(p, nil, input.Endpoint, input.Model)
				results = append(results, simulationTurnResult{
					Turn:          i + 1,
					Text:          turnText,
					OriginalChars: utf8.RuneCountInString(turnText),
					Decision:      d,
					Trace:         tr,
					Scores:        []policy.Answer{},
				})
				lastDecision, lastTrace = d, tr
				continue
			}
			turnScores, foldRes, elapsed, errStatus, errMsg := classifyText(turnText, settings)
			if errStatus == -1 {
				abortCanceledRequest(w, r)
				return
			}
			if errStatus != 0 {
				http.Error(w, errMsg, errStatus)
				return
			}
			d, tr, evalErr := policy.EvaluateDetailed(p, turnScores, input.Endpoint, input.Model)
			if evalErr != nil {
				http.Error(w, evalErr.Error(), http.StatusBadRequest)
				return
			}
			totalElapsed += elapsed
			lastScores, lastDecision, lastTrace, lastFold = turnScores, d, tr, foldRes
			if mode != "review_api" && winningSceneFreezeTTL(p, d) > 0 {
				sessionWouldBlock = true
			}
			results = append(results, simulationTurnResult{
				Turn:          i + 1,
				Text:          turnText,
				Folded:        foldRes.Folded,
				OriginalChars: foldRes.OriginalChars,
				OmittedChars:  foldRes.OmittedChars,
				Decision:      d,
				Trace:         tr,
				Scores:        turnScores,
				ClassifierMS:  elapsed,
			})
		}
		if lastScores == nil {
			lastScores = []policy.Answer{}
		}
		if lastTrace == nil {
			lastTrace = []policy.SceneTrace{}
		}
		resp := map[string]any{
			"scores":              lastScores,
			"decision":            lastDecision,
			"trace":               lastTrace,
			"policy_ready":        len(p.Scenes) > 0,
			"classifier_ms":       totalElapsed,
			"folded":              lastFold.Folded,
			"original_chars":      lastFold.OriginalChars,
			"omitted_chars":       lastFold.OmittedChars,
			"session_would_block": sessionWouldBlock,
			"turn_results":        results,
		}
		if hasRawJSON {
			resp["extracted_text"] = extractedText
			resp["has_non_text_input"] = hasNonText
		}
		writeJSON(w, resp)
		return
	}

	scores := input.Scores
	var elapsed int64
	var foldRes FoldResult
	if scores == nil {
		if strings.TrimSpace(input.Text) == "" {
			if hasRawJSON {
				writeJSON(w, map[string]any{
					"extracted_text":      extractedText,
					"has_non_text_input":  hasNonText,
					"scores":              []policy.Answer{},
					"decision":            policy.Decision{Action: policy.Allow, Hits: []policy.Hit{}},
					"trace":               []policy.SceneTrace{},
					"policy_ready":        len(p.Scenes) > 0,
					"classifier_ms":       0,
					"folded":              false,
					"original_chars":      0,
					"omitted_chars":       0,
					"session_would_block": false,
				})
				return
			}
			http.Error(w, "请输入测试文本", http.StatusBadRequest)
			return
		}
		if len(required) == 0 {
			decision, trace, _ := policy.EvaluateDetailed(p, nil, input.Endpoint, input.Model)
			resp := map[string]any{
				"scores":              []policy.Answer{},
				"decision":            decision,
				"trace":               trace,
				"policy_ready":        true,
				"classifier_ms":       0,
				"folded":              false,
				"original_chars":      utf8.RuneCountInString(input.Text),
				"omitted_chars":       0,
				"session_would_block": false,
			}
			if hasRawJSON {
				resp["extracted_text"] = extractedText
				resp["has_non_text_input"] = hasNonText
			}
			writeJSON(w, resp)
			return
		}
		settings, status, msg := resolveSettings()
		if status != 0 {
			http.Error(w, msg, status)
			return
		}
		var errStatus int
		var errMsg string
		scores, foldRes, elapsed, errStatus, errMsg = classifyText(input.Text, settings)
		if errStatus == -1 {
			abortCanceledRequest(w, r)
			return
		}
		if errStatus != 0 {
			http.Error(w, errMsg, errStatus)
			return
		}
	} else if _, _, err := policy.EvaluateDetailed(p, scores, input.Endpoint, input.Model); err != nil {
		http.Error(w, "审核分数不完整或超出范围", http.StatusBadRequest)
		return
	}
	decision, trace, err := policy.EvaluateDetailed(p, scores, input.Endpoint, input.Model)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	sessionWouldBlock := mode != "review_api" && winningSceneFreezeTTL(p, decision) > 0
	resp := map[string]any{
		"scores":              scores,
		"decision":            decision,
		"trace":               trace,
		"policy_ready":        len(p.Scenes) > 0,
		"classifier_ms":       elapsed,
		"folded":              foldRes.Folded,
		"original_chars":      foldRes.OriginalChars,
		"omitted_chars":       foldRes.OmittedChars,
		"session_would_block": sessionWouldBlock,
	}
	if hasRawJSON {
		resp["extracted_text"] = extractedText
		resp["has_non_text_input"] = hasNonText
	}
	writeJSON(w, resp)
}
