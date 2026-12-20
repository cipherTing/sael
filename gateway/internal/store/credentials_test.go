package store

import (
	"bytes"
	"context"
	"encoding/base64"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/cipherTing/sael/gateway/internal/gateway"
	"github.com/cipherTing/sael/gateway/internal/policy"
)

func TestCredentialEncryptionAuthenticatesIdentityAndMasksAfterDecrypt(t *testing.T) {
	c, err := newCredentialCipher(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	nonce, sealed, err := sealCredential(c, "identity", "sk-secret-value-5678")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("secret")) {
		t.Fatal("plaintext stored")
	}
	plaintext, err := openCredential(c, "identity", nonce, sealed)
	if err != nil || plaintext != "sk-secret-value-5678" || maskCredential(plaintext) != "sk-se******-5678" {
		t.Fatal("credential did not roundtrip or was not masked", err)
	}
	if _, err := openCredential(c, "other", nonce, sealed); err == nil {
		t.Fatal("ciphertext can be moved between identities")
	}
	sealed[0] ^= 1
	if _, err := openCredential(c, "identity", nonce, sealed); err == nil {
		t.Fatal("tampering accepted")
	}
	if _, err := newCredentialCipher(""); err == nil {
		t.Fatal("missing master key accepted")
	}
}

func TestCredentialMaskHidesMiddleHalf(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{name: "empty", raw: "", want: ""},
		{name: "single character", raw: "a", want: "*"},
		{name: "two characters", raw: "ab", want: "*b"},
		{name: "three characters", raw: "abc", want: "**c"},
		{name: "four characters", raw: "abcd", want: "a**d"},
		{name: "odd hidden half", raw: "short", want: "s***t"},
		{name: "extra visible character on right", raw: "abcdef", want: "a***ef"},
		{name: "eight characters", raw: "abcdefgh", want: "ab****gh"},
		{name: "six hidden characters", raw: "abcdefghijkl", want: "abc******jkl"},
		{name: "more than six hidden characters", raw: "abcdefghijklm", want: "abc******klm"},
		{name: "long key", raw: "test-full-client-key-9876", want: "test-f******y-9876"},
		{name: "unicode", raw: "甲乙丙丁戊己庚辛", want: "甲乙****庚辛"},
		{name: "odd unicode length", raw: "甲乙丙丁戊己庚", want: "甲****己庚"},
		{name: "long unicode key", raw: "甲乙丙丁戊己庚辛壬癸子丑寅卯", want: "甲乙丙******子丑寅卯"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := maskCredential(tc.raw); got != tc.want {
				t.Fatalf("maskCredential(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestTrustedCredentialsSurviveExpiryForHistoricalEvents(t *testing.T) {
	p, r := redisFixture(t)
	ctx := context.Background()
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	if err := p.InitCredentials(ctx, key); err != nil {
		t.Fatal(err)
	}
	s := &RedisStore{PG: p, redis: r}
	idle := 30 * 24 * time.Hour
	if err := s.CaptureCredential(ctx, "credential-id", "https://relay.example", "sk-complete-secret-5678", idle); err != nil {
		t.Fatal(err)
	}
	if err := s.RememberKey(ctx, "credential-id", idle); err != nil {
		t.Fatal(err)
	}
	list, err := s.TrustedCredentials(ctx, idle, gateway.TrustedCredentialFilter{Limit: 50})
	if err != nil || list.Total != 1 || len(list.Items) != 1 || list.Items[0].MaskedKey != "sk-co******t-5678" {
		t.Fatalf("list %+v %v", list, err)
	}
	event := gateway.Event{ID: "credential-event", RequestID: "request", Time: time.Now().UTC(), Kind: "hit", CredentialID: "credential-id", Decision: policy.Decision{Action: policy.Block}}
	if err := p.WriteEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	got, err := p.Event(ctx, event.ID)
	if err != nil || got.MaskedKey != "sk-co******t-5678" {
		t.Fatal("missing event key", err)
	}
	rows, err := p.Events(ctx, gateway.EventFilter{Since: event.Time.Add(-time.Minute), CredentialID: "credential-id"})
	if err != nil || len(rows) != 1 || rows[0].MaskedKey != got.MaskedKey {
		t.Fatal("list/detail disagree", err)
	}
	_ = r.ZAdd(ctx, trustedKeys, redis.Z{Score: float64(time.Now().Add(-31 * 24 * time.Hour).UnixMilli()), Member: "credential-id"}).Err()
	list, err = s.TrustedCredentials(ctx, idle, gateway.TrustedCredentialFilter{Limit: 50})
	if err != nil || list.Total != 0 {
		t.Fatal("idle key still trusted", err)
	}
	_, _ = p.pool.Exec(ctx, "UPDATE gateway_credentials SET retained_at=now()-interval '40 days' WHERE id='credential-id'")
	if err := s.PruneCredentials(ctx); err != nil {
		t.Fatal(err)
	}
	got, err = p.Event(ctx, event.ID)
	if err != nil || got.MaskedKey == "" {
		t.Fatal("historical association deleted", err)
	}
	if err := p.InitCredentials(ctx, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))); err == nil {
		t.Fatal("different master key accepted")
	}
}

func TestTrustedCredentialsIncludeConfiguredSamplingRate(t *testing.T) {
	p, r := redisFixture(t)
	ctx := context.Background()
	if err := p.InitCredentials(ctx, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))); err != nil {
		t.Fatal(err)
	}
	s := &RedisStore{PG: p, redis: r}
	idle := 30 * 24 * time.Hour
	upstream, secret := "https://relay.example", "sk-complete-secret-5678"
	id := gateway.CredentialFingerprint(upstream, secret)
	if err := s.RegisterCredential(ctx, id, upstream, secret, idle); err != nil {
		t.Fatal(err)
	}
	if err := s.RememberKey(ctx, id, idle); err != nil {
		t.Fatal(err)
	}

	list, err := s.TrustedCredentials(ctx, idle, gateway.TrustedCredentialFilter{Limit: 50})
	if err != nil || len(list.Items) != 1 || list.Items[0].SampleRate != 100 {
		t.Fatalf("default sampling rate: %+v %v", list, err)
	}
	if err := p.SetKeySampleRate(ctx, id, 0); err != nil {
		t.Fatal(err)
	}
	list, err = s.TrustedCredentials(ctx, idle, gateway.TrustedCredentialFilter{Limit: 50})
	if err != nil || len(list.Items) != 1 || list.Items[0].SampleRate != 0 {
		t.Fatalf("configured sampling rate: %+v %v", list, err)
	}
}

func TestTrustedCredentialsDefaultMissingMetadataToFullSampling(t *testing.T) {
	p, r := redisFixture(t)
	ctx := context.Background()
	s := &RedisStore{PG: p, redis: r}
	if err := s.RememberKey(ctx, "missing-credential-row", 30*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	list, err := s.TrustedCredentials(ctx, 30*24*time.Hour, gateway.TrustedCredentialFilter{Limit: 50})
	if err != nil || len(list.Items) != 1 || list.Items[0].SampleRate != 100 {
		t.Fatalf("missing credential metadata default: %+v %v", list, err)
	}
}

func TestSuccessfulRevalidationRestoresCredentialAfterCleanup(t *testing.T) {
	p, r := redisFixture(t)
	ctx := context.Background()
	if err := p.InitCredentials(ctx, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))); err != nil {
		t.Fatal(err)
	}
	s := &RedisStore{PG: p, redis: r}
	idle := 30 * 24 * time.Hour
	if err := s.CaptureCredential(ctx, "relearn", "https://relay.example", "secret-client-key-9876", idle); err != nil {
		t.Fatal(err)
	}
	_, _ = p.pool.Exec(ctx, "DELETE FROM gateway_credentials WHERE id='relearn'")
	// The expired trust can leave a marker after an idle policy reduction.
	if err := s.RegisterCredential(ctx, "relearn", "https://relay.example", "secret-client-key-9876", idle); err != nil {
		t.Fatal(err)
	}
	if err := s.RememberKey(ctx, "relearn", idle); err != nil {
		t.Fatal(err)
	}
	list, err := s.TrustedCredentials(ctx, idle, gateway.TrustedCredentialFilter{Limit: 50})
	if err != nil || len(list.Items) != 1 || list.Items[0].MaskedKey != "secre******y-9876" {
		t.Fatal("stale marker suppressed ciphertext recovery", list, err)
	}
}

func TestHydrateCredentialsPreservesReviewAPIMaskedKeyOnMixedPage(t *testing.T) {
	p, r := redisFixture(t)
	ctx := context.Background()
	if err := p.InitCredentials(ctx, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))); err != nil {
		t.Fatal(err)
	}
	s := &RedisStore{PG: p, redis: r}
	idle := 30 * 24 * time.Hour
	if err := s.CaptureCredential(ctx, "cred-mixed-1", "https://relay.example", "sk-complete-secret-5678", idle); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	gwEvent := gateway.Event{
		ID:            "mixed-gw-1",
		RequestID:     "req-gw-1",
		Time:          now.Add(-time.Second),
		Kind:          "hit",
		RequestSource: "gateway",
		CredentialID:  "cred-mixed-1",
		Decision:      policy.Decision{Action: policy.Block},
	}
	modEvent := gateway.Event{
		ID:             "mixed-mod-1",
		RequestID:      "sael_mod_1",
		Time:           now,
		Kind:           "hit",
		RequestSource:  "review_api",
		ReviewAPIKeyID: "rak_329",
		MaskedKey:      "sk-sael-review-329******",
		Decision:       policy.Decision{Action: policy.Block},
	}
	if err := p.WriteEvent(ctx, gwEvent); err != nil {
		t.Fatal(err)
	}
	if err := p.WriteEvent(ctx, modEvent); err != nil {
		t.Fatal(err)
	}

	rows, err := p.Events(ctx, gateway.EventFilter{Since: now.Add(-time.Minute), Limit: 50})
	if err != nil || len(rows) != 2 {
		t.Fatalf("mixed page events = %+v err=%v", rows, err)
	}
	byID := map[string]gateway.Event{}
	for _, ev := range rows {
		byID[ev.ID] = ev
	}
	if byID["mixed-gw-1"].MaskedKey != "sk-co******t-5678" {
		t.Fatalf("gateway masked_key = %q, want sk-co******t-5678", byID["mixed-gw-1"].MaskedKey)
	}
	if byID["mixed-mod-1"].MaskedKey != "sk-sael-review-329******" {
		t.Fatalf("review_api masked_key wiped on mixed page: got %q, want sk-sael-review-329******", byID["mixed-mod-1"].MaskedKey)
	}
}
