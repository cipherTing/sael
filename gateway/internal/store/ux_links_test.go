package store

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cipherTing/sael/gateway/internal/gateway"
)

func TestBuildEventsWhereReviewAPIKeyID(t *testing.T) {
	since := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	before := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	// 1. Standalone review_api_key_id filter uses $1.
	whereOnly, argsOnly := buildEventsWhere(EventQuery{
		EventFilter: gateway.EventFilter{
			ReviewAPIKeyID: "rak_standalone",
		},
	})
	if !strings.Contains(whereOnly, "body->>'review_api_key_id' = $1") {
		t.Fatalf("standalone review_api_key_id clause = %q, want body->>'review_api_key_id' = $1", whereOnly)
	}
	if len(argsOnly) != 1 || argsOnly[0] != "rak_standalone" {
		t.Fatalf("standalone args = %v, want [rak_standalone]", argsOnly)
	}

	// 2. Combined filters preserve exact positional parameter numbering ($1..$N).
	folded := true
	where, args := buildEventsWhere(EventQuery{
		EventFilter: gateway.EventFilter{
			Since:          since,
			Kind:           "hit",
			RequestSource:  "review_api",
			ReviewAPIKeyID: "rak_combo_42",
			Search:         "needle",
		},
		Transport:  "ws",
		Folded:     &folded,
		BeforeTime: before,
		BeforeID:   "evt-10",
	})

	keyIdx := -1
	for i, arg := range args {
		if s, ok := arg.(string); ok && s == "rak_combo_42" {
			keyIdx = i + 1
			break
		}
	}
	if keyIdx < 1 {
		t.Fatalf("rak_combo_42 missing from args: %v", args)
	}
	wantClause := fmt.Sprintf("body->>'review_api_key_id' = $%d", keyIdx)
	if !strings.Contains(where, wantClause) {
		t.Fatalf("combined where missing %q: %s (args=%v)", wantClause, where, args)
	}
	// Verify every positional placeholder $1..$len(args) is present.
	for i := 1; i <= len(args); i++ {
		ph := fmt.Sprintf("$%d", i)
		if !strings.Contains(where, ph) {
			t.Fatalf("placeholder %s missing in where %q (args=%v)", ph, where, args)
		}
	}
}

func TestSessionBlockRecordFromMetaPreservesCorrelationIDsAndLegacyJSON(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	// 1. New metadata JSON with session_id and credential_id round-trips cleanly.
	meta := SessionBlockMeta{
		ID:           "hash-1",
		Scope:        "explicit",
		KeyPreview:   "sk-ab******cd",
		SessionID:    "sess-corr-1",
		CredentialID: "cred-corr-1",
		SceneID:      "scene-1",
		SceneName:    "Danger",
		Reason:       "block",
		BlockedAt:    now.Add(-time.Minute),
		ExpiresAt:    now.Add(5 * time.Minute),
		Keys:         []string{"hash-1", "scope:s1"},
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	var decoded SessionBlockMeta
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	rec := sessionBlockRecordFromMeta("hash-1", decoded, now)
	if rec.SessionID != "sess-corr-1" || rec.CredentialID != "cred-corr-1" || rec.KeyCount != 2 || rec.TTLRemainingSeconds != 300 {
		t.Fatalf("unexpected converted SessionBlockRecord: %+v", rec)
	}

	// 2. Legacy metadata JSON omitting session_id and credential_id stays backward compatible.
	legacyRaw := `{"id":"hash-legacy","scope":"history","key_preview":"hash-leg...","scene_id":"s2","scene_name":"Legacy","reason":"session_blocked","blocked_at":"2026-12-20T11:55:00Z","expires_at":"2026-12-20T12:10:00Z","key_count":1,"keys":["hash-legacy"]}`
	var legacyMeta SessionBlockMeta
	if err := json.Unmarshal([]byte(legacyRaw), &legacyMeta); err != nil {
		t.Fatalf("legacy unmarshal failed: %v", err)
	}
	legacyRec := sessionBlockRecordFromMeta("hash-legacy", legacyMeta, now)
	if legacyRec.ID != "hash-legacy" || legacyRec.SessionID != "" || legacyRec.CredentialID != "" || legacyRec.TTLRemainingSeconds != 600 {
		t.Fatalf("unexpected legacy SessionBlockRecord: %+v", legacyRec)
	}
}

func TestApplyCredentialMasksPreservesReviewAPIMaskedKeyOnMixedPage(t *testing.T) {
	events := []gateway.Event{
		{
			ID:            "gw-1",
			RequestSource: "gateway",
			CredentialID:  "cred-gw-1",
		},
		{
			ID:             "mod-1",
			RequestSource:  "review_api",
			ReviewAPIKeyID: "rak_329",
			MaskedKey:      "sk-sael-review-329******",
		},
		{
			ID:            "gw-unauth",
			RequestSource: "gateway",
		},
	}
	masks := map[string]string{
		"cred-gw-1": "sk-gw******9999",
	}

	applyCredentialMasks(events, masks)

	if events[0].MaskedKey != "sk-gw******9999" {
		t.Fatalf("gateway event masked_key = %q, want sk-gw******9999", events[0].MaskedKey)
	}
	if events[1].MaskedKey != "sk-sael-review-329******" {
		t.Fatalf("review_api event masked_key wiped on mixed page: got %q, want sk-sael-review-329******", events[1].MaskedKey)
	}
	if events[2].MaskedKey != "" {
		t.Fatalf("unauthenticated gateway event masked_key = %q, want empty", events[2].MaskedKey)
	}
}
