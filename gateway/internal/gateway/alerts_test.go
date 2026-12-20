package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestAlertsConfigTestSigningAndAsyncCooldownDedup(t *testing.T) {
	var mu sync.Mutex
	var receivedBodies [][]byte
	var receivedSigs []string
	var receivedEvents []string

	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		receivedBodies = append(receivedBodies, body)
		receivedSigs = append(receivedSigs, r.Header.Get("X-Sael-Signature"))
		receivedEvents = append(receivedEvents, r.Header.Get("X-Sael-Event"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer receiver.Close()

	otherReceiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		receivedSigs = append(receivedSigs, "OTHER:"+r.Header.Get("X-Sael-Signature"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer otherReceiver.Close()

	s, _, _ := makeServer(t, activePolicy(), &testClassifier{})

	// 1. Default GET /admin/alerts/config
	getW := adminRequest(t, s, http.MethodGet, "/admin/alerts/config", "")
	if getW.Code != http.StatusOK || !strings.Contains(getW.Body.String(), `"cooldown_seconds":300`) {
		t.Fatalf("default alert config: %d %s", getW.Code, getW.Body.String())
	}

	// 2. Reject invalid config (enabled without webhook URL)
	badW := adminRequest(t, s, http.MethodPut, "/admin/alerts/config", `{"enabled":true,"webhook_url":""}`)
	if badW.Code != http.StatusBadRequest {
		t.Fatalf("enabled without webhook accepted: %d", badW.Code)
	}

	// 3. Save valid alert config with signing secret; response must NOT leak secret
	putBody, _ := json.Marshal(AlertConfig{
		Enabled:             true,
		WebhookURL:          receiver.URL,
		Secret:              "webhook-hmac-secret",
		OnClassifierError:   true,
		OnSpoolFallback:     true,
		OnBlockSpike:        true,
		BlockSpikeThreshold: 25,
		CooldownSeconds:     60,
	})
	putW := adminRequest(t, s, http.MethodPut, "/admin/alerts/config", string(putBody))
	if putW.Code != http.StatusOK || strings.Contains(putW.Body.String(), "webhook-hmac-secret") || !strings.Contains(putW.Body.String(), `"has_secret":true`) {
		t.Fatalf("save alert config: %d %s", putW.Code, putW.Body.String())
	}

	// Verify audit log never recorded plaintext webhook secret
	auditW := adminRequest(t, s, http.MethodGet, "/admin/audit-logs?action=alert_config.update", "")
	if auditW.Code != http.StatusOK || strings.Contains(auditW.Body.String(), "webhook-hmac-secret") {
		t.Fatalf("alert audit log leaked secret or failed: %d %s", auditW.Code, auditW.Body.String())
	}

	// 4. POST /admin/alerts/test signs payload with valid HMAC-SHA256
	testW := adminRequest(t, s, http.MethodPost, "/admin/alerts/test", `{}`)
	if testW.Code != http.StatusOK || !strings.Contains(testW.Body.String(), `"ok":true`) {
		t.Fatalf("alert test failed: %d %s", testW.Code, testW.Body.String())
	}
	mu.Lock()
	if len(receivedBodies) != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 webhook delivery, got %d", len(receivedBodies))
	}
	wantSig := signAlertPayload("webhook-hmac-secret", receivedBodies[0])
	if receivedSigs[0] != wantSig || receivedEvents[0] != "test" {
		mu.Unlock()
		t.Fatalf("signature mismatch: got=%q want=%q event=%q", receivedSigs[0], wantSig, receivedEvents[0])
	}
	mu.Unlock()

	// 5. Security check: testing a DIFFERENT draft webhook_url with empty secret MUST NOT send saved secret
	draftTestW := adminRequest(t, s, http.MethodPost, "/admin/alerts/test", `{"webhook_url":"`+otherReceiver.URL+`"}`)
	if draftTestW.Code != http.StatusOK {
		t.Fatalf("draft alert test failed: %d %s", draftTestW.Code, draftTestW.Body.String())
	}
	mu.Lock()
	lastSig := receivedSigs[len(receivedSigs)-1]
	mu.Unlock()
	if lastSig != "OTHER:" {
		t.Fatalf("draft webhook test leaked saved signing secret to different URL: %q", lastSig)
	}

	// 6. Async NotifyAlert dispatches once and deduplicates within cooldown window
	s.NotifyAlert("classifier_error", "critical", "分类器故障", "timeout")
	s.NotifyAlert("classifier_error", "critical", "分类器故障", "duplicate within cooldown")
	s.waitAlerts()

	mu.Lock()
	bodyCount := len(receivedBodies)
	mu.Unlock()
	if bodyCount != 2 {
		t.Fatalf("expected cooldown dedup to allow exactly 1 async alert (total 2 on primary receiver), got %d", bodyCount)
	}

	// 7. GET /admin/alerts/events returns recorded deliveries
	evW := adminRequest(t, s, http.MethodGet, "/admin/alerts/events", "")
	var evResp struct {
		Items []AlertEvent `json:"items"`
	}
	if err := json.Unmarshal(evW.Body.Bytes(), &evResp); err != nil || evW.Code != http.StatusOK || len(evResp.Items) < 3 {
		t.Fatalf("alert events: %d %s %v", evW.Code, evW.Body.String(), err)
	}
}
