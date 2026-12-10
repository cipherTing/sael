package gateway

import (
	"bufio"
	"bytes"
	"context"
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

const defaultWSReadLimit int64 = 64 << 20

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
	if path == "/v1/responses" {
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

func (s *Server) proxyWebSocket(w http.ResponseWriter, r *http.Request, protocolName string) {
	s.reviewMu.Lock()
	closed := s.closed
	s.reviewMu.Unlock()
	if closed {
		http.Error(w, "server shutting down", http.StatusServiceUnavailable)
		return
	}

	p, err := s.Store.Policy(r.Context())
	if err != nil {
		http.Error(w, "policy unavailable", http.StatusServiceUnavailable)
		return
	}
	r, state, err := s.prepareForward(r, p.TrustedKeyIdle())
	if err != nil {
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
		CompressionMode: websocket.CompressionContextTakeover,
	})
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
			var body []byte
			if resp.Body != nil {
				body, _ = io.ReadAll(resp.Body)
			}
			copyHeadersFiltered(w.Header(), resp.Header, false, "Content-Length")
			if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusNotModified &&
				(len(body) > 0 || resp.Header.Get("Content-Length") != "") {
				w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			}
			w.WriteHeader(resp.StatusCode)
			if len(body) > 0 && resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusNotModified {
				_, _ = w.Write(body)
			}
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
	closedBeforeAccept := s.closed
	s.reviewMu.Unlock()
	if closedBeforeAccept {
		_ = upstreamConn.CloseNow()
		http.Error(w, "server shutting down", http.StatusServiceUnavailable)
		return
	}
	captureW := &wsHijackCapture{ResponseWriter: w}
	clientConn, err := websocket.Accept(captureW, r, &websocket.AcceptOptions{
		Subprotocols:       negotiatedSubprotocols,
		InsecureSkipVerify: true,
		CompressionMode:    websocket.CompressionContextTakeover,
	})
	if err != nil {
		_ = upstreamConn.CloseNow()
		return
	}
	clientRaw := captureW.rawConn

	readLimit := s.MaxBodyBytes
	if readLimit <= 0 {
		readLimit = defaultWSReadLimit
	}
	clientConn.SetReadLimit(readLimit)
	upstreamConn.SetReadLimit(readLimit)

	s.reviewMu.Lock()
	if s.closed {
		s.reviewMu.Unlock()
		_ = clientConn.CloseNow()
		_ = upstreamConn.CloseNow()
		return
	}
	s.wsWG.Add(1)
	s.reviewMu.Unlock()
	defer s.wsWG.Done()

	s.relayWebSocket(shutdownCtx, r, protocolName, state, coldTurnBypass, clientConn, upstreamConn, clientRaw, upRaw)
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

func closeWSBounded(conn *websocket.Conn, rawConn net.Conn, code websocket.StatusCode, reason string, timeout time.Duration, cancelRead context.CancelFunc) {
	if conn == nil {
		if cancelRead != nil {
			cancelRead()
		}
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
		if cancelRead != nil {
			cancelRead()
		}
	case <-timer.C:
		if rawConn != nil {
			_ = rawConn.Close()
		}
		if cancelRead != nil {
			cancelRead()
		}
		_ = conn.CloseNow()
		<-done
	}
}

type wsSessionState struct {
	sessionModel   string
	coldTurnBypass bool
	connFrozen     atomic.Bool
	clientStopped  atomic.Bool
	clientDraining atomic.Bool
	tearingDown    atomic.Bool
	transcript     wsTranscriptState
	lastResponseID atomic.Value
	clientWriteMu  sync.Mutex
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

type wsRelay struct {
	server              *Server
	shutdownCtx         context.Context
	req                 *http.Request
	state               *forwardState
	wsState             *wsSessionState
	clientConn          *websocket.Conn
	upstreamConn        *websocket.Conn
	clientRawConn       net.Conn
	upstreamRawConn     net.Conn
	relayCtx            context.Context
	relayCancel         context.CancelFunc
	upstreamWriteCtx    context.Context
	upstreamWriteCancel context.CancelFunc
	turnCtx             context.Context
	idleStart           time.Time
	lastActivityNS      atomic.Int64
	upstreamDone        chan struct{}
	clientReadDone      chan struct{}
	clientReadDoneOnce  sync.Once
	clientEvents        chan wsClientEvent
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

// closePeers coordinates bounded close handshakes across both peers without deadlocking on stalled writes.
func (r *wsRelay) closePeers(code websocket.StatusCode, reason string, closeClient, closeUpstream bool, blockErr *wsBlockError) {
	r.wsState.clientStopped.Store(true)
	if blockErr != nil && blockErr.writeFrame {
		// Allow a healthy in-flight upstream->client write to finish cleanly,
		// while aborting a stalled client write so clientWriteMu cannot deadlock.
		writeAbortTimer := time.AfterFunc(200*time.Millisecond, r.upstreamWriteCancel)
		writeCtx, writeCancel := context.WithTimeout(r.shutdownCtx, 2*time.Second)
		if blockErr.eventID == "evt_sael_prompt_guard_blocked" {
			_ = writeWSBlock(writeCtx, r.clientConn, &r.wsState.clientWriteMu, blockErr.message)
		} else {
			_ = writeWSErrorFrame(writeCtx, r.clientConn, &r.wsState.clientWriteMu, blockErr.eventID, blockErr.status, blockErr.errType, blockErr.code, blockErr.message)
		}
		writeCancel()
		writeAbortTimer.Stop()
	}
	if closeClient && validWSCloseCode(code) {
		writeAbortTimer := time.AfterFunc(200*time.Millisecond, r.upstreamWriteCancel)
		r.wsState.clientWriteMu.Lock()
		closeWSBounded(r.clientConn, r.clientRawConn, code, reason, 200*time.Millisecond, nil)
		r.wsState.clientWriteMu.Unlock()
		writeAbortTimer.Stop()
	}
	r.upstreamWriteCancel()
	if closeUpstream && validWSCloseCode(code) {
		closeWSBounded(r.upstreamConn, r.upstreamRawConn, code, reason, 200*time.Millisecond, r.relayCancel)
	} else {
		r.relayCancel()
	}
}

func (r *wsRelay) watchShutdown() {
	select {
	case <-r.shutdownCtx.Done():
		if r.wsState.tearingDown.CompareAndSwap(false, true) {
			r.closePeers(websocket.StatusGoingAway, "server shutting down", true, true, nil)
		}
	case <-r.relayCtx.Done():
	}
}

func (r *wsRelay) runKeepalive() {
	pingInterval := r.server.wsPingInterval
	pingTimeout := min(pingInterval, 5*time.Second)
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-r.relayCtx.Done():
			return
		case <-r.shutdownCtx.Done():
			return
		case <-ticker.C:
			if r.wsState.tearingDown.Load() || r.wsState.clientDraining.Load() || r.relayCtx.Err() != nil {
				return
			}
			pingCtx, pingCancel := context.WithTimeout(r.relayCtx, pingTimeout)
			upErrCh := make(chan error, 1)
			go func() { upErrCh <- r.upstreamConn.Ping(pingCtx) }()

			var clientErrCh chan error
			if !r.wsState.clientStopped.Load() {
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

func (r *wsRelay) runIdleMonitor() {
	idleTimeout := r.server.wsIdleTimeout
	timer := time.NewTimer(idleTimeout)
	defer timer.Stop()
	for {
		select {
		case <-r.relayCtx.Done():
			return
		case <-r.shutdownCtx.Done():
			return
		case <-timer.C:
			if r.wsState.tearingDown.Load() || r.wsState.clientDraining.Load() || r.relayCtx.Err() != nil || r.shutdownCtx.Err() != nil {
				return
			}
			idleFor := time.Since(r.idleStart) - time.Duration(r.lastActivityNS.Load())
			if idleFor < 0 {
				idleFor = 0
			}
			if idleFor < idleTimeout {
				timer.Reset(idleTimeout - idleFor)
				continue
			}
			if r.wsState.tearingDown.CompareAndSwap(false, true) {
				r.closePeers(websocket.StatusNormalClosure, "idle timeout", true, true, nil)
			}
			return
		}
	}
}

func (r *wsRelay) pumpUpstream() {
	defer close(r.upstreamDone)
	for {
		msgType, payload, err := r.upstreamConn.Read(r.relayCtx)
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
		err = r.clientConn.Write(r.upstreamWriteCtx, msgType, payload)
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
		msgType, payload, err := r.clientConn.Read(r.relayCtx)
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
				select {
				case r.clientEvents <- wsClientEvent{closeCE: &ce}:
				case <-r.relayCtx.Done():
				}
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
		select {
		case r.clientEvents <- wsClientEvent{msgType: msgType, payload: payload}:
		case <-r.relayCtx.Done():
			return
		}
	}
}

func (r *wsRelay) processClientFrames() {
	for {
		var ev wsClientEvent
		select {
		case ev = <-r.clientEvents:
		case <-r.relayCtx.Done():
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
			if eventType, isObject := parseWSEventType(ev.payload); isObject && eventType == "session.update" {
				if updateErr := updateWSSessionFromUpdate(r.wsState, ev.payload); updateErr != nil {
					forward, blockErr = r.server.handleWSSessionUpdateError(r.turnCtx, r.state, r.wsState, updateErr)
				}
			} else if isObject && isWSControlEvent(eventType) {
				// Explicit non-create control events forward verbatim without consuming coldTurnBypass.
			} else {
				forward, blockErr = r.server.handleWSTurn(r.turnCtx, r.req, r.state, r.wsState, ev.msgType, ev.payload)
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
		if err := r.upstreamConn.Write(r.relayCtx, ev.msgType, ev.payload); err != nil {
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
	upstreamWriteCtx, upstreamWriteCancel := context.WithCancel(context.Background())
	defer upstreamWriteCancel()
	turnCtx, turnCancel := context.WithCancel(shutdownCtx)
	defer turnCancel()
	stopTurnLink := context.AfterFunc(relayCtx, turnCancel)
	defer stopTurnLink()

	wsState := &wsSessionState{coldTurnBypass: coldTurnBypass}
	wsState.lastResponseID.Store("")

	relay := &wsRelay{
		server:              s,
		shutdownCtx:         shutdownCtx,
		req:                 r,
		state:               state,
		wsState:             wsState,
		clientConn:          clientConn,
		upstreamConn:        upstreamConn,
		clientRawConn:       clientRawConn,
		upstreamRawConn:     upstreamRawConn,
		relayCtx:            relayCtx,
		relayCancel:         relayCancel,
		upstreamWriteCtx:    upstreamWriteCtx,
		upstreamWriteCancel: upstreamWriteCancel,
		turnCtx:             turnCtx,
		idleStart:           time.Now(),
		upstreamDone:        make(chan struct{}),
		clientReadDone:      make(chan struct{}),
		clientEvents:        make(chan wsClientEvent, 16),
	}

	var wg sync.WaitGroup
	start := func(fn func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn()
		}()
	}
	if shutdownCtx.Done() != nil {
		start(relay.watchShutdown)
	}
	if s.wsPingInterval > 0 {
		start(relay.runKeepalive)
	}
	if s.wsIdleTimeout > 0 {
		start(relay.runIdleMonitor)
	}
	start(relay.pumpUpstream)
	start(relay.readClient)
	start(relay.processClientFrames)

	wg.Wait()
}

func lookupJSONField(raw []byte, root map[string]json.RawMessage, name string) (json.RawMessage, bool, error) {
	conflict, err := protocol.ConflictingTopLevelKey(raw, name)
	if err != nil {
		return nil, false, err
	}
	if conflict {
		return nil, false, fmt.Errorf("conflicting %s field", name)
	}
	if val, ok := root[name]; ok {
		return val, true, nil
	}
	for k, val := range root {
		if strings.EqualFold(k, name) {
			return val, true, nil
		}
	}
	return nil, false, nil
}

func parseWSEventType(payload []byte) (eventType string, isObject bool) {
	var root map[string]json.RawMessage
	if json.Unmarshal(payload, &root) != nil || root == nil {
		return "", false
	}
	rawType, ok, err := lookupJSONField(payload, root, "type")
	if err != nil {
		return "", false
	}
	if !ok {
		return "", true
	}
	var typ string
	if json.Unmarshal(rawType, &typ) != nil {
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

func updateWSSessionFromUpdate(wsState *wsSessionState, payload []byte) error {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(payload, &root); err != nil || root == nil {
		return errors.New("invalid JSON request")
	}
	rawSession, hasSession, err := lookupJSONField(payload, root, "session")
	if err != nil {
		return err
	}
	if !hasSession || bytes.Equal(bytes.TrimSpace(rawSession), []byte("null")) {
		return nil
	}
	var sessionMap map[string]json.RawMessage
	if err := json.Unmarshal(rawSession, &sessionMap); err != nil || sessionMap == nil {
		return errors.New("invalid session object")
	}
	rawModel, hasModel, err := lookupJSONField(rawSession, sessionMap, "model")
	if err != nil {
		return err
	}
	rawInstructions, hasInstructions, err := lookupJSONField(rawSession, sessionMap, "instructions")
	if err != nil {
		return err
	}
	var model string
	hasValidModel := false
	if hasModel && !bytes.Equal(bytes.TrimSpace(rawModel), []byte("null")) {
		if err := json.Unmarshal(rawModel, &model); err != nil {
			return errors.New("invalid session.model")
		}
		hasValidModel = true
	}
	if wsState == nil {
		return nil
	}
	if hasValidModel {
		wsState.sessionModel = model
	}
	if hasInstructions {
		wsState.transcript.instructions = slices.Clone(rawInstructions)
		wsState.transcript.hasInstructions = true
	}
	return nil
}

func (s *Server) seedWSStateBestEffort(r *http.Request, credential string, payload []byte, wsState *wsSessionState) {
	if wsState == nil {
		return
	}
	var root map[string]json.RawMessage
	if json.Unmarshal(payload, &root) != nil || root == nil {
		return
	}
	if conflict, err := protocol.ConflictingTopLevelKeys(
		payload,
		"model", "previous_response_id", "instructions", "input",
		"conversation", "conversation_id", "prompt_cache_key",
	); err != nil || conflict != "" {
		return
	}
	if rawModel, ok, err := lookupJSONField(payload, root, "model"); err == nil && ok {
		var model string
		if json.Unmarshal(rawModel, &model) == nil && model != "" {
			wsState.sessionModel = model
		}
	}
	var prevRespID string
	if rawPrev, ok, err := lookupJSONField(payload, root, "previous_response_id"); err == nil && ok {
		_ = json.Unmarshal(rawPrev, &prevRespID)
	}
	prevRespID = strings.TrimSpace(prevRespID)
	if prevRespID == "" {
		wsState.setLastResponseID("")
	}
	_ = sessionPlanForWSFrame(r, credential, s.clientIP(r), payload, &wsState.transcript, prevRespID)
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
		if adm.coldBypassUsed {
			s.seedWSStateBestEffort(r, credential, payload, wsState)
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

	var root map[string]json.RawMessage
	if err := json.Unmarshal(payload, &root); err != nil || root == nil {
		return invalidReq("invalid JSON request")
	}
	conflict, err := protocol.ConflictingTopLevelKeys(
		payload,
		"type", "model", "input", "messages", "prompt", "contents",
		"instructions", "previous_response_id", "conversation",
		"conversation_id", "prompt_cache_key", "metadata",
	)
	if err != nil {
		return invalidReq("invalid JSON request")
	}
	if conflict != "" {
		return invalidReq("conflicting " + conflict + " field")
	}
	for k, rawResp := range root {
		if strings.EqualFold(k, "response") {
			trimmed := bytes.TrimSpace(rawResp)
			if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
				return invalidReq("unexpected response object on response.create")
			}
		}
	}
	frameModel, err := protocol.ExtractModel("/v1/responses", "application/json", payload)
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
		s.seedWSStateBestEffort(r, credential, payload, wsState)
		return bypass("no_scene")
	}

	meta, err := protocol.ExtractWithContentType("/v1/responses", "application/json", payload)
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
	blockPlan := sessionPlanForWSFrame(r, credential, s.clientIP(r), payload, transcript, prevRespID)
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
		event := s.baseEvent(r, requestID, "application/json", int64(len(payload)), meta, p)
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

	res := s.evaluateTurn(turnCtx, r, requestID, "application/json", int64(len(payload)), p, state, meta, count, blockPlan, applies)
	if res.canceled {
		return false, nil
	}
	if res.blocked {
		if res.frozen && wsState != nil {
			wsState.connFrozen.Store(true)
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

type wsUpstreamEvent struct {
	Type     string `json:"type"`
	Status   int    `json:"status"`
	Response *struct {
		ID string `json:"id"`
	} `json:"response"`
	Error *struct {
		Type string `json:"type"`
		Code string `json:"code"`
	} `json:"error"`
}

func (s *Server) observeWSUpstreamFrame(ctx context.Context, state *forwardState, wsState *wsSessionState, msgType websocket.MessageType, payload []byte) {
	if msgType != websocket.MessageText && msgType != websocket.MessageBinary {
		return
	}
	var evt wsUpstreamEvent
	if json.Unmarshal(payload, &evt) != nil {
		return
	}
	switch strings.ToLower(strings.TrimSpace(evt.Type)) {
	case "response.created", "response.completed":
		if evt.Response != nil && wsState != nil {
			if id := strings.TrimSpace(evt.Response.ID); id != "" {
				wsState.setLastResponseID(id)
			}
		}
	case "error":
		isAuthErr := evt.Status == http.StatusUnauthorized
		if evt.Error != nil {
			code := strings.ToLower(strings.TrimSpace(evt.Error.Code))
			errType := strings.ToLower(strings.TrimSpace(evt.Error.Type))
			if code == "authentication_error" || code == "invalid_api_key" || errType == "authentication_error" {
				isAuthErr = true
			}
		}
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
