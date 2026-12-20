package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/cipherTing/sael/gateway/internal/policy"
	"github.com/cipherTing/sael/gateway/internal/privacy"
	"github.com/cipherTing/sael/gateway/internal/protocol"
	"github.com/cipherTing/sael/gateway/internal/version"
)

var (
	// ErrInvalidPolicy means a configuration update failed validation.
	ErrInvalidPolicy = errors.New("invalid policy update")
	// ErrNotFound means the requested stored record does not exist.
	ErrNotFound = errors.New("not found")
	// ErrInvalidClassifierResponse means the returned measurements cannot be evaluated.
	ErrInvalidClassifierResponse = errors.New("invalid classifier response")
)

// Classifier returns the eleven measurements for one current user text.
type Classifier interface {
	Check(context.Context, string) ([]policy.Answer, error)
}

type configuredClassifier interface {
	CheckConfigured(context.Context, string, JevConfig, []string) ([]policy.Answer, error)
}

// Event records one hit or classifier failure.
type Event struct {
	sessionPlan     *sessionBlockPlan
	previewChars    *int
	redacted        bool
	hydrate         func(*Event)
	ContentType     string              `json:"content_type,omitempty"`
	RequestBytes    int64               `json:"request_bytes,omitempty"`
	ExecutionMode   policy.ReviewMode   `json:"execution_mode,omitempty"`
	ReviewSource    string              `json:"review_source,omitempty"`
	RequestSource   string              `json:"request_source,omitempty"`
	ReviewAPIKeyID  string              `json:"review_api_key_id,omitempty"`
	CredentialID    string              `json:"credential_id,omitempty"`
	MaskedKey       string              `json:"masked_key,omitempty"`
	EndpointGroup   string              `json:"endpoint_group,omitempty"`
	ImageOperation  string              `json:"image_operation,omitempty"`
	ClientIP        string              `json:"client_ip,omitempty"`
	UserAgent       string              `json:"user_agent,omitempty"`
	SessionID       string              `json:"session_id,omitempty"`
	SessionSource   string              `json:"session_source,omitempty"`
	SessionRef      string              `json:"session_ref,omitempty"`
	ClientRequestID string              `json:"client_request_id,omitempty"`
	Parameters      protocol.Parameters `json:"parameters"`
	ID              string              `json:"id"`
	Time            time.Time           `json:"time"`
	Kind            string              `json:"kind"`
	RequestID       string              `json:"request_id"`
	Protocol        string              `json:"protocol"`
	Endpoint        string              `json:"endpoint"`
	Model           string              `json:"model"`
	Stream          bool                `json:"stream"`
	HasNonText      bool                `json:"has_non_text_input"`
	TextPreview     string              `json:"text_preview"`
	TextAvailable   bool                `json:"text_available"`
	TextChars       int                 `json:"text_chars"`
	Text            string              `json:"text,omitempty"`
	TextFolded      bool                `json:"text_folded,omitempty"`
	OmittedChars    int                 `json:"omitted_chars,omitempty"`
	Transport       string              `json:"transport,omitempty"`
	Trace           []policy.SceneTrace `json:"trace,omitempty"`
	Scores          []policy.Answer     `json:"scores,omitempty"`
	Decision        policy.Decision     `json:"decision"`
	ClassifierMS    int64               `json:"classifier_ms,omitempty"`
	InputChars      int                 `json:"input_chars,omitempty"`
	JevInputLimit   int                 `json:"jev_input_limit,omitempty"`
	ErrorKind       string              `json:"error_kind,omitempty"`
}

// Count classifies one incoming request for minute aggregation.
type Count struct {
	// UserInput is a runtime gate for ingress statistics. It is deliberately
	// not persisted because the database only stores counts that passed this
	// gate, and old rows must keep their original meaning.
	UserInput        bool            `json:"-"`
	CacheLookup      bool            `json:"cache_lookup,omitempty"`
	CacheHit         bool            `json:"cache_hit,omitempty"`
	Folded           bool            `json:"folded,omitempty"`
	ID               string          `json:"id"`
	Time             time.Time       `json:"time"`
	Protocol         string          `json:"protocol"`
	Model            string          `json:"model"`
	Outcome          string          `json:"outcome"`
	ClassifierSample bool            `json:"classifier_sample"`
	ClassifierMS     int64           `json:"classifier_ms"`
	JevMS            int64           `json:"jev_ms"`
	Scores           []policy.Answer `json:"scores,omitempty"`
	SceneMatches     []SceneMatch    `json:"scene_matches,omitempty"`
	ErrorKind        string          `json:"error_kind,omitempty"`
}

// TrendPoint is one minute and outcome in the overview series.
type TrendPoint struct {
	Time              time.Time `json:"time"`
	Outcome           string    `json:"outcome"`
	Count             int64     `json:"count"`
	ClassifierSumMS   int64     `json:"classifier_sum_ms"`
	ClassifierSamples int64     `json:"classifier_samples"`
}

// NamedCount is an aggregated scene, question, outcome, or key count.
type NamedCount struct {
	ID    string `json:"id,omitempty"`
	Name  string `json:"name"`
	Count int64  `json:"count"`
}

// Overview summarizes traffic and outcomes for a time window.
type Overview struct {
	Since           time.Time    `json:"since"`
	UpdatedAt       time.Time    `json:"updated_at"`
	Total           int64        `json:"total"`
	Checked         int64        `json:"checked"`
	Hits            int64        `json:"hits"`
	Blocked         int64        `json:"blocked"`
	Unreviewed      int64        `json:"unreviewed"`
	NoText          int64        `json:"no_text"`
	Disabled        int64        `json:"disabled"`
	ClassifierAvgMS int64        `json:"classifier_avg_ms"`
	Trend           []TrendPoint `json:"trend"`
	Scenes          []NamedCount `json:"scenes"`
	Questions       []NamedCount `json:"questions"`
}

// EventFilter limits and searches the event list.
type EventFilter struct {
	Since                             time.Time
	Until                             time.Time
	Kind, Action, Search              string
	Endpoint, Model, Scene, ErrorKind string
	ClientIP, SessionID, CredentialID string
	RequestSource, ReviewAPIKeyID     string
	IncludeUnreviewed                 bool
	Limit, Offset                     int
}

// PolicyChange keeps the policy before and after a saved update.
type PolicyChange struct {
	ID     int64         `json:"id,omitempty"`
	Time   time.Time     `json:"time"`
	Actor  string        `json:"actor"`
	Before policy.Policy `json:"before"`
	After  policy.Policy `json:"after"`
}

// Store is the persistence boundary used by proxy and admin handlers.
type Store interface {
	Policy(context.Context) (policy.Policy, error)
	Jev(context.Context) (JevConfig, error)
	UpdateJev(context.Context, JevConfig) (JevConfig, error)
	Upstream(context.Context) (UpstreamConfig, error)
	UpdateUpstream(context.Context, UpstreamConfig) (UpstreamConfig, error)
	UpdatePolicy(context.Context, PolicyUpdate, string) (policy.Policy, error)
	WriteEvent(context.Context, Event) error
	Increment(context.Context, Count) error
	Overview(context.Context, time.Time, time.Time) (Overview, error)
	Analytics(context.Context, AnalyticsFilter) (Analytics, error)
	Events(context.Context, EventFilter) ([]Event, error)
	Event(context.Context, string) (Event, error)
	Changes(context.Context) ([]PolicyChange, error)
	PutSessionBlock(context.Context, string, time.Time) error
	SessionBlockActive(context.Context, string, time.Time) (bool, error)
	FindSessionBlock(context.Context, []string, time.Time) (string, error)
}

type proxySnapshot struct {
	baseURL string
	handler *httputil.ReverseProxy
}

type relayBuffers struct{ sync.Pool }

func (b *relayBuffers) Get() []byte {
	if v := b.Pool.Get(); v != nil {
		return v.(*[32 * 1024]byte)[:]
	}
	return new([32 * 1024]byte)[:]
}
func (b *relayBuffers) Put(v []byte) { b.Pool.Put((*[32 * 1024]byte)(v)) }

// GuardrailsSnapshot reports active resource guardrails and live utilization counters.
type GuardrailsSnapshot struct {
	MaxBodyBytes           int64 `json:"max_body_bytes"`
	MaxInFlightBodyBytes   int64 `json:"max_in_flight_body_bytes"`
	InFlightBodyBytes      int64 `json:"in_flight_body_bytes"`
	BodyReadTimeoutMS      int64 `json:"body_read_timeout_ms"`
	WSReadLimit            int64 `json:"ws_read_limit"`
	AsyncReviewConcurrency int   `json:"async_review_concurrency"`
	ReviewActive           int   `json:"review_active"`
	ReviewAPIMaxConcurrent int   `json:"review_api_max_concurrent"`
	ReviewAPIActive        int64 `json:"review_api_active"`
	WSActiveConns          int64 `json:"ws_active_conns"`
	GoMemLimitBytes        int64 `json:"go_mem_limit_bytes"`
	HeapAllocBytes         int64 `json:"heap_alloc_bytes"`
}

// Server handles supported AI requests and authenticated admin routes.
type Server struct {
	Updates                *version.Checker
	ReviewCache            ReviewCache
	Security               SecurityStore
	MaxBodyBytes           int64
	AdminMaxBodyBytes      int64
	MaxInFlightBodyBytes   int64
	BodyReadTimeout        time.Duration
	WSReadLimit            int64
	inFlightBodyBytes      atomic.Int64
	reviewAPIActive        atomic.Int64
	ReviewAPIMaxConcurrent int
	reviewMu               sync.Mutex
	reviewWG               sync.WaitGroup
	reviewActive           int
	reviewBusyLoggedAt     atomic.Int64
	AsyncReviewConcurrency int
	reviewContext          context.Context
	reviewCancel           context.CancelFunc
	closed                 bool
	wsContext              context.Context
	wsCancel               context.CancelFunc
	wsWG                   sync.WaitGroup
	wsActiveConns          atomic.Int64
	activeWSSessions       sync.Map
	wsDialTimeout          time.Duration
	wsWriteTimeout         time.Duration
	wsPingInterval         time.Duration
	wsIdleTimeout          time.Duration
	wsDrainTimeout         time.Duration
	proxy                  atomic.Pointer[proxySnapshot]
	transport              *http.Transport
	buffers                relayBuffers
	Store                  Store
	Classifier             Classifier
	ClassifierMode         string
	AdminPassword          string
	Timeout                time.Duration
	IngressAddress         string
	TrustedProxies         []netip.Prefix
	PublicIngressURL       string
	statusMu               sync.Mutex
	classifierState        string
	lastCheckedAt          time.Time
	lastErrorKind          string
	lastErrorAt            time.Time
	lastClassifierMS       atomic.Int64
}

// New wires the saved configuration and classifier into an HTTP server.
func New(store Store, classifier Classifier, adminPassword string) *Server {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 1024
	transport.MaxIdleConnsPerHost = 512
	transport.IdleConnTimeout = 60 * time.Second
	transport.WriteBufferSize = 32 << 10
	transport.ReadBufferSize = 32 << 10
	transport.DisableCompression = true
	ctx, cancel := context.WithCancel(context.Background())
	wsCtx, wsCancel := context.WithCancel(context.Background())
	security, _ := store.(SecurityStore)
	return &Server{
		Updates:                version.New(version.Version, version.Revision),
		transport:              transport,
		Store:                  store,
		Security:               security,
		MaxBodyBytes:           256 << 20,
		AdminMaxBodyBytes:      defaultAdminMaxBodyBytes,
		MaxInFlightBodyBytes:   defaultMaxInFlightBodyBytes,
		BodyReadTimeout:        defaultBodyReadTimeout,
		WSReadLimit:            defaultWSReadLimit,
		AsyncReviewConcurrency: 1024,
		ReviewAPIMaxConcurrent: defaultReviewAPIMaxConcurrent,
		reviewContext:          ctx,
		reviewCancel:           cancel,
		wsContext:              wsCtx,
		wsCancel:               wsCancel,
		wsDialTimeout:          15 * time.Second,
		wsWriteTimeout:         defaultWSWriteTimeout,
		wsPingInterval:         30 * time.Second,
		wsIdleTimeout:          time.Hour,
		wsDrainTimeout:         1200 * time.Millisecond,
		Classifier:             classifier,
		ClassifierMode:         "in_process",
		AdminPassword:          adminPassword,
		Timeout:                5 * time.Second,
	}
}

// SetUpstreamMaxIdleConnsPerHost configures the upstream connection pool size.
func (s *Server) SetUpstreamMaxIdleConnsPerHost(n int) {
	if s == nil || s.transport == nil || n <= 0 {
		return
	}
	s.transport.MaxIdleConnsPerHost = n
	if s.transport.MaxIdleConns < n {
		s.transport.MaxIdleConns = n
	}
}

// ClassifierModeName reports the active classifier runtime mode ("in_process" or "cli").
func (s *Server) ClassifierModeName() string {
	if s != nil && s.ClassifierMode != "" {
		return s.ClassifierMode
	}
	return "in_process"
}

// GuardrailsSnapshot returns a thread-safe snapshot of gateway guardrails and live utilization.
func (s *Server) GuardrailsSnapshot() GuardrailsSnapshot {
	s.reviewMu.Lock()
	reviewActive := s.reviewActive
	s.reviewMu.Unlock()

	memLimit := debug.SetMemoryLimit(-1)
	if memLimit < 0 || memLimit == math.MaxInt64 {
		memLimit = 0
	}
	samples := [1]metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(samples[:])
	var heapAlloc int64
	if samples[0].Value.Kind() == metrics.KindUint64 {
		heapAlloc = int64(samples[0].Value.Uint64())
	}

	return GuardrailsSnapshot{
		MaxBodyBytes:           s.MaxBodyBytes,
		MaxInFlightBodyBytes:   s.MaxInFlightBodyBytes,
		InFlightBodyBytes:      s.inFlightBodyBytes.Load(),
		BodyReadTimeoutMS:      s.BodyReadTimeout.Milliseconds(),
		WSReadLimit:            s.effectiveWSReadLimit(nil),
		AsyncReviewConcurrency: s.AsyncReviewConcurrency,
		ReviewActive:           reviewActive,
		ReviewAPIMaxConcurrent: s.effectiveReviewAPIMaxConcurrent(),
		ReviewAPIActive:        s.reviewAPIActive.Load(),
		WSActiveConns:          s.wsActiveConns.Load(),
		GoMemLimitBytes:        memLimit,
		HeapAllocBytes:         heapAlloc,
	}
}

func (s *Server) registerWSSession(ws *wsSessionState) {
	if s == nil || ws == nil {
		return
	}
	s.activeWSSessions.Store(ws, struct{}{})
	s.wsActiveConns.Add(1)
}

func (s *Server) unregisterWSSession(ws *wsSessionState) {
	if s == nil || ws == nil {
		return
	}
	if _, loaded := s.activeWSSessions.LoadAndDelete(ws); loaded {
		s.wsActiveConns.Add(-1)
	}
}

// InvalidateFrozenSessions clears local connFrozen flags on active WebSocket
// connections matching keys (or all active WS sessions when keys is empty),
// forcing the next turn to re-check the live session-block store immediately.
func (s *Server) InvalidateFrozenSessions(keys ...string) {
	if s == nil {
		return
	}
	var matchSet map[string]struct{}
	if len(keys) > 0 {
		matchSet = make(map[string]struct{}, len(keys))
		for _, k := range keys {
			if k != "" {
				matchSet[k] = struct{}{}
			}
		}
	}
	s.activeWSSessions.Range(func(k, _ any) bool {
		if ws, ok := k.(*wsSessionState); ok && ws != nil {
			ws.invalidateFrozen(matchSet)
		}
		return true
	})
}

// Close releases idle outbound connections owned by this gateway.
func (s *Server) Close() {
	s.reviewMu.Lock()
	s.closed = true
	s.reviewMu.Unlock()
	if s.wsCancel != nil {
		s.wsCancel()
	}
	wsDone := make(chan struct{})
	go func() { s.wsWG.Wait(); close(wsDone) }()
	wsTimer := time.NewTimer(5 * time.Second)
	defer wsTimer.Stop()
	select {
	case <-wsDone:
	case <-wsTimer.C:
	}
	done := make(chan struct{})
	go func() { s.reviewWG.Wait(); close(done) }()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		s.reviewCancel()
		<-done
	}
	s.reviewCancel()
	s.transport.CloseIdleConnections()
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/moderations" {
		s.reviewAPI(w, r)
		return
	}
	if !s.limitBody(w, r) {
		return
	}
	if r.URL.Path == "/healthz" {
		_, _ = w.Write([]byte("ok"))
		return
	}
	if isWebSocketUpgradeRequest(r) {
		if protocolName := wsMonitoredProtocol(r.URL.Path); protocolName != "" {
			s.proxyWebSocket(w, r, protocolName)
			return
		}
	}
	if r.Method == http.MethodPost && protocol.Monitored(protocol.Name(r.URL.Path)) {
		s.proxyRequest(w, r)
		return
	}
	s.forward(w, r)
}

// AdminHandler exposes authenticated management routes on the management listener only.
func (s *Server) AdminHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.limitAdminBody(w, r) {
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/admin/") && r.URL.Path != "/metrics" {
			http.NotFound(w, r)
			return
		}
		s.admin(w, r)
	})
}

func (s *Server) isClosed() bool {
	s.reviewMu.Lock()
	closed := s.closed
	s.reviewMu.Unlock()
	return closed
}

func (s *Server) observeResponse(resp *http.Response) error {
	s.observeCredential(resp)
	if resp == nil || resp.Request == nil {
		return nil
	}
	if reqID := requestIDFromContext(resp.Request.Context()); reqID != "" {
		resp.Header.Set("X-Sael-Request-Id", reqID)
		if resp.Header.Get("X-Request-Id") == "" {
			resp.Header.Set("X-Request-Id", reqID)
		}
	}
	return nil
}

func (s *Server) forward(w http.ResponseWriter, r *http.Request) {
	p, err := s.Store.Policy(r.Context())
	if err != nil {
		if r.Context().Err() != nil {
			abortCanceledRequest(w, r)
			return
		}
		if reqID := requestIDFromContext(r.Context()); reqID != "" {
			w.Header().Set("X-Request-Id", reqID)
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
		if reqID := requestIDFromContext(r.Context()); reqID != "" {
			w.Header().Set("X-Request-Id", reqID)
		}
		http.Error(w, "credential state unavailable", http.StatusServiceUnavailable)
		return
	}
	r = withBodyReadTracker(r)
	config := state.config
	cached := s.proxy.Load()
	if cached != nil && cached.baseURL == config.BaseURL {
		cached.handler.ServeHTTP(w, r)
		return
	}
	target, err := config.target()
	if err != nil {
		if reqID := requestIDFromContext(r.Context()); reqID != "" {
			w.Header().Set("X-Request-Id", reqID)
		}
		http.Error(w, "upstream is not configured", http.StatusServiceUnavailable)
		return
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.SetXForwarded()
			s.applyForwardedHeaders(pr.Out.Header, pr.In)
		},
		Transport:      s.transport,
		BufferPool:     &s.buffers,
		FlushInterval:  -1,
		ModifyResponse: s.observeResponse,
		ErrorLog:       slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn),
		ErrorHandler: func(w http.ResponseWriter, req *http.Request, err error) {
			tracker := bodyReadTrackerFromContext(req.Context())
			trackerErr := tracker.Err()
			var large *http.MaxBytesError
			if errors.As(err, &large) || errors.As(trackerErr, &large) {
				if reqID := requestIDFromContext(req.Context()); reqID != "" {
					w.Header().Set("X-Request-Id", reqID)
				}
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			if s.isClosed() && req.Context().Err() == nil {
				if reqID := requestIDFromContext(req.Context()); reqID != "" {
					w.Header().Set("X-Request-Id", reqID)
				}
				http.Error(w, "server shutting down", http.StatusServiceUnavailable)
				return
			}
			if trackerErr != nil && isTimeoutErr(trackerErr) {
				if reqID := requestIDFromContext(req.Context()); reqID != "" {
					w.Header().Set("X-Request-Id", reqID)
				}
				w.Header().Set("Connection", "close")
				http.Error(w, "request body read timed out", http.StatusRequestTimeout)
				return
			}
			if req.Context().Err() != nil {
				abortCanceledRequest(w, req)
				return
			}
			if reqID := requestIDFromContext(req.Context()); reqID != "" {
				w.Header().Set("X-Request-Id", reqID)
			}
			if trackerErr != nil {
				w.Header().Set("Connection", "close")
				http.Error(w, "incomplete or unreadable request body", http.StatusBadRequest)
				return
			}
			if isTimeoutErr(err) {
				http.Error(w, "upstream timed out", http.StatusGatewayTimeout)
				return
			}
			http.Error(w, "upstream unavailable", http.StatusBadGateway)
		},
	}
	s.proxy.Store(&proxySnapshot{config.BaseURL, proxy})
	proxy.ServeHTTP(w, r)
}

func (s *Server) proxyRequest(w http.ResponseWriter, r *http.Request) {
	requestID := newID()
	r = r.WithContext(withRequestID(r.Context(), requestID))
	setLocalID := func() {
		w.Header().Set("X-Request-Id", requestID)
	}
	count := Count{ID: requestID, Time: time.Now().UTC(), Protocol: protocol.Name(r.URL.Path), Outcome: "request_error"}
	bypass := func(outcome string) {
		count.Outcome = outcome
		s.observeIngress(r.Context(), count)
		s.recordCount(count)
		s.forward(w, r)
	}
	p, err := s.Store.Policy(r.Context())
	if err != nil {
		if r.Context().Err() != nil {
			abortCanceledRequest(w, r)
			return
		}
		count.Outcome = "gateway_error"
		s.observeIngress(r.Context(), count)
		s.recordCount(count)
		setLocalID()
		http.Error(w, "policy unavailable", http.StatusServiceUnavailable)
		return
	}
	if !p.Enabled {
		bypass("disabled")
		return
	}
	if !slices.ContainsFunc(p.Scenes, func(scene policy.Scene) bool { return scene.AppliesTo(count.Protocol) }) {
		bypass("no_scene")
		return
	}
	var state *forwardState
	r, state, err = s.prepareForward(r, p.TrustedKeyIdle())
	if err != nil {
		if r.Context().Err() != nil {
			abortCanceledRequest(w, r)
			return
		}
		count.Outcome = "gateway_error"
		s.observeIngress(r.Context(), count)
		s.recordCount(count)
		setLocalID()
		http.Error(w, "credential state unavailable", http.StatusServiceUnavailable)
		return
	}
	if !state.trusted {
		bypass("untrusted_key")
		return
	}
	bodyReader, shouldForward := s.prepareModeratedRequest(w, r, requestID, p, state, count)
	if !shouldForward {
		return
	}
	defer func() { _ = bodyReader.Close() }()
	s.forward(w, r)
}

// prepareModeratedRequest reads, decodes, parses, and evaluates a monitored
// HTTP POST body in its own stack frame so local body/parse references are
// popped off the stack before s.forward streams the long-lived response.
func (s *Server) prepareModeratedRequest(w http.ResponseWriter, r *http.Request, requestID string, p policy.Policy, state *forwardState, count Count) (*releaseOnEOFReader, bool) {
	setLocalID := func() {
		w.Header().Set("X-Request-Id", requestID)
	}
	encoding, err := parseContentEncoding(r.Header.Values("Content-Encoding"))
	if err != nil {
		s.observeIngress(r.Context(), count)
		s.recordCount(count)
		setLocalID()
		w.Header().Set("Accept-Encoding", supportedAcceptEncoding)
		http.Error(w, "unsupported content encoding", http.StatusUnsupportedMediaType)
		return nil, false
	}
	reservation := s.newBodyBudgetReservation()
	deadlineBody := newSlidingDeadlineReader(w, r.Body, s.BodyReadTimeout)
	body, err := readDecodedRequestBody(deadlineBody, encoding, r.ContentLength, s.MaxBodyBytes, reservation)
	if err != nil {
		deadlineBody.Expire()
		reservation.Release()
		if errors.Is(err, errBodyBudgetExceeded) {
			count.Outcome = "gateway_error"
			s.observeIngress(r.Context(), count)
			s.recordCount(count)
			setLocalID()
			w.Header().Set("Connection", "close")
			w.Header().Set("Retry-After", "1")
			http.Error(w, "gateway memory budget exceeded", http.StatusServiceUnavailable)
			return nil, false
		}
		s.observeIngress(r.Context(), count)
		s.recordCount(count)
		var large *http.MaxBytesError
		switch {
		case errors.As(err, &large):
			setLocalID()
			w.Header().Set("Connection", "close")
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		case isTimeoutErr(err):
			setLocalID()
			w.Header().Set("Connection", "close")
			http.Error(w, "request body read timed out", http.StatusRequestTimeout)
		case r.Context().Err() != nil:
			abortCanceledRequest(w, r)
		case errors.Is(err, errInvalidCompressedBody):
			setLocalID()
			w.Header().Set("Connection", "close")
			http.Error(w, "invalid compressed request body", http.StatusBadRequest)
		default:
			setLocalID()
			writeClientBodyError(w, r, err)
		}
		return nil, false
	}
	deadlineBody.Clear()
	if encoding != "" {
		r.Header.Del("Content-Encoding")
		r.Header.Del("Content-Length")
	}
	bodyReader := newReleaseOnEOFReader(body, reservation.Release)
	r.Body = bodyReader
	r.ContentLength = int64(len(body))
	r.TransferEncoding = nil
	contentType := r.Header.Get("Content-Type")
	isMultipartImages := strings.HasPrefix(strings.ToLower(contentType), "multipart/") &&
		(count.Protocol == "openai_images_edits" || count.Protocol == "openai_images_variations")
	credential := ""
	if state != nil {
		credential = state.key
	}
	if isMultipartImages {
		meta, err := protocol.ExtractWithContentType(r.URL.Path, contentType, body)
		if err != nil {
			_ = bodyReader.Close()
			count.Outcome = "invalid_multipart"
			s.observeIngress(r.Context(), count)
			s.recordCount(count)
			setLocalID()
			http.Error(w, "invalid multipart request", http.StatusBadRequest)
			return nil, false
		}
		count.Model = meta.Model
		applies := func(scene policy.Scene) bool {
			return scene.AppliesTo(count.Protocol) && scene.AppliesToModel(meta.Model)
		}
		if !slices.ContainsFunc(p.Scenes, applies) {
			count.Outcome = "no_scene"
			s.observeIngress(r.Context(), count)
			s.recordCount(count)
			return bodyReader, true
		}
		blockPlan := sessionPlanForParsedRequest(r, credential, s.clientIP(r), nil, meta.Protocol)
		res := s.evaluateTurn(r.Context(), r, "http", requestID, contentType, r.ContentLength, p, state, meta, count, blockPlan, applies)
		if res.canceled {
			_ = bodyReader.Close()
			abortCanceledRequest(w, r)
			return nil, false
		}
		if res.blocked {
			_ = bodyReader.Close()
			writeBlock(w, meta.Protocol, requestID, res.blockMessage)
			return nil, false
		}
		return bodyReader, true
	}
	var parsed protocol.ParsedJSON
	if err := protocol.ParseJSONInto(body, &parsed); err != nil {
		_ = bodyReader.Close()
		count.Outcome = "invalid_json"
		s.observeIngress(r.Context(), count)
		s.recordCount(count)
		setLocalID()
		http.Error(w, "invalid JSON request", http.StatusBadRequest)
		return nil, false
	}
	model, err := protocol.ExtractModelForPathParsed(r.URL.Path, &parsed)
	if err != nil {
		_ = bodyReader.Close()
		count.Outcome = "invalid_json"
		s.observeIngress(r.Context(), count)
		s.recordCount(count)
		setLocalID()
		http.Error(w, "invalid JSON request", http.StatusBadRequest)
		return nil, false
	}
	count.Model = model
	applies := func(scene policy.Scene) bool { return scene.AppliesTo(count.Protocol) && scene.AppliesToModel(model) }
	if !slices.ContainsFunc(p.Scenes, applies) {
		count.Outcome = "no_scene"
		s.observeIngress(r.Context(), count)
		s.recordCount(count)
		return bodyReader, true
	}
	meta, err := protocol.ExtractParsed(r.URL.Path, &parsed)
	if err != nil {
		_ = bodyReader.Close()
		count.Outcome = "invalid_json"
		s.observeIngress(r.Context(), count)
		s.recordCount(count)
		setLocalID()
		http.Error(w, "invalid JSON request", http.StatusBadRequest)
		return nil, false
	}
	blockPlan := sessionPlanForParsedRequest(r, credential, s.clientIP(r), &parsed, meta.Protocol)
	res := s.evaluateTurn(r.Context(), r, "http", requestID, contentType, r.ContentLength, p, state, meta, count, blockPlan, applies)
	if res.canceled {
		_ = bodyReader.Close()
		abortCanceledRequest(w, r)
		return nil, false
	}
	if res.blocked {
		_ = bodyReader.Close()
		writeBlock(w, meta.Protocol, requestID, res.blockMessage)
		return nil, false
	}
	return bodyReader, true
}

func (s *Server) applyForwardedHeaders(dst http.Header, in *http.Request) {
	dst.Del("X-Real-IP")
	if ip := s.clientIP(in); ip != "" {
		dst.Set("X-Forwarded-For", ip)
		dst.Set("X-Real-IP", ip)
	} else {
		dst.Del("X-Forwarded-For")
	}
	if peer, err := peerIP(in); err == nil && s.trustsProxy(peer) {
		if proto := strings.ToLower(in.Header.Get("X-Forwarded-Proto")); proto == "http" || proto == "https" {
			dst.Set("X-Forwarded-Proto", proto)
		}
		if host := in.Header.Get("X-Forwarded-Host"); host != "" && !strings.ContainsAny(host, "/, \t\r\n?#@\\") {
			dst.Set("X-Forwarded-Host", host)
		}
	}
}

type turnResult struct {
	blocked      bool
	frozen       bool
	canceled     bool
	blockMessage string
	outcome      string
}

func (s *Server) evaluateTurn(ctx context.Context, r *http.Request, transport, requestID, contentType string, requestBytes int64, p policy.Policy, state *forwardState, meta protocol.Request, count Count, blockPlan sessionBlockPlan, applies func(policy.Scene) bool) turnResult {
	if ctx.Err() != nil {
		return turnResult{canceled: true}
	}
	count.UserInput = meta.Text != ""
	s.observeIngress(ctx, count)
	credential := ""
	if state != nil {
		credential = state.key
	}
	meta.SessionID = requestSession(r, meta.SessionID)
	if meta.SessionID == "" {
		meta.SessionID = blockPlan.sessionID
	}
	if meta.SessionID != "" {
		blockPlan.explicit = hashSessionKey(credential, meta.SessionID)
	}
	event := s.baseEvent(r, transport, requestID, contentType, requestBytes, meta, p)
	if event.CredentialID == "" && state != nil {
		event.CredentialID = state.key
	}
	event.sessionPlan = &blockPlan
	if meta.SessionID != "" {
		event.SessionSource = "explicit"
		event.SessionRef = shortSessionRef(meta.SessionID)
	}
	if slices.ContainsFunc(p.Scenes, func(scene policy.Scene) bool { return applies(scene) && scene.SessionBlockEnabled }) {
		if blockedKey, source := s.sessionBlocked(ctx, blockPlan); blockedKey != "" {
			event.SessionSource = source
			event.SessionRef = shortSessionRef(blockedKey)
			count.Outcome = "session_blocked"
			event.Kind = "warning"
			event.Decision = policy.Decision{Action: policy.Block}
			event.ErrorKind = "session_blocked"
			s.writeEvent(ctx, event)
			s.recordCount(count)
			return turnResult{
				blocked:      true,
				frozen:       true,
				blockMessage: p.FormatBlockMessage(requestID, r.URL.Path, meta.Model),
				outcome:      count.Outcome,
			}
		}
		if ctx.Err() != nil {
			return turnResult{canceled: true}
		}
	}
	if meta.Text == "" {
		count.Outcome = "no_text"
		s.recordCount(count)
		return turnResult{outcome: count.Outcome}
	}
	if state != nil && state.key != "" {
		if provider, ok := s.Store.(KeySampleRateProvider); ok {
			rate, err := provider.KeySampleRate(ctx, state.key)
			switch {
			case errors.Is(err, context.Canceled) || ctx.Err() != nil:
				return turnResult{canceled: true}
			case err != nil:
				slog.Warn("key sampling lookup failed; review continues", "error", err)
			case rate < 0 || rate > 100:
				slog.Warn("key sampling rate is invalid; review continues", "rate", rate)
			case !sampledForReview(state.key, requestID, rate):
				if rate == 0 {
					event.Kind = "exempt"
					event.Decision = policy.Decision{Action: policy.Allow, Reason: "key_exempt"}
					count.Outcome = "exempt"
				} else {
					event.Kind = "sampled"
					event.Decision = policy.Decision{Action: policy.Allow, Reason: "sampling_skipped"}
					count.Outcome = "sampled"
				}
				s.writeEvent(ctx, event)
				s.recordCount(count)
				return turnResult{outcome: count.Outcome}
			}
		}
	}
	if ctx.Err() != nil {
		return turnResult{canceled: true}
	}
	if !slices.ContainsFunc(p.Scenes, func(scene policy.Scene) bool { return applies(scene) && scene.Mode() == policy.Blocking }) {
		asyncPlan := blockPlan.detachForAsync(event.SessionSource != "")
		if asyncPlan.derive != nil {
			event.sessionPlan = &asyncPlan
		} else {
			event.sessionPlan = nil
		}
		if !s.startReview(event, p, count, asyncPlan) {
			count.Outcome = "review_busy"
			now := time.Now().Unix()
			last := s.reviewBusyLoggedAt.Load()
			if now-last >= 30 && s.reviewBusyLoggedAt.CompareAndSwap(last, now) {
				slog.Warn("nonblocking review capacity reached; review skipped", "limit", s.AsyncReviewConcurrency)
			}
			s.recordCount(count)
			return turnResult{outcome: count.Outcome}
		}
		return turnResult{}
	}
	result, decision := s.review(ctx, event, p, count)
	s.recordCount(result)
	if ctx.Err() != nil {
		return turnResult{canceled: true}
	}
	ttl := winningSceneFreezeTTL(p, decision)
	if ttl > 0 {
		sessionID := event.SessionID
		if sessionID == "" {
			sessionID = meta.SessionID
		}
		s.rememberSessionBlockWithMeta(ctx, blockPlan, ttl, sessionBlockMetaContext{
			SceneID:      decision.SceneID,
			SceneName:    decision.SceneName,
			Reason:       decision.Reason,
			MaskedKey:    event.MaskedKey,
			SessionID:    sessionID,
			CredentialID: event.CredentialID,
		})
	}
	var blockMessage string
	if decision.Action == policy.Block {
		blockMessage = p.FormatBlockMessage(requestID, r.URL.Path, meta.Model)
	}
	return turnResult{
		blocked:      decision.Action == policy.Block,
		frozen:       ttl > 0,
		blockMessage: blockMessage,
		outcome:      result.Outcome,
	}
}

func shortSessionRef(value string) string {
	if len(value) <= 12 {
		return value
	}
	return value[:12]
}

func (e *Event) ensureHydrated() {
	if e.hydrate != nil {
		fn := e.hydrate
		e.hydrate = nil
		fn(e)
	}
}

func fastMediaType(contentType string) string {
	switch contentType {
	case "":
		return ""
	case "application/json", "application/json; charset=utf-8", "application/json;charset=utf-8":
		return "application/json"
	case "text/plain", "text/plain; charset=utf-8":
		return "text/plain"
	}
	parsed, _, _ := mime.ParseMediaType(contentType)
	return parsed
}

func (s *Server) baseEvent(r *http.Request, transport, requestID, contentType string, requestBytes int64, meta protocol.Request, p policy.Policy) Event {
	event := Event{
		Time:         time.Now().UTC(),
		RequestID:    requestID,
		Transport:    transport,
		Protocol:     meta.Protocol,
		Endpoint:     r.URL.Path,
		Model:        meta.Model,
		Text:         meta.Text,
		previewChars: p.PreviewChars,
	}
	event.hydrate = func(e *Event) {
		e.EndpointGroup = protocol.Group(meta.Protocol)
		e.ImageOperation = protocol.ImageOperation(meta.Protocol)
		e.Stream = meta.Stream
		e.HasNonText = meta.HasNonText
		if e.InputChars == 0 && meta.Text != "" {
			e.InputChars = utf8.RuneCountInString(meta.Text)
		}
		e.ContentType = fastMediaType(contentType)
		e.RequestBytes = requestBytes
		e.Parameters = meta.Parameters
		e.ClientIP = s.clientIP(r)
		e.UserAgent = r.UserAgent()
		e.SessionID = meta.SessionID
		e.ClientRequestID = requestHeader(r, "X-Client-Request-Id", "X-Request-Id")
		if e.CredentialID == "" {
			if state, ok := r.Context().Value(forwardStateKey{}).(*forwardState); ok && state != nil {
				e.CredentialID = state.key
			}
		}
	}
	return event
}

func (s *Server) recordClassifierLatency(ms int64) {
	if ms <= 0 {
		ms = 1
	}
	s.lastClassifierMS.Store(ms)
}

func (s *Server) markClassifier(err error, timedOut bool) {
	s.statusMu.Lock()
	s.lastCheckedAt = time.Now().UTC()
	if err == nil {
		s.classifierState = "ok"
		s.statusMu.Unlock()
		return
	}
	kind := classifierErrorKind(err, timedOut)
	s.classifierState = "error"
	s.lastErrorAt = s.lastCheckedAt
	s.lastErrorKind = kind
	s.statusMu.Unlock()
	s.NotifyAlert("classifier_error", "critical", "分类器调用异常", "分类器返回错误："+kind)
}

func classifierErrorKind(err error, timedOut bool) string {
	if timedOut {
		return "classifier_timeout"
	}
	if errors.Is(err, ErrInvalidClassifierResponse) {
		return "classifier_invalid_response"
	}
	return "classifier_unavailable"
}

const minStoredEventFoldLimit = 10000

func (s *Server) writeEvent(ctx context.Context, e Event) {
	e.ensureHydrated()
	if e.ID == "" {
		e.ID = newID()
	}
	if e.SessionSource == "" && e.sessionPlan != nil {
		if transcript := e.sessionPlan.history(); transcript.exact != "" {
			e.SessionSource, e.SessionRef = "history", shortSessionRef(transcript.exact)
		}
	}
	// Cap huge exempt/sampled/warning stored text so multi-MB prompts never become
	// TOAST blobs, while keeping normal-length hits 100% untouched.
	if !e.TextFolded && e.Kind != "hit" && len(e.Text) > minStoredEventFoldLimit {
		chars := utf8.RuneCountInString(e.Text)
		if chars > minStoredEventFoldLimit {
			limit := minStoredEventFoldLimit
			if cfg, err := s.Store.Jev(ctx); err == nil && cfg.inputLimit() > limit {
				limit = cfg.inputLimit()
			}
			if chars > limit {
				folded := FoldHeadTail(e.Text, limit)
				e.Text = folded.Text
				e.TextFolded = folded.Folded
				e.OmittedChars = folded.OmittedChars
				e.InputChars = folded.OriginalChars
			}
		}
	}
	previewChars := e.previewChars
	e.sessionPlan = nil
	e.previewChars = nil
	e.Redact()
	if e.TextPreview == "" && previewChars != nil && *previewChars > 0 {
		e.TextPreview = truncateRunes(strings.TrimSpace(e.Text), *previewChars)
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	writeErr := s.Store.WriteEvent(writeCtx, e)
	if writeErr != nil {
		slog.Error("record event failed", "error", writeErr, "request_id", e.RequestID)
	}
	s.checkSpoolAlert(writeErr != nil)
}

func newID() string {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(value[:])
}

func preview(text string, length int) string {
	if length <= 0 {
		return ""
	}
	return truncateRunes(strings.TrimSpace(privacy.RedactText(text)), length)
}

func truncateRunes(text string, length int) string {
	if length <= 0 || text == "" {
		return ""
	}
	count := 0
	for i := range text {
		if count == length {
			return strings.Clone(text[:i])
		}
		count++
	}
	return text
}

func requestHeader(r *http.Request, keys ...string) string {
	for _, key := range keys {
		if value := strings.TrimSpace(r.Header.Get(key)); value != "" {
			return value
		}
	}
	return ""
}

func writeBlock(w http.ResponseWriter, protocolName, requestID, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Request-Id", requestID)
	w.Header().Set("X-Sael-Blocked", "prompt_guard")
	if protocolName == "anthropic" {
		w.Header().Set("Request-Id", requestID)
	}
	w.WriteHeader(http.StatusForbidden)
	var result any
	switch protocolName {
	case "anthropic":
		result = map[string]any{"type": "error", "error": map[string]any{"type": "permission_error", "code": "prompt_guard_blocked", "message": message}}
	case "openai_responses":
		result = map[string]any{"error": map[string]any{"type": "api_error", "code": "prompt_guard_blocked", "message": message}}
	case "gemini":
		result = map[string]any{
			"error": map[string]any{
				"code":    http.StatusForbidden,
				"message": message,
				"status":  "PERMISSION_DENIED",
				"details": []map[string]any{{
					"@type":    "type.googleapis.com/google.rpc.ErrorInfo",
					"reason":   "prompt_guard_blocked",
					"domain":   "sael.prompt_guard",
					"metadata": map[string]string{"request_id": requestID},
				}},
			},
		}
	default:
		result = map[string]any{"error": map[string]any{"type": "permission_error", "code": "prompt_guard_blocked", "message": message}}
	}
	_ = json.NewEncoder(w).Encode(result)
}
