package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/coder/websocket"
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
	copyHeadersFiltered(dialHeaders, r.Header, true, "Host", "Content-Length")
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

	baseCtx := s.wsContext
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	connCtx, connCancel := context.WithCancel(baseCtx)
	defer connCancel()

	dialClient := &http.Client{
		Transport: s.transport,
		Timeout:   s.wsDialTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	upstreamConn, resp, err := websocket.Dial(connCtx, upstreamWSURL(target, r), &websocket.DialOptions{
		HTTPClient:      dialClient,
		HTTPHeader:      dialHeaders,
		Subprotocols:    parseSubprotocols(r.Header),
		CompressionMode: websocket.CompressionContextTakeover,
	})
	if err != nil {
		if resp != nil && resp.Body != nil {
			defer resp.Body.Close()
		}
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
	clientConn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols:       negotiatedSubprotocols,
		InsecureSkipVerify: true,
		CompressionMode:    websocket.CompressionContextTakeover,
	})
	if err != nil {
		_ = upstreamConn.CloseNow()
		return
	}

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

	s.relayWebSocket(connCtx, connCancel, r, protocolName, state, coldTurnBypass, clientConn, upstreamConn)
}

func (s *Server) relayWebSocket(
	connCtx context.Context,
	connCancel context.CancelFunc,
	_ *http.Request,
	_ string,
	_ *forwardState,
	_ bool,
	clientConn, upstreamConn *websocket.Conn,
) {
	defer connCancel()
	defer func() {
		_ = clientConn.CloseNow()
		_ = upstreamConn.CloseNow()
	}()

	relayCtx, relayCancel := context.WithCancel(connCtx)
	defer relayCancel()

	var clientWriteMu sync.Mutex
	var wg sync.WaitGroup
	wg.Add(2)

	// upstream -> client
	go func() {
		defer wg.Done()
		for {
			msgType, payload, err := upstreamConn.Read(relayCtx)
			if err != nil {
				if relayCtx.Err() == nil {
					var ce websocket.CloseError
					if errors.As(err, &ce) && validWSCloseCode(ce.Code) {
						clientWriteMu.Lock()
						_ = clientConn.Close(ce.Code, trimCloseReason(ce.Reason))
						clientWriteMu.Unlock()
					}
				}
				relayCancel()
				return
			}
			clientWriteMu.Lock()
			err = clientConn.Write(relayCtx, msgType, payload)
			clientWriteMu.Unlock()
			if err != nil {
				relayCancel()
				return
			}
		}
	}()

	// client -> upstream
	go func() {
		defer wg.Done()
		for {
			msgType, payload, err := clientConn.Read(relayCtx)
			if err != nil {
				if relayCtx.Err() == nil {
					var ce websocket.CloseError
					if errors.As(err, &ce) && validWSCloseCode(ce.Code) {
						_ = upstreamConn.Close(ce.Code, trimCloseReason(ce.Reason))
					}
				}
				relayCancel()
				return
			}
			if err := upstreamConn.Write(relayCtx, msgType, payload); err != nil {
				relayCancel()
				return
			}
		}
	}()

	wg.Wait()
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
	for len(trimmed) > 0 && !utf8.ValidString(trimmed) {
		trimmed = trimmed[:len(trimmed)-1]
	}
	return trimmed
}
