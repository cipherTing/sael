package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"unsafe"

	"github.com/cipherTing/sael/gateway/internal/policy"
)

// ReviewCache contains condition predicates only; request identity and actions remain live.
type ReviewCache interface {
	Lookup(context.Context, []string) (map[string]bool, error)
	Save(context.Context, map[string]bool) error
}

// ReviewCacheConfig controls verdict retention and disposable Redis capacity.
type ReviewCacheConfig struct {
	TTLDays  int   `json:"ttl_days"`
	MaxBytes int64 `json:"max_bytes"`
}

// Validate checks cache retention and capacity bounds.
func (c ReviewCacheConfig) Validate() error {
	if c.TTLDays < 1 || c.TTLDays > 3650 || c.MaxBytes < 1<<20 || c.MaxBytes > 1<<40 {
		return errors.New("有效期须为 1–3650 天，容量须为 1 MiB–1 TiB")
	}
	return nil
}

// ReviewCacheStatus combines saved settings, live memory usage and reuse counts.
type ReviewCacheStatus struct {
	ReviewCacheConfig
	Available         bool  `json:"available"`
	UsedBytes         int64 `json:"used_bytes"`
	EffectiveMaxBytes int64 `json:"effective_max_bytes"`
	Entries           int64 `json:"entries"`
	Lookups           int64 `json:"lookups"`
	Hits              int64 `json:"hits"`
}

// ReviewCacheAdmin exposes cache settings and operational statistics.
type ReviewCacheAdmin interface {
	Status(context.Context) (ReviewCacheStatus, error)
	Configure(context.Context, ReviewCacheConfig) error
}

func sha256JSON(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func hashReviewText(text string) string {
	var data []byte
	if len(text) > 0 {
		data = unsafe.Slice(unsafe.StringData(text), len(text))
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// classifierCacheHash hashes only the semantic classifier identity (normalized
// BaseURL and Model), excluding operational settings like UpdatedAt, TimeoutMS,
// MaxInputChars, and APIKey.
func classifierCacheHash(c JevConfig) string {
	return sha256JSON(struct {
		BaseURL string `json:"base_url"`
		Model   string `json:"model"`
	}{
		BaseURL: strings.TrimRight(strings.TrimSpace(c.BaseURL), "/"),
		Model:   strings.TrimSpace(c.Model),
	})
}

func conditionCacheKeyWithHashes(classifierHash string, condition policy.Condition, textHash string) string {
	var qDef policy.Question
	for _, q := range policy.Questions {
		if q.Key == condition.Question {
			qDef = q
			break
		}
	}
	condHash := sha256JSON(struct {
		Question  policy.Question     `json:"question"`
		Condition policy.ConditionKey `json:"condition"`
	}{
		Question:  qDef,
		Condition: condition.Key(),
	})
	return "sael:review:v2:" + classifierHash + ":" + condHash + ":" + textHash
}

func conditionCacheKey(c JevConfig, condition policy.Condition, text string) string {
	return conditionCacheKeyWithHashes(classifierCacheHash(c), condition, hashReviewText(text))
}
