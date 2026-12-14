package protocol

import (
	"encoding/json"
	"regexp"
	"strings"
)

// Parameters is a fixed allowlist of inbound options; it never includes histories or arbitrary metadata.
type Parameters struct {
	ReasoningEffort     string   `json:"reasoning_effort,omitempty"`
	ServiceTier         string   `json:"service_tier,omitempty"`
	MaxTokens           *int64   `json:"max_tokens,omitempty"`
	MaxCompletionTokens *int64   `json:"max_completion_tokens,omitempty"`
	MaxOutputTokens     *int64   `json:"max_output_tokens,omitempty"`
	Temperature         *float64 `json:"temperature,omitempty"`
	TopP                *float64 `json:"top_p,omitempty"`
	Seed                *int64   `json:"seed,omitempty"`
	ToolCount           int      `json:"tool_count,omitempty"`
	ToolChoice          string   `json:"tool_choice,omitempty"`
	ResponseFormat      string   `json:"response_format,omitempty"`
	ThinkingType        string   `json:"thinking_type,omitempty"`
	ThinkingBudget      *int64   `json:"thinking_budget,omitempty"`
	PreviousResponseID  string   `json:"previous_response_id,omitempty"`
	ConversationID      string   `json:"conversation_id,omitempty"`
	ImageSize           string   `json:"image_size,omitempty"`
	ImageQuality        string   `json:"image_quality,omitempty"`
	ImageCount          *int64   `json:"image_count,omitempty"`
	ImageOutputFormat   string   `json:"image_output_format,omitempty"`
}

func extractParametersParsed(path string, parsed *ParsedJSON) Parameters {
	var p Parameters
	if parsed == nil || !parsed.isObject {
		return p
	}
	// Decode each optional field separately: logging must not reject an otherwise forwardable body.
	if raw, ok := parsed.Raw(FieldServiceTier); ok {
		p.ServiceTier, _ = DecodeJSONString(raw)
	}
	if raw, ok := parsed.Raw(FieldTemperature); ok {
		p.Temperature = optionalNumber[float64](raw)
	}
	if raw, ok := parsed.Raw(FieldTopP); ok {
		p.TopP = optionalNumber[float64](raw)
	}
	if raw, ok := parsed.Raw(FieldTools); ok {
		p.ToolCount = countArrayElements(raw)
	}
	if raw, ok := parsed.Raw(FieldToolChoice); ok {
		if len(raw) > 0 && raw[0] == '"' {
			p.ToolChoice, _ = DecodeJSONString(raw)
		} else if len(raw) > 0 && raw[0] == '{' {
			var choice struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(raw, &choice) == nil {
				p.ToolChoice = choice.Type
			}
		}
	}
	switch Name(path) {
	case "openai_chat":
		if raw, ok := parsed.Raw(FieldReasoningEffort); ok {
			p.ReasoningEffort, _ = DecodeJSONString(raw)
		}
		if raw, ok := parsed.Raw(FieldMaxTokens); ok {
			p.MaxTokens = optionalNumber[int64](raw)
		}
		if raw, ok := parsed.Raw(FieldMaxCompletionTokens); ok {
			p.MaxCompletionTokens = optionalNumber[int64](raw)
		}
		if raw, ok := parsed.Raw(FieldSeed); ok {
			p.Seed = optionalNumber[int64](raw)
		}
		if raw, ok := parsed.Raw(FieldResponseFormat); ok {
			var format struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(raw, &format) == nil {
				p.ResponseFormat = format.Type
			}
		}
	case "openai_responses":
		if raw, ok := parsed.Raw(FieldReasoning); ok {
			var reasoning struct {
				Effort string `json:"effort"`
			}
			if json.Unmarshal(raw, &reasoning) == nil {
				p.ReasoningEffort = reasoning.Effort
			}
		}
		if raw, ok := parsed.Raw(FieldMaxOutputTokens); ok {
			p.MaxOutputTokens = optionalNumber[int64](raw)
		}
		if raw, ok := parsed.Raw(FieldPreviousResponseID); ok {
			p.PreviousResponseID, _ = DecodeJSONString(raw)
		}
		if raw, ok := parsed.Raw(FieldConversation); ok {
			if len(raw) > 0 && raw[0] == '"' {
				p.ConversationID, _ = DecodeJSONString(raw)
			} else if len(raw) > 0 && raw[0] == '{' {
				var conv struct {
					ID string `json:"id"`
				}
				if json.Unmarshal(raw, &conv) == nil {
					p.ConversationID = conv.ID
				}
			}
		}
		if raw, ok := parsed.Raw(FieldText); ok {
			var text struct {
				Format struct {
					Type string `json:"type"`
				} `json:"format"`
			}
			if json.Unmarshal(raw, &text) == nil {
				p.ResponseFormat = text.Format.Type
			}
		}
	case "anthropic":
		if raw, ok := parsed.Raw(FieldMaxTokens); ok {
			p.MaxTokens = optionalNumber[int64](raw)
		}
		if raw, ok := parsed.Raw(FieldThinking); ok {
			var thinking struct {
				Type   string          `json:"type"`
				Budget json.RawMessage `json:"budget_tokens"`
			}
			if json.Unmarshal(raw, &thinking) == nil {
				p.ThinkingType = thinking.Type
				if len(thinking.Budget) > 0 {
					p.ThinkingBudget = optionalNumber[int64](thinking.Budget)
				}
			}
		}
		if raw, ok := parsed.Raw(FieldOutputConfig); ok {
			var output struct {
				Effort string `json:"effort"`
			}
			if json.Unmarshal(raw, &output) == nil {
				p.ReasoningEffort = output.Effort
			}
		}
	case "openai_images_generations", "openai_images_edits":
		if raw, ok := parsed.Raw(FieldSize); ok {
			p.ImageSize, _ = DecodeJSONString(raw)
		}
		if raw, ok := parsed.Raw(FieldQuality); ok {
			p.ImageQuality, _ = DecodeJSONString(raw)
		}
		if raw, ok := parsed.Raw(FieldN); ok {
			p.ImageCount = optionalNumber[int64](raw)
		}
		if raw, ok := parsed.Raw(FieldOutputFormat); ok {
			p.ImageOutputFormat, _ = DecodeJSONString(raw)
		}
	case "gemini":
		if raw, ok := parsed.Raw(FieldGenerationConfig); ok {
			var cfg struct {
				Temperature        json.RawMessage `json:"temperature"`
				TopP               json.RawMessage `json:"topP"`
				TopPSnake          json.RawMessage `json:"top_p"`
				MaxOutputTokens    json.RawMessage `json:"maxOutputTokens"`
				MaxOutputTokensSnk json.RawMessage `json:"max_output_tokens"`
				ThinkingConfig     json.RawMessage `json:"thinkingConfig"`
				ThinkingConfigSnk  json.RawMessage `json:"thinking_config"`
			}
			if json.Unmarshal(raw, &cfg) == nil {
				if len(cfg.Temperature) > 0 {
					p.Temperature = optionalNumber[float64](cfg.Temperature)
				}
				if len(cfg.TopP) > 0 {
					p.TopP = optionalNumber[float64](cfg.TopP)
				} else if len(cfg.TopPSnake) > 0 {
					p.TopP = optionalNumber[float64](cfg.TopPSnake)
				}
				if len(cfg.MaxOutputTokens) > 0 {
					p.MaxOutputTokens = optionalNumber[int64](cfg.MaxOutputTokens)
				} else if len(cfg.MaxOutputTokensSnk) > 0 {
					p.MaxOutputTokens = optionalNumber[int64](cfg.MaxOutputTokensSnk)
				}
				tcRaw := cfg.ThinkingConfig
				if len(tcRaw) == 0 {
					tcRaw = cfg.ThinkingConfigSnk
				}
				if len(tcRaw) > 0 {
					var tc struct {
						ThinkingBudget    json.RawMessage `json:"thinkingBudget"`
						ThinkingBudgetSnk json.RawMessage `json:"thinking_budget"`
						ThinkingLevel     string          `json:"thinkingLevel"`
						ThinkingLevelSnk  string          `json:"thinking_level"`
					}
					if json.Unmarshal(tcRaw, &tc) == nil {
						if len(tc.ThinkingBudget) > 0 {
							p.ThinkingBudget = optionalNumber[int64](tc.ThinkingBudget)
						} else if len(tc.ThinkingBudgetSnk) > 0 {
							p.ThinkingBudget = optionalNumber[int64](tc.ThinkingBudgetSnk)
						}
						if level := strings.TrimSpace(tc.ThinkingLevel); level != "" {
							p.ReasoningEffort = level
						} else if level := strings.TrimSpace(tc.ThinkingLevelSnk); level != "" {
							p.ReasoningEffort = level
						}
					}
				}
			}
		}
	}
	return p
}

var claudeSession = regexp.MustCompile(`_session_([a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12})$`)

// AnthropicSessionID extracts the session identifier from Anthropic request metadata.
func AnthropicSessionID(raw json.RawMessage) string {
	var metadata struct {
		UserID string `json:"user_id"`
	}
	if json.Unmarshal(raw, &metadata) != nil {
		return ""
	}
	var identity struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal([]byte(metadata.UserID), &identity) == nil {
		return strings.TrimSpace(identity.SessionID)
	}
	if match := claudeSession.FindStringSubmatch(metadata.UserID); len(match) == 2 {
		return match[1]
	}
	return ""
}

func optionalNumber[T int64 | float64](raw json.RawMessage) *T {
	var value *T
	if json.Unmarshal(raw, &value) != nil {
		return nil
	}
	return value
}
