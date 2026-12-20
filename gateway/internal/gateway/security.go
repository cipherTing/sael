package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/cipherTing/sael/gateway/internal/protocol"
)

// SecurityStore keeps admission state shared across gateway instances.
type SecurityStore interface {
	LoginAttempt(context.Context, string) (time.Duration, error)
	PutAdminSession(context.Context, string, time.Duration) error
	AdminSessionActive(context.Context, string) (bool, error)
	DeleteAdminSession(context.Context, string) error
	TrustedKey(context.Context, string, time.Duration) (bool, error)
	RememberKey(context.Context, string, time.Duration) error
	ForgetKey(context.Context, string) error
}

type forwardStateKey struct{}
type forwardState struct {
	config  UpstreamConfig
	key     string
	idle    time.Duration
	trusted bool
}

// credentialFingerprint binds the forwarded credential to its destination.
// Match the relay auth convention: Bearer first, then X-Api-Key.
func credentialFingerprint(r *http.Request, target string) string {
	bearer := credentialValue(r)
	if bearer == "" {
		return ""
	}
	return CredentialFingerprint(target, bearer)
}

// CredentialFingerprint binds a credential to its forwarding destination.
func CredentialFingerprint(target, bearer string) string {
	if strings.TrimSpace(target) == "" || strings.TrimSpace(bearer) == "" {
		return ""
	}
	raw, _ := json.Marshal([2]string{target, bearer})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (s *Server) prepareForward(r *http.Request, idle time.Duration) (*http.Request, *forwardState, error) {
	if state, ok := r.Context().Value(forwardStateKey{}).(*forwardState); ok {
		return r, state, nil
	}
	cfg, err := s.Store.Upstream(r.Context())
	if err != nil {
		return r, nil, err
	}
	state := &forwardState{config: cfg, key: credentialFingerprint(r, cfg.BaseURL), idle: idle}
	if state.key != "" {
		if s.Security == nil {
			return r, nil, errSecurityUnavailable
		}
		state.trusted, err = s.Security.TrustedKey(r.Context(), state.key, idle)
		if err != nil {
			return r, nil, err
		}
	}
	if state.trusted {
		if capture, ok := s.Store.(CredentialCapture); ok {
			if err := capture.CaptureCredential(r.Context(), state.key, cfg.BaseURL, credentialValue(r), idle); err != nil {
				return r, nil, err
			}
		}
	}
	return r.WithContext(context.WithValue(r.Context(), forwardStateKey{}, state)), state, nil
}

// observeCredential only learns from successful monitored business endpoints.
// It never consumes or changes the response, including long-lived SSE streams.
func (s *Server) observeCredential(resp *http.Response) {
	state, ok := resp.Request.Context().Value(forwardStateKey{}).(*forwardState)
	if !ok || state == nil || state.key == "" || resp.Request.Method != "POST" || !protocol.Monitored(protocol.Name(resp.Request.URL.Path)) {
		return
	}
	if resp.StatusCode == http.StatusUnauthorized {
		s.revokeCredential(resp.Request.Context(), state)
		return
	}
	if !state.trusted && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		contentType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if contentType == "application/json" || contentType == "text/event-stream" {
			s.learnCredential(resp.Request.Context(), state, credentialValue(resp.Request))
		}
	}
}

func (s *Server) learnCredential(ctx context.Context, state *forwardState, rawKey string) {
	if state == nil || state.key == "" || state.trusted {
		return
	}
	updateCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	var err error
	if capture, ok := s.Store.(CredentialCapture); ok {
		err = capture.RegisterCredential(updateCtx, state.key, state.config.BaseURL, rawKey, state.idle)
	}
	if err == nil && s.Security != nil {
		err = s.Security.RememberKey(updateCtx, state.key, state.idle)
	}
	if err != nil {
		slog.Warn("credential state update failed", "error", err)
	}
}

func (s *Server) revokeCredential(ctx context.Context, state *forwardState) {
	if state == nil || state.key == "" || s.Security == nil {
		return
	}
	updateCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if err := s.Security.ForgetKey(updateCtx, state.key); err != nil {
		slog.Warn("credential state update failed", "error", err)
	}
}

func credentialValue(r *http.Request) string {
	if r == nil {
		return ""
	}
	bearer := ""
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
		bearer = parts[1]
	}
	apiKey := strings.TrimSpace(r.Header.Get("X-Api-Key"))
	googKey := strings.TrimSpace(r.Header.Get("X-Goog-Api-Key"))
	if protocol.Name(r.URL.Path) == "gemini" {
		// Align with sub2api extractAPIKeyForGoogle: x-goog-api-key > Bearer > x-api-key > query key.
		if googKey != "" {
			return googKey
		}
		if bearer != "" {
			return bearer
		}
		if apiKey != "" {
			return apiKey
		}
		return strings.TrimSpace(r.URL.Query().Get("key"))
	}
	if bearer != "" {
		return bearer
	}
	if apiKey != "" {
		return apiKey
	}
	return googKey
}

// CredentialCapture persists verified credentials without exposing plaintext to events.
type CredentialCapture interface {
	CaptureCredential(context.Context, string, string, string, time.Duration) error
	RegisterCredential(context.Context, string, string, string, time.Duration) error
}

// TrustedCredential is the masked administrative view of a verified credential.
type TrustedCredential struct {
	ID          string    `json:"id"`
	MaskedKey   string    `json:"masked_key"`
	Upstream    string    `json:"upstream"`
	FirstSeenAt time.Time `json:"first_seen_at"`
	LastSeenAt  time.Time `json:"last_seen_at"`
	SampleRate  int       `json:"sample_rate"`
	Note        string    `json:"note"`
}

// TrustedCredentials contains one page of active credentials and the total count.
type TrustedCredentials struct {
	Items []TrustedCredential `json:"items"`
	Total int64               `json:"total"`
}

// CredentialLister provides paginated administrative access to trusted credentials.
type CredentialLister interface {
	TrustedCredentials(context.Context, time.Duration, TrustedCredentialFilter) (TrustedCredentials, error)
}

// TrustedCredentialFilter selects a page of active credentials by exact credential ID, key prefix, and note.
type TrustedCredentialFilter struct {
	CredentialID    string
	KeyPrefix, Note string
	Offset, Limit   int
}

// CredentialNoteAdmin edits a verified credential's administrative note.
type CredentialNoteAdmin interface {
	SetCredentialNote(context.Context, string, string) error
}

// KeySampleRateProvider returns the configured review sampling percentage.
// Credentials without an override are sampled at 100 percent.
type KeySampleRateProvider interface {
	KeySampleRate(context.Context, string) (int, error)
}

// KeySamplingAdmin updates a trusted credential's review sampling percentage.
type KeySamplingAdmin interface {
	SetKeySampleRate(context.Context, string, int) error
}

func sampledForReview(fingerprint, requestID string, rate int) bool {
	if rate <= 0 {
		return false
	}
	if rate >= 100 {
		return true
	}
	digest := sha256.Sum256([]byte(fingerprint + "\x00" + requestID))
	return binary.BigEndian.Uint64(digest[:8])%100 < uint64(rate)
}
