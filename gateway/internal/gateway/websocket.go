package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"

	"github.com/cipherTing/sael/gateway/internal/policy"
	"github.com/cipherTing/sael/gateway/internal/protocol"
)

const (
	defaultWSReadLimit       int64 = 16 << 20
	maxWSAnnouncedReadLimit  int64 = 64 << 20
	maxWSHandshakeErrorBytes int64 = 1 << 20
	defaultWSWriteTimeout          = 2 * time.Minute
	wsClientQueueMaxFrames         = 2
	wsClientQueueMaxBytes    int64 = 8 << 20
)

var hopByHopHeaders = map[string]struct{}{
	"Connection":          {},
	"Proxy-Connection":    {},
	"Keep-Alive":          {},
	"Proxy-Authenticate":  {},
	"Proxy-Authorization": {},
	"Te":                  {},
	"Trailer":             {},
	"Transfer-Encoding":   {},
	"Upgrade":             {},
}

func isWebSocketUpgradeRequest(r *http.Request) bool {
	if r == nil || r.Method != http.MethodGet {
		return false
	}
	return headerHasToken(r.Header, "Connection", "upgrade") &&
		strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") &&
		strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key")) != ""
}

func wsMonitoredProtocol(path string) string {
	if protocol.Name(path) == "openai_responses" {
		return "openai_responses"
	}
	return ""
}

func headerHasToken(h http.Header, key, token string) bool {
	for _, value := range h.Values(key) {
		for _, part := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

func parseSubprotocols(h http.Header) []string {
	var subprotocols []string
	for _, value := range h.Values("Sec-WebSocket-Protocol") {
		for _, part := range strings.Split(value, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				subprotocols = append(subprotocols, trimmed)
			}
		}
	}
	return subprotocols
}

func connectionHeaderTokens(h http.Header) map[string]struct{} {
	var tokens map[string]struct{}
	for _, value := range h.Values("Connection") {
		for _, part := range strings.Split(value, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				if tokens == nil {
					tokens = make(map[string]struct{})
				}
				tokens[textproto.CanonicalMIMEHeaderKey(trimmed)] = struct{}{}
			}
		}
	}
	return tokens
}

func copyHeadersFiltered(dst, src http.Header, stripWSProtocol bool, extraStrip ...string) {
	connTokens := connectionHeaderTokens(src)
	for k, vals := range src {
		canonical := textproto.CanonicalMIMEHeaderKey(k)
		if _, hop := hopByHopHeaders[canonical]; hop {
			continue
		}
		if _, listed := connTokens[canonical]; listed {
			continue
		}
		if stripWSProtocol && strings.HasPrefix(strings.ToLower(canonical), "sec-websocket-") {
			continue
		}
		if slices.Contains(extraStrip, canonical) {
			continue
		}
		dst.Del(canonical)
		for _, v := range vals {
			dst.Add(canonical, v)
		}
	}
}

func upstreamWSURL(target *url.URL, r *http.Request) string {
	u := *target
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	default:
		u.Scheme = "ws"
	}
	u.Path = r.URL.Path
	u.RawPath = r.URL.RawPath
	u.RawQuery = r.URL.RawQuery
	u.ForceQuery = r.URL.ForceQuery
	return u.String()
}

func validateWSUpgradeRequest(w http.ResponseWriter, r *http.Request) bool {
	if !r.ProtoAtLeast(1, 1) {
		http.Error(w, "websocket requires HTTP/1.1 or higher", http.StatusBadRequest)
		return false
	}
	if strings.TrimSpace(r.Header.Get("Sec-WebSocket-Version")) != "13" {
		w.Header().Set("Sec-WebSocket-Version", "13")
		http.Error(w, "unsupported WebSocket version", http.StatusUpgradeRequired)
		return false
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	decoded, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(decoded) != 16 {
		http.Error(w, "invalid Sec-WebSocket-Key", http.StatusBadRequest)
		return false
	}
	return true
}

func (s *Server) effectiveWSReadLimit(resp *http.Response) int64 {
	limit := s.WSReadLimit
	if limit <= 0 {
		limit = defaultWSReadLimit
	}
	if resp != nil {
		if raw := strings.TrimSpace(resp.Header.Get("x-codex-websocket-max-message-bytes")); raw != "" {
			if announced, err := strconv.ParseInt(raw, 10, 64); err == nil && announced > 0 {
				if announced > maxWSAnnouncedReadLimit {
					announced = maxWSAnnouncedReadLimit
				}
				if announced > limit {
					limit = announced
				}
			}
		}
	}
	if s.MaxBodyBytes > 0 && s.MaxBodyBytes < limit {
		limit = s.MaxBodyBytes
	}
	return limit
}

func (s *Server) effectiveWSWriteTimeout() time.Duration {
	if s != nil && s.wsWriteTimeout > 0 {
		return s.wsWriteTimeout
	}
	return defaultWSWriteTimeout
}

// writeWSMessage bounds each WebSocket write with a timeout derived from
// context.Background() rather than a relay-scoped cancelable context, so
// coder/websocket's AfterFunc timeout hook cannot race with teardown and
// clobber an in-flight error or close frame into a bare EOF.
func writeWSMessage(conn *websocket.Conn, timeout time.Duration, msgType websocket.MessageType, payload []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return conn.Write(ctx, msgType, payload)
}

func (s *Server) proxyWebSocket(w http.ResponseWriter, r *http.Request, protocolName string) {
	s.reviewMu.Lock()
	closed := s.closed
	s.reviewMu.Unlock()
	if closed {
		http.Error(w, "server shutting down", http.StatusServiceUnavailable)
		return
	}
	if !validateWSUpgradeRequest(w, r) {
		return
	}

	p, err := s.Store.Policy(r.Context())
	if err != nil {
		if r.Context().Err() != nil {
			abortCanceledRequest(w, r)
			return
		}
		http.Error(w, "policy unavailable", http.StatusServiceUnavailable)
		return
	}
	r, state, err := s.prepareForward(r, p.TrustedKeyIdle())
	if err != nil {
		if r.Context().Err() != nil {
			abortCanceledRequest(w, r)
			return
		}
		http.Error(w, "credential state unavailable", http.StatusServiceUnavailable)
		return
	}
	target, err := state.config.target()
	if err != nil {
		http.Error(w, "upstream is not configured", http.StatusServiceUnavailable)
		return
	}

	dialHeaders := make(http.Header)
	copyHeadersFiltered(dialHeaders, r.Header, true, "Host", "Content-Length", "Accept-Encoding")
	proto := "http"
	if r.TLS != nil {
		proto = "https"
	}
	dialHeaders.Set("X-Forwarded-Proto", proto)
	if r.Host != "" {
		dialHeaders.Set("X-Forwarded-Host", r.Host)
	} else {
		dialHeaders.Del("X-Forwarded-Host")
	}
	s.applyForwardedHeaders(dialHeaders, r)

	shutdownCtx := s.wsContext
	if shutdownCtx == nil {
		shutdownCtx = context.Background()
	}
	dialCtx, dialCancel := context.WithCancel(shutdownCtx)
	defer dialCancel()
	stopReqCancel := context.AfterFunc(r.Context(), dialCancel)

	var rawMu sync.Mutex
	var upstreamRawConn net.Conn
	dialTraceCtx := httptrace.WithClientTrace(dialCtx, &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			rawMu.Lock()
			upstreamRawConn = info.Conn
			rawMu.Unlock()
		},
	})
	dialClient := &http.Client{
		Transport: s.transport,
		Timeout:   s.wsDialTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	upstreamConn, resp, err := websocket.Dial(dialTraceCtx, upstreamWSURL(target, r), &websocket.DialOptions{
		HTTPClient:      dialClient,
		HTTPHeader:      dialHeaders,
		Subprotocols:    parseSubprotocols(r.Header),
		CompressionMode: websocket.CompressionNoContextTakeover,
	})
	stopReqCancel()
	rawMu.Lock()
	upRaw := upstreamRawConn
	rawMu.Unlock()
	if resp != nil && resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil {
		if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			if resp.StatusCode == http.StatusUnauthorized {
				s.revokeCredential(r.Context(), state)
			}
			s.writeWSHandshakeError(w, resp)
			return
		}
		if shutdownCtx.Err() != nil {
			http.Error(w, "server shutting down", http.StatusServiceUnavailable)
			return
		}
		if r.Context().Err() != nil {
			abortCanceledRequest(w, r)
			return
		}
		if isTimeoutErr(err) || errors.Is(dialCtx.Err(), context.DeadlineExceeded) {
			http.Error(w, "upstream timed out", http.StatusGatewayTimeout)
			return
		}
		http.Error(w, "upstream unavailable", http.StatusBadGateway)
		return
	}

	coldTurnBypass := false
	if state != nil && !state.trusted && state.key != "" {
		s.learnCredential(r.Context(), state, credentialValue(r))
		state.trusted = true
		coldTurnBypass = true
	}

	if resp != nil {
		copyHeadersFiltered(w.Header(), resp.Header, true, "Content-Length")
	}
	var negotiatedSubprotocols []string
	if sp := upstreamConn.Subprotocol(); sp != "" {
		negotiatedSubprotocols = []string{sp}
	}
	s.reviewMu.Lock()
	if s.closed {
		s.reviewMu.Unlock()
		_ = upstreamConn.CloseNow()
		http.Error(w, "server shutting down", http.StatusServiceUnavailable)
		return
	}
	s.wsWG.Add(1)
	s.reviewMu.Unlock()
	defer s.wsWG.Done()

	readLimit := s.effectiveWSReadLimit(resp)
	if readLimit > 0 {
		w.Header().Set("x-codex-websocket-max-message-bytes", strconv.FormatInt(readLimit, 10))
	}
	captureW := &wsHijackCapture{ResponseWriter: w}
	clientConn, err := websocket.Accept(captureW, r, &websocket.AcceptOptions{
		Subprotocols:       negotiatedSubprotocols,
		InsecureSkipVerify: true,
		CompressionMode:    websocket.CompressionNoContextTakeover,
	})
	if err != nil {
		_ = upstreamConn.CloseNow()
		return
	}
	clientRaw := captureW.rawConn

	clientConn.SetReadLimit(readLimit)
	upstreamConn.SetReadLimit(readLimit)

	if shutdownCtx.Err() != nil {
		_ = clientConn.CloseNow()
		_ = upstreamConn.CloseNow()
		return
	}

	s.relayWebSocket(shutdownCtx, r, protocolName, state, coldTurnBypass, clientConn, upstreamConn, clientRaw, upRaw)
}

func wsStatusAllowsBody(status int) bool {
	return status >= 200 && status != http.StatusNoContent && status != http.StatusNotModified
}

func (s *Server) writeWSHandshakeError(w http.ResponseWriter, resp *http.Response) {
	enc := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	if (enc == "gzip" || enc == "x-gzip") && resp.Body != nil && wsStatusAllowsBody(resp.StatusCode) {
		gz, err := acquireGzipReader(io.LimitReader(resp.Body, maxWSHandshakeErrorBytes))
		if err == nil {
			defer releaseGzipReader(gz)
			copyHeadersFiltered(w.Header(), resp.Header, false, "Content-Length", "Content-Encoding")
			w.WriteHeader(resp.StatusCode)
			buf := s.buffers.Get()
			defer s.buffers.Put(buf)
			_, _ = io.CopyBuffer(w, io.LimitReader(gz, maxWSHandshakeErrorBytes), buf)
			return
		}
	}
	copyHeadersFiltered(w.Header(), resp.Header, false, "Content-Length")
	w.WriteHeader(resp.StatusCode)
	if resp.Body == nil || !wsStatusAllowsBody(resp.StatusCode) {
		return
	}
	buf := s.buffers.Get()
	defer s.buffers.Put(buf)
	_, _ = io.CopyBuffer(w, io.LimitReader(resp.Body, maxWSHandshakeErrorBytes), buf)
}

type wsHijackCapture struct {
	http.ResponseWriter
	rawConn net.Conn
}

func (h *wsHijackCapture) Unwrap() http.ResponseWriter {
	return h.ResponseWriter
}

func (h *wsHijackCapture) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, brw, err := http.NewResponseController(h.ResponseWriter).Hijack()
	if err == nil {
		h.rawConn = conn
	}
	return conn, brw, err
}

func closeWSBounded(conn *websocket.Conn, rawConn net.Conn, code websocket.StatusCode, reason string, timeout time.Duration) {
	if conn == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		_ = conn.Close(code, reason)
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		if rawConn != nil {
			_ = rawConn.SetDeadline(time.Now())
			_ = rawConn.Close()
		}
		_ = conn.CloseNow()
		<-done
	}
}

type wsSessionState struct {
	sessionModel       string
	coldTurnBypass     bool
	connFrozen         atomic.Bool
	frozenMu           sync.Mutex
	frozenKeys         map[string]struct{}
	clientStopped      atomic.Bool
	clientDraining     atomic.Bool
	clientReadPaused   atomic.Bool
	clientReadPauseGen atomic.Uint64
	tearingDown        atomic.Bool
	transcript         wsTranscriptState
	lastResponseID     atomic.Value
	clientWriteMu      sync.Mutex
}

func (ws *wsSessionState) markFrozen(keys ...string) {
	if ws == nil {
		return
	}
	ws.frozenMu.Lock()
	for _, k := range keys {
		if k == "" {
			continue
		}
		if ws.frozenKeys == nil {
			ws.frozenKeys = make(map[string]struct{}, len(keys))
		}
		ws.frozenKeys[k] = struct{}{}
	}
	ws.connFrozen.Store(true)
	ws.frozenMu.Unlock()
}

func (ws *wsSessionState) invalidateFrozen(matchSet map[string]struct{}) {
	if ws == nil || !ws.connFrozen.Load() {
		return
	}
	ws.frozenMu.Lock()
	defer ws.frozenMu.Unlock()
	if !ws.connFrozen.Load() {
		return
	}
	if len(matchSet) == 0 || len(ws.frozenKeys) == 0 {
		ws.connFrozen.Store(false)
		clear(ws.frozenKeys)
		return
	}
	for k := range matchSet {
		if _, ok := ws.frozenKeys[k]; ok {
			ws.connFrozen.Store(false)
			clear(ws.frozenKeys)
			return
		}
	}
}

func (ws *wsSessionState) getLastResponseID() string {
	if ws == nil {
		return ""
	}
	v, _ := ws.lastResponseID.Load().(string)
	return v
}

func (ws *wsSessionState) setLastResponseID(id string) {
	if ws == nil {
		return
	}
	ws.lastResponseID.Store(id)
}

type wsBlockError struct {
	eventID     string
	status      int
	errType     string
	code        string
	message     string
	closeCode   websocket.StatusCode
	closeReason string
	writeFrame  bool
}

type wsErrorPayload struct {
	EventID string             `json:"event_id"`
	Type    string             `json:"type"`
	Status  int                `json:"status"`
	Error   wsErrorBodyPayload `json:"error"`
}

type wsErrorBodyPayload struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeWSBlock(ctx context.Context, conn *websocket.Conn, writeMu *sync.Mutex, message string) error {
	return writeWSErrorFrame(ctx, conn, writeMu, "evt_sael_prompt_guard_blocked", http.StatusForbidden, "api_error", "prompt_guard_blocked", message)
}

func writeWSErrorFrame(ctx context.Context, conn *websocket.Conn, writeMu *sync.Mutex, eventID string, status int, errType, code, message string) error {
	if conn == nil {
		return nil
	}
	data, err := json.Marshal(wsErrorPayload{
		EventID: eventID,
		Type:    "error",
		Status:  status,
		Error: wsErrorBodyPayload{
			Type:    errType,
			Code:    code,
			Message: message,
		},
	})
	if err != nil {
		return err
	}
	if writeMu != nil {
		writeMu.Lock()
		defer writeMu.Unlock()
	}
	return conn.Write(ctx, websocket.MessageText, data)
}

type wsClientEvent struct {
	msgType websocket.MessageType
	payload []byte
	closeCE *websocket.CloseError
}

type wsClientQueue struct {
	mu      sync.Mutex
	items   []wsClientEvent
	bytes   int64
	itemCh  chan struct{}
	spaceCh chan struct{}
}

func newWSClientQueue() *wsClientQueue {
	return &wsClientQueue{
		items:   make([]wsClientEvent, 0, wsClientQueueMaxFrames+1),
		itemCh:  make(chan struct{}, 1),
		spaceCh: make(chan struct{}, 1),
	}
}

func (q *wsClientQueue) hasSpaceLocked() bool {
	return len(q.items) == 0 || (len(q.items) < wsClientQueueMaxFrames && q.bytes < wsClientQueueMaxBytes)
}

func (q *wsClientQueue) waitSpace(ctx context.Context, paused *atomic.Bool, pauseGen *atomic.Uint64) bool {
	for {
		q.mu.Lock()
		if q.hasSpaceLocked() {
			q.mu.Unlock()
			paused.Store(false)
			return true
		}
		if !paused.Swap(true) {
			pauseGen.Add(1)
		}
		q.mu.Unlock()
		select {
		case <-q.spaceCh:
		case <-ctx.Done():
			paused.Store(false)
			return false
		}
	}
}

func (q *wsClientQueue) push(ev wsClientEvent) {
	q.mu.Lock()
	q.items = append(q.items, ev)
	q.bytes += int64(len(ev.payload))
	select {
	case q.itemCh <- struct{}{}:
	default:
	}
	q.mu.Unlock()
}

func (q *wsClientQueue) pop(ctx context.Context) (wsClientEvent, bool) {
	for {
		q.mu.Lock()
		if len(q.items) > 0 {
			ev := q.items[0]
			q.items[0] = wsClientEvent{}
			q.items = q.items[1:]
			if len(q.items) == 0 {
				q.items = q.items[:0]
			}
			q.bytes -= int64(len(ev.payload))
			if q.hasSpaceLocked() {
				select {
				case q.spaceCh <- struct{}{}:
				default:
				}
			}
			q.mu.Unlock()
			return ev, true
		}
		q.mu.Unlock()
		select {
		case <-q.itemCh:
		case <-ctx.Done():
			return wsClientEvent{}, false
		}
	}
}

type wsRelay struct {
	server             *Server
	shutdownCtx        context.Context
	req                *http.Request
	state              *forwardState
	wsState            *wsSessionState
	clientConn         *websocket.Conn
	upstreamConn       *websocket.Conn
	clientRawConn      net.Conn
	upstreamRawConn    net.Conn
	relayCtx           context.Context
	relayCancel        context.CancelFunc
	turnCtx            context.Context
	idleStart          time.Time
	lastActivityNS     atomic.Int64
	upstreamDone       chan struct{}
	clientReadDone     chan struct{}
	clientReadDoneOnce sync.Once
	clientQueue        *wsClientQueue
}

func (r *wsRelay) writeTimeout() time.Duration {
	return r.server.effectiveWSWriteTimeout()
}

func (r *wsRelay) abortStalledClientWrite() {
	if r.clientRawConn != nil {
		_ = r.clientRawConn.SetWriteDeadline(time.Now())
		_ = r.clientRawConn.Close()
		return
	}
	if r.clientConn != nil {
		_ = r.clientConn.CloseNow()
	}
}

// lockClientWrite acquires clientWriteMu for teardown writes. If an in-flight
// upstream->client Write stalls past 200ms on a dead client socket, it forces
// the client socket closed so closePeers never deadlocks without canceling a
// context passed to coder/websocket.
func (r *wsRelay) lockClientWrite() (aborted bool) {
	var acquired atomic.Bool
	var didAbort atomic.Bool
	abortDone := make(chan struct{})
	timer := time.AfterFunc(200*time.Millisecond, func() {
		defer close(abortDone)
		if acquired.Load() {
			return
		}
		didAbort.Store(true)
		r.abortStalledClientWrite()
	})
	r.wsState.clientWriteMu.Lock()
	acquired.Store(true)
	if !timer.Stop() {
		<-abortDone
	}
	return didAbort.Load()
}

func (r *wsRelay) markActivity() {
	r.lastActivityNS.Store(int64(time.Since(r.idleStart)))
}

func (r *wsRelay) markClientReadDone() {
	r.clientReadDoneOnce.Do(func() {
		close(r.clientReadDone)
	})
}

func (r *wsRelay) awaitClientNormalClose() bool {
	if r.wsState.clientDraining.Load() {
		return true
	}
	if r.wsState.tearingDown.Load() || r.relayCtx.Err() != nil || r.shutdownCtx.Err() != nil {
		return false
	}
	timer := time.NewTimer(50 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-r.clientReadDone:
	case <-timer.C:
	case <-r.relayCtx.Done():
	case <-r.shutdownCtx.Done():
	}
	return r.wsState.clientDraining.Load()
}

// closePeers coordinates bounded close handshakes across both peers without
// deadlocking on stalled writes or canceling contexts passed to coder/websocket.
func (r *wsRelay) closePeers(code websocket.StatusCode, reason string, closeClient, closeUpstream bool, blockErr *wsBlockError) {
	r.wsState.clientStopped.Store(true)

	writeFrame := blockErr != nil && blockErr.writeFrame
	sendClientClose := closeClient && validWSCloseCode(code)
	if writeFrame || sendClientClose {
		aborted := r.lockClientWrite()
		if !aborted {
			var writeErr error
			if writeFrame {
				errWriteTimeout := min(2*time.Second, r.writeTimeout())
				writeCtx, writeCancel := context.WithTimeout(context.Background(), errWriteTimeout)
				if blockErr.eventID == "evt_sael_prompt_guard_blocked" {
					writeErr = writeWSBlock(writeCtx, r.clientConn, nil, blockErr.message)
				} else {
					writeErr = writeWSErrorFrame(writeCtx, r.clientConn, nil, blockErr.eventID, blockErr.status, blockErr.errType, blockErr.code, blockErr.message)
				}
				writeCancel()
			}
			if writeErr == nil && sendClientClose {
				closeWSBounded(r.clientConn, r.clientRawConn, code, reason, 200*time.Millisecond)
			} else if r.clientConn != nil {
				_ = r.clientConn.CloseNow()
			}
		} else if r.clientConn != nil {
			_ = r.clientConn.CloseNow()
		}
		r.wsState.clientWriteMu.Unlock()
	} else if r.clientConn != nil {
		_ = r.clientConn.CloseNow()
	}

	if closeUpstream && validWSCloseCode(code) {
		closeWSBounded(r.upstreamConn, r.upstreamRawConn, code, reason, 200*time.Millisecond)
	} else if r.upstreamConn != nil {
		_ = r.upstreamConn.CloseNow()
	}
	r.relayCancel()
}

func (r *wsRelay) runMaintenance() {
	pingInterval := r.server.wsPingInterval
	idleTimeout := r.server.wsIdleTimeout

	var pingTicker *time.Ticker
	var pingCh <-chan time.Time
	var pingTimeout time.Duration
	if pingInterval > 0 {
		pingTimeout = min(pingInterval, 5*time.Second)
		if idleTimeout > 0 && idleTimeout < pingTimeout {
			pingTimeout = idleTimeout
		}
		pingTicker = time.NewTicker(pingInterval)
		defer pingTicker.Stop()
		pingCh = pingTicker.C
	}

	var idleTimer *time.Timer
	var idleCh <-chan time.Time
	if idleTimeout > 0 {
		idleTimer = time.NewTimer(idleTimeout)
		defer idleTimer.Stop()
		idleCh = idleTimer.C
	}

	for {
		select {
		case <-r.relayCtx.Done():
			return
		case <-r.shutdownCtx.Done():
			return
		case <-idleCh:
			if r.wsState.tearingDown.Load() || r.wsState.clientDraining.Load() || r.relayCtx.Err() != nil || r.shutdownCtx.Err() != nil {
				return
			}
			idleFor := time.Since(r.idleStart) - time.Duration(r.lastActivityNS.Load())
			if idleFor < 0 {
				idleFor = 0
			}
			if idleFor < idleTimeout {
				idleTimer.Reset(idleTimeout - idleFor)
				continue
			}
			if r.wsState.tearingDown.CompareAndSwap(false, true) {
				r.closePeers(websocket.StatusNormalClosure, "idle timeout", true, true, nil)
			}
			return
		case <-pingCh:
			if r.wsState.tearingDown.Load() || r.wsState.clientDraining.Load() || r.relayCtx.Err() != nil {
				return
			}
			pingCtx, pingCancel := context.WithTimeout(context.Background(), pingTimeout)
			upErrCh := make(chan error, 1)
			go func() { upErrCh <- r.upstreamConn.Ping(pingCtx) }()

			// coder/websocket's Conn.Ping requires an active reader to deliver Pong;
			// skip client Ping when readClient is intentionally paused for backpressure.
			pauseGenBefore := r.wsState.clientReadPauseGen.Load()
			clientPausedBefore := r.wsState.clientReadPaused.Load()
			var clientErrCh chan error
			if !r.wsState.clientStopped.Load() && !clientPausedBefore {
				clientErrCh = make(chan error, 1)
				go func() { clientErrCh <- r.clientConn.Ping(pingCtx) }()
			}

			// Wait for both pings before canceling pingCtx so upstreamConn.Ping is
			// never aborted mid-writeFrame while the client is draining.
			upErr := <-upErrCh
			var clientErr error
			if clientErrCh != nil {
				clientErr = <-clientErrCh
			}
			pingCancel()

			if clientErr != nil && errors.Is(clientErr, context.DeadlineExceeded) &&
				(r.wsState.clientReadPaused.Load() || r.wsState.clientReadPauseGen.Load() != pauseGenBefore) {
				clientErr = nil
			}
			if clientErr != nil && r.awaitClientNormalClose() {
				return
			}
			if upErr != nil || clientErr != nil {
				if r.wsState.tearingDown.Load() || r.wsState.clientDraining.Load() || r.relayCtx.Err() != nil || r.shutdownCtx.Err() != nil {
					return
				}
				if r.wsState.tearingDown.CompareAndSwap(false, true) {
					r.closePeers(websocket.StatusGoingAway, "keepalive timeout", true, true, nil)
				}
				return
			}
		}
	}
}

func (r *wsRelay) pumpUpstream() {
	defer close(r.upstreamDone)
	for {
		msgType, payload, err := r.upstreamConn.Read(context.Background())
		if err != nil {
			if r.wsState.tearingDown.Load() || r.wsState.clientDraining.Load() || r.relayCtx.Err() != nil || r.shutdownCtx.Err() != nil {
				return
			}
			if r.wsState.tearingDown.CompareAndSwap(false, true) {
				var code websocket.StatusCode
				var reason string
				var ce websocket.CloseError
				if errors.As(err, &ce) && validWSCloseCode(ce.Code) {
					code = ce.Code
					reason = trimCloseReason(ce.Reason)
				}
				r.closePeers(code, reason, true, false, nil)
			}
			return
		}
		r.markActivity()
		r.server.observeWSUpstreamFrame(r.relayCtx, r.state, r.wsState, msgType, payload)
		r.wsState.clientWriteMu.Lock()
		stopped := r.wsState.clientStopped.Load()
		draining := r.wsState.clientDraining.Load()
		if stopped || r.relayCtx.Err() != nil {
			r.wsState.clientWriteMu.Unlock()
			if draining && !r.wsState.tearingDown.Load() && r.relayCtx.Err() == nil && r.shutdownCtx.Err() == nil {
				continue
			}
			return
		}
		err = writeWSMessage(r.clientConn, r.writeTimeout(), msgType, payload)
		r.wsState.clientWriteMu.Unlock()
		if err != nil {
			if (r.wsState.clientDraining.Load() || r.awaitClientNormalClose()) &&
				!r.wsState.tearingDown.Load() && r.relayCtx.Err() == nil && r.shutdownCtx.Err() == nil {
				continue
			}
			if r.wsState.tearingDown.CompareAndSwap(false, true) {
				r.closePeers(0, "", true, true, nil)
			}
			return
		}
	}
}

func (r *wsRelay) drainUpstreamOnNormalClose(ce websocket.CloseError) {
	r.wsState.clientDraining.Store(true)
	r.wsState.clientStopped.Store(true)
	if r.server.wsDrainTimeout > 0 {
		timer := time.NewTimer(r.server.wsDrainTimeout)
		select {
		case <-r.upstreamDone:
			timer.Stop()
		case <-r.shutdownCtx.Done():
			timer.Stop()
			return
		case <-r.relayCtx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
	if r.wsState.tearingDown.CompareAndSwap(false, true) {
		r.closePeers(ce.Code, trimCloseReason(ce.Reason), false, true, nil)
	}
}

func (r *wsRelay) readClient() {
	defer r.markClientReadDone()
	for {
		if !r.clientQueue.waitSpace(r.relayCtx, &r.wsState.clientReadPaused, &r.wsState.clientReadPauseGen) {
			return
		}
		msgType, payload, err := r.clientConn.Read(context.Background())
		if err != nil {
			if r.wsState.tearingDown.Load() || r.relayCtx.Err() != nil || r.shutdownCtx.Err() != nil {
				return
			}
			var ce websocket.CloseError
			if errors.As(err, &ce) && ce.Code == websocket.StatusNormalClosure {
				// Mark client closing immediately so keepalive stops pinging the closed client
				// while any previously read turn finishes moderation before upstream drain.
				r.wsState.clientDraining.Store(true)
				r.wsState.clientStopped.Store(true)
				r.markClientReadDone()
				r.clientQueue.push(wsClientEvent{closeCE: &ce})
				return
			}
			if r.wsState.tearingDown.CompareAndSwap(false, true) {
				r.markClientReadDone()
				var code websocket.StatusCode
				var reason string
				if errors.As(err, &ce) && validWSCloseCode(ce.Code) {
					code = ce.Code
					reason = trimCloseReason(ce.Reason)
				}
				r.closePeers(code, reason, false, true, nil)
			}
			return
		}
		r.markActivity()
		r.clientQueue.push(wsClientEvent{msgType: msgType, payload: payload})
	}
}

func (r *wsRelay) processClientFrames() {
	for {
		ev, ok := r.clientQueue.pop(r.relayCtx)
		if !ok {
			return
		}
		if r.wsState.tearingDown.Load() || r.relayCtx.Err() != nil || r.shutdownCtx.Err() != nil {
			return
		}
		if ev.closeCE != nil {
			r.drainUpstreamOnNormalClose(*ev.closeCE)
			return
		}
		forward := true
		var blockErr *wsBlockError
		if ev.msgType == websocket.MessageText || ev.msgType == websocket.MessageBinary {
			var parsed protocol.ParsedJSON
			parseErr := protocol.ParseJSONInto(ev.payload, &parsed)
			if parseErr == nil {
				if eventType, isObject := parseWSEventTypeParsed(&parsed); isObject && eventType == "session.update" {
					if updateErr := updateWSSessionFromUpdateParsed(r.wsState, &parsed); updateErr != nil {
						forward, blockErr = r.server.handleWSSessionUpdateError(r.turnCtx, r.state, r.wsState, updateErr)
					}
				} else if isObject && isWSControlEvent(eventType) {
					if conflict := parsed.ConflictMask(protocol.WSGuardedMask); conflict != "" {
						forward, blockErr = r.server.handleWSSessionUpdateError(r.turnCtx, r.state, r.wsState, fmt.Errorf("conflicting %s field", conflict))
					} else if nested := parsed.NestedConflict(); nested != "" {
						forward, blockErr = r.server.handleWSSessionUpdateError(r.turnCtx, r.state, r.wsState, fmt.Errorf("conflicting %s field", nested))
					}
					// Explicit non-create control events forward verbatim without consuming coldTurnBypass.
				} else {
					forward, blockErr = r.server.handleWSTurnParsed(r.turnCtx, r.req, r.state, r.wsState, ev.msgType, ev.payload, &parsed, nil)
				}
			} else {
				forward, blockErr = r.server.handleWSTurnParsed(r.turnCtx, r.req, r.state, r.wsState, ev.msgType, ev.payload, nil, parseErr)
			}
		}
		if !forward {
			if blockErr == nil {
				if r.shutdownCtx.Err() != nil || r.wsState.tearingDown.Load() {
					return
				}
				if r.wsState.tearingDown.CompareAndSwap(false, true) {
					r.closePeers(0, "", true, true, nil)
				}
				return
			}
			if r.wsState.tearingDown.CompareAndSwap(false, true) {
				r.closePeers(blockErr.closeCode, trimCloseReason(blockErr.closeReason), true, true, blockErr)
			}
			return
		}
		if r.wsState.tearingDown.Load() || r.shutdownCtx.Err() != nil {
			return
		}
		if err := writeWSMessage(r.upstreamConn, r.writeTimeout(), ev.msgType, ev.payload); err != nil {
			if !r.wsState.tearingDown.Load() && r.wsState.tearingDown.CompareAndSwap(false, true) {
				r.closePeers(0, "", true, true, nil)
			}
			return
		}
	}
}

func (s *Server) relayWebSocket(
	shutdownCtx context.Context,
	r *http.Request,
	_ string,
	state *forwardState,
	coldTurnBypass bool,
	clientConn, upstreamConn *websocket.Conn,
	clientRawConn, upstreamRawConn net.Conn,
) {
	defer func() {
		_ = clientConn.CloseNow()
		_ = upstreamConn.CloseNow()
	}()
	if shutdownCtx == nil {
		shutdownCtx = context.Background()
	}

	relayCtx, relayCancel := context.WithCancel(context.Background())
	defer relayCancel()
	turnCtx, turnCancel := context.WithCancel(shutdownCtx)
	defer turnCancel()
	stopTurnLink := context.AfterFunc(relayCtx, turnCancel)
	defer stopTurnLink()

	wsState := &wsSessionState{coldTurnBypass: coldTurnBypass}
	wsState.lastResponseID.Store("")
	s.registerWSSession(wsState)
	defer s.unregisterWSSession(wsState)

	relay := &wsRelay{
		server:          s,
		shutdownCtx:     shutdownCtx,
		req:             r,
		state:           state,
		wsState:         wsState,
		clientConn:      clientConn,
		upstreamConn:    upstreamConn,
		clientRawConn:   clientRawConn,
		upstreamRawConn: upstreamRawConn,
		relayCtx:        relayCtx,
		relayCancel:     relayCancel,
		turnCtx:         turnCtx,
		idleStart:       time.Now(),
		upstreamDone:    make(chan struct{}),
		clientReadDone:  make(chan struct{}),
		clientQueue:     newWSClientQueue(),
	}

	if shutdownCtx.Done() != nil {
		shutdownDone := make(chan struct{})
		stopShutdown := context.AfterFunc(shutdownCtx, func() {
			defer close(shutdownDone)
			if relay.wsState.tearingDown.CompareAndSwap(false, true) {
				relay.closePeers(websocket.StatusGoingAway, "server shutting down", true, true, nil)
			}
		})
		defer func() {
			if !stopShutdown() {
				<-shutdownDone
			}
		}()
	}

	var wg sync.WaitGroup
	start := func(fn func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn()
		}()
	}
	if s.wsPingInterval > 0 || s.wsIdleTimeout > 0 {
		start(relay.runMaintenance)
	}
	start(relay.pumpUpstream)
	start(relay.readClient)

	relay.processClientFrames()
	wg.Wait()
}

func parseWSEventTypeParsed(parsed *protocol.ParsedJSON) (eventType string, isObject bool) {
	if parsed == nil || !parsed.IsObject() {
		return "", false
	}
	if parsed.HasConflict(protocol.FieldType) {
		return "", false
	}
	rawType, ok := parsed.Raw(protocol.FieldType)
	if !ok {
		return "", true
	}
	if len(rawType) == 0 || rawType[0] != '"' {
		return "", false
	}
	typ, err := protocol.DecodeJSONString(rawType)
	if err != nil {
		return "", false
	}
	return strings.ToLower(strings.TrimSpace(typ)), true
}

func isWSControlEvent(eventType string) bool {
	switch eventType {
	case "ping", "pong", "response.cancel",
		"conversation.item.truncate", "conversation.item.delete", "conversation.item.retrieve",
		"output_audio_buffer.clear":
		return true
	default:
		return strings.HasPrefix(eventType, "input_audio_buffer.") ||
			strings.HasPrefix(eventType, "output_audio_buffer.") ||
			strings.HasPrefix(eventType, "transcription_session.")
	}
}

func updateWSSessionFromUpdateParsed(wsState *wsSessionState, parsed *protocol.ParsedJSON) error {
	if parsed == nil || !parsed.IsObject() {
		return errors.New("invalid JSON request")
	}
	if parsed.HasConflict(protocol.FieldSession) {
		return errors.New("conflicting session field")
	}
	if conflict := parsed.ConflictMask(protocol.WSGuardedMask); conflict != "" {
		return fmt.Errorf("conflicting %s field", conflict)
	}
	if nested := parsed.NestedConflict(); nested != "" {
		return fmt.Errorf("conflicting %s field", nested)
	}
	rawSession, hasSession := parsed.Raw(protocol.FieldSession)
	if !hasSession || bytes.Equal(bytes.TrimSpace(rawSession), []byte("null")) {
		return nil
	}
	var sess protocol.ParsedJSON
	if protocol.ParseJSONInto(rawSession, &sess) != nil || !sess.IsObject() {
		return errors.New("invalid session object")
	}
	if sess.HasConflict(protocol.FieldModel) {
		return errors.New("conflicting model field")
	}
	if sess.HasConflict(protocol.FieldInstructions) {
		return errors.New("conflicting instructions field")
	}
	var model string
	hasValidModel := false
	if rawModel, hasModel := sess.Raw(protocol.FieldModel); hasModel && !bytes.Equal(bytes.TrimSpace(rawModel), []byte("null")) {
		decoded, err := protocol.DecodeJSONString(rawModel)
		if err != nil {
			return errors.New("invalid session.model")
		}
		model = decoded
		hasValidModel = true
	}
	if wsState == nil {
		return nil
	}
	if hasValidModel {
		wsState.sessionModel = model
	}
	if rawInstructions, hasInstructions := sess.Raw(protocol.FieldInstructions); hasInstructions {
		wsState.transcript.instructions = slices.Clone(rawInstructions)
		wsState.transcript.hasInstructions = true
	}
	return nil
}

func (s *Server) seedWSStateBestEffortParsed(r *http.Request, credential string, parsed *protocol.ParsedJSON, wsState *wsSessionState) {
	if wsState == nil || parsed == nil || !parsed.IsObject() {
		return
	}
	if parsed.ConflictMask(protocol.WSSeedMask) != "" || parsed.NestedConflict() != "" {
		return
	}
	if rawModel, ok := parsed.Raw(protocol.FieldModel); ok && len(rawModel) > 0 && rawModel[0] == '"' {
		if model, err := protocol.DecodeJSONString(rawModel); err == nil && model != "" {
			wsState.sessionModel = model
		}
	}
	var prevRespID string
	if rawPrev, ok := parsed.Raw(protocol.FieldPreviousResponseID); ok && len(rawPrev) > 0 && rawPrev[0] == '"' {
		prevRespID, _ = protocol.DecodeJSONString(rawPrev)
	}
	prevRespID = strings.TrimSpace(prevRespID)
	if prevRespID == "" {
		wsState.setLastResponseID("")
	}
	_ = sessionPlanForParsedWSFrame(r, credential, s.clientIP(r), parsed, &wsState.transcript, prevRespID)
}

type wsAdmissionResult struct {
	policy           policy.Policy
	moderated        bool
	bypass           string
	coldBypassUsed   bool
	gatewayErrReason string
}

func (s *Server) checkWSAdmission(ctx context.Context, state *forwardState, wsState *wsSessionState, consumeColdTurn bool) wsAdmissionResult {
	p, err := s.Store.Policy(ctx)
	if err != nil {
		return wsAdmissionResult{gatewayErrReason: "policy unavailable"}
	}
	if !p.Enabled {
		return wsAdmissionResult{policy: p, bypass: "disabled"}
	}
	if !slices.ContainsFunc(p.Scenes, func(scene policy.Scene) bool { return scene.AppliesTo("openai_responses") }) {
		return wsAdmissionResult{policy: p, bypass: "no_scene"}
	}
	credential := ""
	if state != nil {
		credential = state.key
	}
	if wsState != nil && wsState.coldTurnBypass {
		if consumeColdTurn {
			wsState.coldTurnBypass = false
		}
		return wsAdmissionResult{policy: p, bypass: "untrusted_key", coldBypassUsed: consumeColdTurn}
	}
	if credential == "" {
		return wsAdmissionResult{policy: p, bypass: "untrusted_key"}
	}
	if s.Security == nil {
		return wsAdmissionResult{gatewayErrReason: "credential state unavailable"}
	}
	trusted, err := s.Security.TrustedKey(ctx, credential, p.TrustedKeyIdle())
	if err != nil {
		return wsAdmissionResult{gatewayErrReason: "credential state unavailable"}
	}
	if !trusted {
		return wsAdmissionResult{policy: p, bypass: "untrusted_key"}
	}
	return wsAdmissionResult{policy: p, moderated: true}
}

func (s *Server) handleWSSessionUpdateError(ctx context.Context, state *forwardState, wsState *wsSessionState, updateErr error) (bool, *wsBlockError) {
	adm := s.checkWSAdmission(ctx, state, wsState, false)
	if adm.gatewayErrReason != "" {
		return false, &wsBlockError{
			closeCode:   websocket.StatusInternalError,
			closeReason: adm.gatewayErrReason,
		}
	}
	if !adm.moderated {
		return true, nil
	}
	requestID := newID()
	count := Count{
		ID:       requestID,
		Time:     time.Now().UTC(),
		Protocol: "openai_responses",
		Outcome:  "invalid_json",
	}
	s.observeIngress(ctx, count)
	s.recordCount(count)
	return false, wsInvalidRequestError(updateErr.Error())
}

func wsInvalidRequestError(message string) *wsBlockError {
	return &wsBlockError{
		eventID:     "evt_sael_invalid_request",
		status:      http.StatusBadRequest,
		errType:     "invalid_request_error",
		code:        "invalid_request",
		message:     message,
		closeCode:   websocket.StatusPolicyViolation,
		closeReason: "invalid request",
		writeFrame:  true,
	}
}

func (s *Server) handleWSTurn(
	connCtx context.Context,
	r *http.Request,
	state *forwardState,
	wsState *wsSessionState,
	msgType websocket.MessageType,
	payload []byte,
) (forward bool, blockErr *wsBlockError) {
	var parsed protocol.ParsedJSON
	parseErr := protocol.ParseJSONInto(payload, &parsed)
	var parsedPtr *protocol.ParsedJSON
	if parseErr == nil {
		parsedPtr = &parsed
	}
	return s.handleWSTurnParsed(connCtx, r, state, wsState, msgType, payload, parsedPtr, parseErr)
}

func (s *Server) handleWSTurnParsed(
	connCtx context.Context,
	r *http.Request,
	state *forwardState,
	wsState *wsSessionState,
	msgType websocket.MessageType,
	payload []byte,
	parsed *protocol.ParsedJSON,
	parseErr error,
) (forward bool, blockErr *wsBlockError) {
	if msgType != websocket.MessageText && msgType != websocket.MessageBinary {
		return true, nil
	}
	if r == nil {
		r = &http.Request{Method: http.MethodGet, URL: &url.URL{Path: "/v1/responses"}, Header: make(http.Header)}
	}
	turnCtx := connCtx
	if turnCtx == nil {
		turnCtx = context.Background()
	}
	requestID := newID()
	count := Count{
		ID:       requestID,
		Time:     time.Now().UTC(),
		Protocol: "openai_responses",
		Outcome:  "request_error",
	}
	bypass := func(outcome string) (bool, *wsBlockError) {
		count.Outcome = outcome
		s.observeIngress(turnCtx, count)
		s.recordCount(count)
		return true, nil
	}

	credential := ""
	if state != nil {
		credential = state.key
	}
	adm := s.checkWSAdmission(turnCtx, state, wsState, true)
	if adm.gatewayErrReason != "" {
		count.Outcome = "gateway_error"
		s.observeIngress(turnCtx, count)
		s.recordCount(count)
		return false, &wsBlockError{
			closeCode:   websocket.StatusInternalError,
			closeReason: adm.gatewayErrReason,
		}
	}
	if !adm.moderated {
		if adm.coldBypassUsed && parseErr == nil {
			s.seedWSStateBestEffortParsed(r, credential, parsed, wsState)
		}
		return bypass(adm.bypass)
	}
	p := adm.policy

	invalidReq := func(msg string) (bool, *wsBlockError) {
		count.Outcome = "invalid_json"
		s.observeIngress(turnCtx, count)
		s.recordCount(count)
		return false, wsInvalidRequestError(msg)
	}

	if parseErr != nil || parsed == nil || !parsed.IsObject() {
		return invalidReq("invalid JSON request")
	}
	if conflict := parsed.ConflictMask(protocol.WSGuardedMask); conflict != "" {
		return invalidReq("conflicting " + conflict + " field")
	}
	if parsed.HasConflict(protocol.FieldResponse) {
		return invalidReq("unexpected response object on response.create")
	}
	if rawResp, ok := parsed.Raw(protocol.FieldResponse); ok {
		trimmed := bytes.TrimSpace(rawResp)
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			return invalidReq("unexpected response object on response.create")
		}
	}
	frameModel, err := protocol.ExtractModelParsed(parsed)
	if err != nil {
		if errors.Is(err, protocol.ErrConflictingModel) {
			return invalidReq("conflicting model field")
		}
		return invalidReq("invalid JSON request")
	}

	model := frameModel
	if model != "" {
		if wsState != nil {
			wsState.sessionModel = model
		}
	} else if wsState != nil {
		model = wsState.sessionModel
	}
	count.Model = model
	applies := func(scene policy.Scene) bool {
		return scene.AppliesTo(count.Protocol) && scene.AppliesToModel(model)
	}
	if !slices.ContainsFunc(p.Scenes, applies) {
		s.seedWSStateBestEffortParsed(r, credential, parsed, wsState)
		return bypass("no_scene")
	}

	meta, err := protocol.ExtractParsed("/v1/responses", parsed)
	if err != nil {
		if errors.Is(err, protocol.ErrConflictingField) {
			return invalidReq(err.Error())
		}
		return invalidReq("invalid JSON request")
	}
	if meta.Model == "" {
		meta.Model = model
	}
	prevRespID := strings.TrimSpace(meta.Parameters.PreviousResponseID)
	if prevRespID == "" && wsState != nil {
		wsState.setLastResponseID("")
	}
	var transcript *wsTranscriptState
	if wsState != nil {
		transcript = &wsState.transcript
	}
	blockPlan := sessionPlanForParsedWSFrame(r, credential, s.clientIP(r), parsed, transcript, prevRespID)
	if prevRespID != "" && wsState != nil {
		if key := wsResponseBlockKey(credential, wsState.getLastResponseID()); key != "" && !slices.Contains(blockPlan.extraKeys, key) {
			blockPlan.extraKeys = append(blockPlan.extraKeys, key)
		}
	}

	if wsState != nil && wsState.connFrozen.Load() &&
		slices.ContainsFunc(p.Scenes, func(scene policy.Scene) bool { return applies(scene) && scene.SessionBlockEnabled }) {
		count.UserInput = meta.Text != ""
		s.observeIngress(turnCtx, count)
		meta.SessionID = requestSession(r, meta.SessionID)
		if meta.SessionID == "" {
			meta.SessionID = blockPlan.sessionID
		}
		event := s.baseEvent(r, "ws", requestID, "application/json", int64(len(payload)), meta, p)
		if event.CredentialID == "" {
			event.CredentialID = credential
		}
		event.sessionPlan = &blockPlan
		switch {
		case meta.SessionID != "":
			event.SessionSource = "explicit"
			event.SessionRef = shortSessionRef(meta.SessionID)
		case len(blockPlan.extraKeys) > 0:
			event.SessionSource = "explicit"
			event.SessionRef = shortSessionRef(blockPlan.extraKeys[0])
		}
		count.Outcome = "session_blocked"
		event.Kind = "warning"
		event.Decision = policy.Decision{Action: policy.Block}
		event.ErrorKind = "session_blocked"
		s.writeEvent(turnCtx, event)
		s.recordCount(count)
		return false, wsPromptGuardBlockError(p.FormatBlockMessage(requestID, r.URL.Path, meta.Model))
	}

	res := s.evaluateTurn(turnCtx, r, "ws", requestID, "application/json", int64(len(payload)), p, state, meta, count, blockPlan, applies)
	if res.canceled {
		return false, nil
	}
	if res.blocked {
		if res.frozen && wsState != nil {
			transcript := blockPlan.history()
			keys := make([]string, 0, 4+len(blockPlan.extraKeys))
			if blockPlan.explicit != "" {
				keys = append(keys, blockPlan.explicit)
			}
			keys = append(keys, blockPlan.extraKeys...)
			if transcript.scope != "" {
				keys = append(keys, transcript.scope)
			}
			if transcript.exact != "" {
				keys = append(keys, transcript.exact)
			}
			if transcript.preLatest != "" {
				keys = append(keys, transcript.preLatest)
			}
			wsState.markFrozen(keys...)
		}
		return false, wsPromptGuardBlockError(res.blockMessage)
	}
	return true, nil
}

func wsPromptGuardBlockError(message string) *wsBlockError {
	return &wsBlockError{
		eventID:     "evt_sael_prompt_guard_blocked",
		status:      http.StatusForbidden,
		errType:     "api_error",
		code:        "prompt_guard_blocked",
		message:     message,
		closeCode:   websocket.StatusPolicyViolation,
		closeReason: "prompt guard blocked",
		writeFrame:  true,
	}
}

var wsObservedUpstreamTypes = [...]string{
	"response.created",
	"response.completed",
	"response.done",
	"response.failed",
	"response.incomplete",
	"response.cancelled",
	"response.canceled",
	"error",
}

type wsUpstreamErrorDetail struct {
	Type       json.RawMessage `json:"type"`
	Code       json.RawMessage `json:"code"`
	Status     json.RawMessage `json:"status"`
	StatusCode json.RawMessage `json:"status_code"`
}

type wsUpstreamResponse struct {
	ID    json.RawMessage `json:"id"`
	Error json.RawMessage `json:"error"`
}

type wsUpstreamEvent struct {
	Type       json.RawMessage `json:"type"`
	ID         json.RawMessage `json:"id"`
	ResponseID json.RawMessage `json:"response_id"`
	Status     json.RawMessage `json:"status"`
	StatusCode json.RawMessage `json:"status_code"`
	Response   json.RawMessage `json:"response"`
	Error      json.RawMessage `json:"error"`
}

func isWSTerminalResponseEvent(eventType string) bool {
	switch eventType {
	case "response.completed", "response.done", "response.failed", "response.incomplete", "response.cancelled", "response.canceled":
		return true
	default:
		return false
	}
}

func wsRawJSONString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	s, err := protocol.DecodeJSONString(raw)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

func isWSRawUnauthorized(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return false
	}
	if raw[0] == '"' {
		return wsRawJSONString(raw) == "401"
	}
	return bytes.Equal(raw, []byte("401"))
}

func isWSAuthErrorDetail(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return false
	}
	var detail wsUpstreamErrorDetail
	if json.Unmarshal(raw, &detail) != nil {
		return false
	}
	if isWSRawUnauthorized(detail.Status) || isWSRawUnauthorized(detail.StatusCode) {
		return true
	}
	code := strings.ToLower(wsRawJSONString(detail.Code))
	errType := strings.ToLower(wsRawJSONString(detail.Type))
	return code == "authentication_error" || code == "invalid_api_key" ||
		errType == "authentication_error" || errType == "invalid_api_key"
}

func extractWSUpstreamResponseID(eventType string, evt *wsUpstreamEvent, resp *wsUpstreamResponse) string {
	if resp != nil {
		if id := wsRawJSONString(resp.ID); id != "" {
			return id
		}
	}
	if evt == nil {
		return ""
	}
	if id := wsRawJSONString(evt.ResponseID); id != "" {
		return id
	}
	if isWSTerminalResponseEvent(eventType) {
		if id := wsRawJSONString(evt.ID); id != "" {
			return id
		}
	}
	return ""
}

// peekWSUpstreamTypeFast inspects the leading top-level "type" field of an
// upstream Responses WS JSON event in O(1) without scanning the full frame
// body. It returns decided=false whenever the payload does not start with a
// plain ASCII "type" string so callers fall back to protocol.PeekTopLevelStringFold.
func peekWSUpstreamTypeFast(payload []byte) (matchedType string, matched bool, decided bool) {
	n := len(payload)
	i := 0
	for i < n && (payload[i] == ' ' || payload[i] == '\t' || payload[i] == '\r' || payload[i] == '\n') {
		i++
	}
	if i >= n || payload[i] != '{' {
		return "", false, false
	}
	i++
	for i < n && (payload[i] == ' ' || payload[i] == '\t' || payload[i] == '\r' || payload[i] == '\n') {
		i++
	}
	if i+6 > n || payload[i] != '"' || payload[i+1] != 't' || payload[i+2] != 'y' || payload[i+3] != 'p' || payload[i+4] != 'e' || payload[i+5] != '"' {
		return "", false, false
	}
	i += 6
	for i < n && (payload[i] == ' ' || payload[i] == '\t' || payload[i] == '\r' || payload[i] == '\n') {
		i++
	}
	if i >= n || payload[i] != ':' {
		return "", false, false
	}
	i++
	for i < n && (payload[i] == ' ' || payload[i] == '\t' || payload[i] == '\r' || payload[i] == '\n') {
		i++
	}
	if i >= n || payload[i] != '"' {
		return "", false, false
	}
	i++
	valStart := i
	for i < n {
		c := payload[i]
		if c == '"' {
			break
		}
		if c == '\\' || c < 0x20 || c >= 0x80 {
			return "", false, false
		}
		i++
	}
	if i >= n || payload[i] != '"' {
		return "", false, false
	}
	valEnd := i
	i++
	for i < n && (payload[i] == ' ' || payload[i] == '\t' || payload[i] == '\r' || payload[i] == '\n') {
		i++
	}
	if i >= n || (payload[i] != ',' && payload[i] != '}') {
		return "", false, false
	}
	// Trim ASCII whitespace inside the quoted type value.
	for valStart < valEnd && (payload[valStart] == ' ' || payload[valStart] == '\t' || payload[valStart] == '\r' || payload[valStart] == '\n') {
		valStart++
	}
	for valEnd > valStart && (payload[valEnd-1] == ' ' || payload[valEnd-1] == '\t' || payload[valEnd-1] == '\r' || payload[valEnd-1] == '\n') {
		valEnd--
	}
	val := payload[valStart:valEnd]
	for _, target := range wsObservedUpstreamTypes {
		if len(val) != len(target) {
			continue
		}
		eq := true
		for j := 0; j < len(val); j++ {
			a, b := val[j], target[j]
			if a == b {
				continue
			}
			if a >= 'A' && a <= 'Z' {
				a += 'a' - 'A'
			}
			if a != b {
				eq = false
				break
			}
		}
		if eq {
			return target, true, true
		}
	}
	return "", false, true
}

func (s *Server) observeWSUpstreamFrame(ctx context.Context, state *forwardState, wsState *wsSessionState, msgType websocket.MessageType, payload []byte) {
	if msgType != websocket.MessageText && msgType != websocket.MessageBinary {
		return
	}
	matchedType, ok, decided := peekWSUpstreamTypeFast(payload)
	if !decided {
		matchedType, ok = protocol.PeekTopLevelStringFold(payload, "type", wsObservedUpstreamTypes[:]...)
	}
	if !ok {
		return
	}
	var evt wsUpstreamEvent
	if json.Unmarshal(payload, &evt) != nil {
		return
	}
	eventType := strings.ToLower(wsRawJSONString(evt.Type))
	if eventType == "" {
		eventType = matchedType
	}
	var resp wsUpstreamResponse
	var respPtr *wsUpstreamResponse
	if trimmed := bytes.TrimSpace(evt.Response); len(trimmed) > 0 && trimmed[0] == '{' {
		if json.Unmarshal(trimmed, &resp) == nil {
			respPtr = &resp
		}
	}
	if wsState != nil {
		if id := extractWSUpstreamResponseID(eventType, &evt, respPtr); id != "" {
			wsState.setLastResponseID(id)
		}
	}
	if eventType == "error" || eventType == "response.failed" {
		isAuthErr := isWSRawUnauthorized(evt.Status) ||
			isWSRawUnauthorized(evt.StatusCode) ||
			isWSAuthErrorDetail(evt.Error) ||
			(respPtr != nil && isWSAuthErrorDetail(respPtr.Error))
		if isAuthErr {
			s.revokeCredential(ctx, state)
		}
	}
}

func validWSCloseCode(code websocket.StatusCode) bool {
	if code >= 3000 && code <= 4999 {
		return true
	}
	return code >= websocket.StatusNormalClosure &&
		code <= websocket.StatusBadGateway &&
		code != 1004 &&
		code != websocket.StatusNoStatusRcvd &&
		code != websocket.StatusAbnormalClosure
}

func trimCloseReason(reason string) string {
	if len(reason) <= 123 {
		return reason
	}
	trimmed := reason[:123]
	for trimmed != "" && !utf8.ValidString(trimmed) {
		trimmed = trimmed[:len(trimmed)-1]
	}
	return trimmed
}
