package gateway

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	defaultAlertCooldownSeconds     = 300
	defaultAlertBlockSpikeThreshold = 50
	maxAlertResponseDrainBytes      = 64 << 10
)

func defaultAlertConfig() AlertConfig {
	return AlertConfig{
		Enabled:             false,
		OnClassifierError:   true,
		OnSpoolFallback:     true,
		OnBlockSpike:        false,
		BlockSpikeThreshold: defaultAlertBlockSpikeThreshold,
		CooldownSeconds:     defaultAlertCooldownSeconds,
	}
}

func (c AlertConfig) public() AlertConfig {
	out := c
	out.HasSecret = strings.TrimSpace(c.Secret) != "" || c.HasSecret
	out.Secret = ""
	if out.CooldownSeconds <= 0 {
		out.CooldownSeconds = defaultAlertCooldownSeconds
	}
	if out.BlockSpikeThreshold <= 0 {
		out.BlockSpikeThreshold = defaultAlertBlockSpikeThreshold
	}
	return out
}

func validateWebhookURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return errors.New("请填写有效的 HTTP(S) Webhook 地址，不能包含认证凭证")
	}
	return nil
}

func (c *AlertConfig) normalizeAndValidate() error {
	c.WebhookURL = strings.TrimSpace(c.WebhookURL)
	if c.CooldownSeconds == 0 {
		c.CooldownSeconds = defaultAlertCooldownSeconds
	}
	if c.CooldownSeconds < 10 || c.CooldownSeconds > 86400 {
		return errors.New("冷却时间须在 10–86400 秒之间")
	}
	if c.BlockSpikeThreshold == 0 {
		c.BlockSpikeThreshold = defaultAlertBlockSpikeThreshold
	}
	if c.BlockSpikeThreshold < 1 || c.BlockSpikeThreshold > 1000000 {
		return errors.New("拦截突增阈值须在 1–1000000 之间")
	}
	if c.Enabled && c.WebhookURL == "" {
		return errors.New("启用告警通知前必须填写 Webhook 地址")
	}
	if c.WebhookURL != "" {
		if err := validateWebhookURL(c.WebhookURL); err != nil {
			return err
		}
	}
	c.HasSecret = strings.TrimSpace(c.Secret) != ""
	return nil
}

func (s *Server) loadAlertConfig(ctx context.Context) (AlertConfig, error) {
	if store, ok := s.Store.(AlertStore); ok {
		cfg, err := store.AlertConfig(ctx)
		if err != nil {
			return AlertConfig{}, err
		}
		if cfg.CooldownSeconds <= 0 {
			cfg.CooldownSeconds = defaultAlertCooldownSeconds
		}
		if cfg.BlockSpikeThreshold <= 0 {
			cfg.BlockSpikeThreshold = defaultAlertBlockSpikeThreshold
		}
		cfg.HasSecret = strings.TrimSpace(cfg.Secret) != "" || cfg.HasSecret
		o := s.ops()
		o.alertMu.Lock()
		o.alertConfig = cfg
		o.hasAlertConfig = true
		o.alertConfigLoadedAt = time.Now()
		o.alertMu.Unlock()
		return cfg, nil
	}
	o := s.ops()
	o.alertMu.RLock()
	defer o.alertMu.RUnlock()
	if !o.hasAlertConfig {
		return defaultAlertConfig(), nil
	}
	return o.alertConfig, nil
}

func (s *Server) recordAlertEvent(ctx context.Context, event AlertEvent) {
	if event.Time.IsZero() {
		event.Time = time.Now().UTC()
	}
	if store, ok := s.Store.(AlertStore); ok {
		wCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if err := store.WriteAlertEvent(wCtx, event); err != nil {
			slog.Warn("alert event persist failed", "kind", event.Kind, "error", err)
		}
		return
	}
	o := s.ops()
	o.alertMu.Lock()
	defer o.alertMu.Unlock()
	o.alertNextID++
	if event.ID == 0 {
		event.ID = o.alertNextID
	}
	o.alertEvents = append(o.alertEvents, event)
	if len(o.alertEvents) > maxFallbackAlertEvents {
		o.alertEvents = o.alertEvents[len(o.alertEvents)-maxFallbackAlertEvents:]
	}
}

func (s *Server) handleAlerts(w http.ResponseWriter, r *http.Request) bool {
	switch {
	case r.URL.Path == "/admin/alerts/config" && r.Method == http.MethodGet:
		cfg, err := s.loadAlertConfig(r.Context())
		if err != nil {
			http.Error(w, "告警配置暂不可用", http.StatusServiceUnavailable)
			return true
		}
		writeJSON(w, cfg.public())
		return true

	case r.URL.Path == "/admin/alerts/config" && r.Method == http.MethodPut:
		var input AlertConfig
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&input); err != nil {
			writeDecodeError(w, r, err, "告警配置格式错误")
			return true
		}
		previous, err := s.loadAlertConfig(r.Context())
		if err != nil {
			http.Error(w, "告警配置暂不可用", http.StatusServiceUnavailable)
			return true
		}
		input.WebhookURL = strings.TrimSpace(input.WebhookURL)
		if input.Secret == "" {
			// Only retain previous signing secret when keeping the same webhook URL.
			if strings.TrimRight(input.WebhookURL, "/") == strings.TrimRight(previous.WebhookURL, "/") {
				input.Secret = previous.Secret
			}
		}
		if err := input.normalizeAndValidate(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return true
		}
		saved := input
		if store, ok := s.Store.(AlertStore); ok {
			saved, err = store.UpdateAlertConfig(r.Context(), input)
			if err != nil {
				http.Error(w, "告警配置保存失败", http.StatusServiceUnavailable)
				return true
			}
		}
		o := s.ops()
		o.alertMu.Lock()
		o.alertConfig = saved
		o.hasAlertConfig = true
		o.alertConfigLoadedAt = time.Now()
		o.alertMu.Unlock()

		s.recordAdminAudit(r, "alert_config.update", "alert_config", "default", "更新 Webhook 告警配置", previous.public(), saved.public())
		writeJSON(w, saved.public())
		return true

	case r.URL.Path == "/admin/alerts/test" && r.Method == http.MethodPost:
		s.handleAlertTest(w, r)
		return true

	case r.URL.Path == "/admin/alerts/events" && r.Method == http.MethodGet:
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit < 1 || limit > 200 {
			limit = 50
		}
		if store, ok := s.Store.(AlertStore); ok {
			items, err := store.ListAlertEvents(r.Context(), limit)
			if err != nil {
				http.Error(w, "告警历史读取失败", http.StatusServiceUnavailable)
				return true
			}
			if items == nil {
				items = []AlertEvent{}
			}
			writeJSON(w, map[string]any{"items": items})
			return true
		}
		o := s.ops()
		o.alertMu.RLock()
		snapshot := append([]AlertEvent(nil), o.alertEvents...)
		o.alertMu.RUnlock()
		items := make([]AlertEvent, 0, min(limit, len(snapshot)))
		for i := len(snapshot) - 1; i >= 0 && len(items) < limit; i-- {
			items = append(items, snapshot[i])
		}
		writeJSON(w, map[string]any{"items": items})
		return true
	}
	return false
}

func (s *Server) handleAlertTest(w http.ResponseWriter, r *http.Request) {
	var draft struct {
		WebhookURL string `json:"webhook_url"`
		Secret     string `json:"secret"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&draft); err != nil && !errors.Is(err, io.EOF) {
			writeDecodeError(w, r, err, "测试参数格式错误")
			return
		}
	}
	saved, err := s.loadAlertConfig(r.Context())
	if err != nil {
		http.Error(w, "告警配置暂不可用", http.StatusServiceUnavailable)
		return
	}
	targetURL := strings.TrimSpace(draft.WebhookURL)
	secret := draft.Secret
	if targetURL == "" {
		targetURL = saved.WebhookURL
		if secret == "" {
			secret = saved.Secret
		}
	} else if secret == "" && strings.TrimRight(targetURL, "/") == strings.TrimRight(saved.WebhookURL, "/") {
		secret = saved.Secret
	}
	if targetURL == "" {
		http.Error(w, "请先配置 Webhook 地址", http.StatusBadRequest)
		return
	}
	if err := validateWebhookURL(targetURL); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	statusCode, latencyMS, sendErr := s.deliverWebhook(r.Context(), targetURL, secret, "test", "info", "Sael 告警通道测试", "这是一条来自 Sael 安全网关的测试告警通知。")
	errMsg := ""
	if sendErr != nil {
		errMsg = sendErr.Error()
	}
	s.recordAlertEvent(r.Context(), AlertEvent{
		Time:      time.Now().UTC(),
		Kind:      "test",
		Severity:  "info",
		Title:     "Sael 告警通道测试",
		Message:   "管理员手动触发 Webhook 连通性测试",
		Delivered: sendErr == nil,
		Error:     errMsg,
	})
	writeJSON(w, map[string]any{
		"ok":          sendErr == nil,
		"status_code": statusCode,
		"latency_ms":  latencyMS,
		"error":       errMsg,
	})
}

func (s *Server) deliverWebhook(parent context.Context, targetURL, secret, kind, severity, title, message string) (int, int64, error) {
	payload := map[string]any{
		"event":     "alert." + kind,
		"kind":      kind,
		"severity":  severity,
		"title":     title,
		"message":   message,
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, 0, err
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "sael-gateway-alerts/1.0")
	req.Header.Set("X-Sael-Event", kind)
	if strings.TrimSpace(secret) != "" {
		req.Header.Set("X-Sael-Signature", signAlertPayload(secret, body))
	}
	started := time.Now()
	resp, err := s.ops().alertHTTPClient.Do(req)
	latencyMS := time.Since(started).Milliseconds()
	if err != nil {
		return 0, latencyMS, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAlertResponseDrainBytes))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, latencyMS, fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
	}
	return resp.StatusCode, latencyMS, nil
}

func signAlertPayload(secret string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(payload)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

const alertConfigCacheTTL = 30 * time.Second

func alertKindEnabled(cfg AlertConfig, kind string) bool {
	if !cfg.Enabled || strings.TrimSpace(cfg.WebhookURL) == "" {
		return false
	}
	switch kind {
	case "classifier_error":
		return cfg.OnClassifierError
	case "spool_fallback":
		return cfg.OnSpoolFallback
	case "block_spike":
		return cfg.OnBlockSpike
	default:
		return true
	}
}

func (o *opsState) claimAlertCooldown(kind string, cfg AlertConfig, now time.Time) bool {
	cooldown := time.Duration(cfg.CooldownSeconds) * time.Second
	if cooldown <= 0 {
		cooldown = defaultAlertCooldownSeconds * time.Second
	}
	o.alertMu.Lock()
	defer o.alertMu.Unlock()
	if last, ok := o.alertCooldowns[kind]; ok && now.Sub(last) < cooldown {
		return false
	}
	o.alertCooldowns[kind] = now
	return true
}

// NotifyAlert asynchronously dispatches a webhook alert if enabled and outside its cooldown window.
// It never blocks the calling request goroutine on storage or network I/O.
func (s *Server) NotifyAlert(kind, severity, title, message string) {
	o := s.ops()
	now := time.Now().UTC()
	_, hasAlertStore := s.Store.(AlertStore)

	o.alertMu.RLock()
	cfg := o.alertConfig
	hasCfg := o.hasAlertConfig
	stale := hasAlertStore && (!hasCfg || time.Since(o.alertConfigLoadedAt) >= alertConfigCacheTTL)
	o.alertMu.RUnlock()

	if !hasAlertStore {
		if !hasCfg || !alertKindEnabled(cfg, kind) {
			return
		}
		if !o.claimAlertCooldown(kind, cfg, now) {
			return
		}
		select {
		case o.alertSem <- struct{}{}:
		default:
			return
		}
		o.alertWG.Add(1)
		go func() {
			defer o.alertWG.Done()
			defer func() { <-o.alertSem }()
			s.dispatchAlert(now, cfg, kind, severity, title, message)
		}()
		return
	}

	// Fast path when cached config is fresh: reject disabled or cooling-down alerts with zero goroutines.
	if !stale {
		if !alertKindEnabled(cfg, kind) {
			return
		}
		if !o.claimAlertCooldown(kind, cfg, now) {
			return
		}
	}

	select {
	case o.alertSem <- struct{}{}:
	default:
		// Concurrency limit reached; drop to keep gateway completely non-blocking.
		return
	}
	o.alertWG.Add(1)
	go func() {
		defer o.alertWG.Done()
		defer func() { <-o.alertSem }()
		effectiveCfg := cfg
		if stale {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			loaded, err := s.loadAlertConfig(ctx)
			cancel()
			if err != nil {
				if !hasCfg {
					return
				}
			} else {
				effectiveCfg = loaded
			}
			if !alertKindEnabled(effectiveCfg, kind) {
				return
			}
			if !o.claimAlertCooldown(kind, effectiveCfg, now) {
				return
			}
		}
		s.dispatchAlert(now, effectiveCfg, kind, severity, title, message)
	}()
}

func (s *Server) dispatchAlert(now time.Time, cfg AlertConfig, kind, severity, title, message string) {
	_, _, sendErr := s.deliverWebhook(context.Background(), cfg.WebhookURL, cfg.Secret, kind, severity, title, message)
	errMsg := ""
	if sendErr != nil {
		errMsg = sendErr.Error()
		slog.Warn("webhook alert delivery failed", "kind", kind, "error", sendErr)
	}
	s.recordAlertEvent(context.Background(), AlertEvent{
		Time:      now,
		Kind:      kind,
		Severity:  severity,
		Title:     title,
		Message:   message,
		Delivered: sendErr == nil,
		Error:     errMsg,
	})
}

// observeBlockForAlert tracks blocked requests in a 60-second rolling window and
// fires a cooldown-protected block_spike alert when the configured threshold is reached.
func (s *Server) observeBlockForAlert() {
	o := s.ops()
	nowSec := time.Now().Unix()
	slotIdx := int(nowSec % 60)
	if slotIdx < 0 {
		slotIdx += 60
	}

	o.blockSpikeMu.Lock()
	if o.blockSpikeSlots[slotIdx].sec != nowSec {
		o.blockSpikeSlots[slotIdx] = blockSpikeSlot{sec: nowSec, count: 1}
	} else {
		o.blockSpikeSlots[slotIdx].count++
	}
	cutoff := nowSec - 60
	var total int64
	for i := range o.blockSpikeSlots {
		if o.blockSpikeSlots[i].sec > cutoff {
			total += o.blockSpikeSlots[i].count
		}
	}
	o.blockSpikeMu.Unlock()

	o.alertMu.RLock()
	cfg := o.alertConfig
	hasCfg := o.hasAlertConfig
	o.alertMu.RUnlock()

	threshold := int64(cfg.BlockSpikeThreshold)
	if !hasCfg {
		if _, isStore := s.Store.(AlertStore); !isStore {
			return
		}
		threshold = defaultAlertBlockSpikeThreshold
	} else {
		if !cfg.Enabled || !cfg.OnBlockSpike {
			return
		}
		if threshold <= 0 {
			threshold = defaultAlertBlockSpikeThreshold
		}
	}
	if total >= threshold {
		s.NotifyAlert("block_spike", "warning", "风控拦截量突增", fmt.Sprintf("近 1 分钟拦截 %d 次，超过告警阈值 %d", total, threshold))
	}
}

const spoolAlertCheckInterval = 30 * time.Second

// checkSpoolAlert checks local outage-spool status at most once per interval (or immediately
// on write error) and emits a non-blocking, cooldown-protected spool_fallback alert.
func (s *Server) checkSpoolAlert(force bool) {
	sp, ok := s.Store.(SpoolStatusProvider)
	if !ok {
		return
	}
	o := s.ops()
	if !force {
		nowNS := time.Now().UnixNano()
		lastNS := o.lastSpoolAlertCheckNS.Load()
		if nowNS-lastNS < int64(spoolAlertCheckInterval) {
			return
		}
		if !o.lastSpoolAlertCheckNS.CompareAndSwap(lastNS, nowNS) {
			return
		}
	}
	spooling, pendingBytes, pendingLines := sp.SpoolStatus()
	if spooling {
		s.NotifyAlert("spool_fallback", "warning", "本地故障队列正在积压", fmt.Sprintf("待重放 %d 行（%d 字节）", pendingLines, pendingBytes))
	}
}

// waitAlerts blocks until all in-flight async webhook deliveries complete (used in tests).
func (s *Server) waitAlerts() {
	s.ops().alertWG.Wait()
}
