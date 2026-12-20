package gateway

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

const (
	statusClientClosedRequest         = 499
	defaultBodyReadTimeout            = 30 * time.Second
	defaultMaxInFlightBodyBytes       = 512 << 20
	defaultAdminMaxBodyBytes    int64 = 2 << 20
	bodyStage1Prealloc          int64 = (1 << 20) + 1  // 1 MiB + EOF probe byte
	bodyStage2Prealloc          int64 = (8 << 20) + 1  // 8 MiB + EOF probe byte
	bodyStage3MaxPrealloc       int64 = (64 << 20) + 1 // 64 MiB + EOF probe byte
)

var (
	errSecurityUnavailable = errors.New("security store unavailable")
	errBodyBudgetExceeded  = errors.New("in-flight request body memory budget exceeded")
)

type requestIDKey struct{}

func withRequestID(ctx context.Context, id string) context.Context {
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, requestIDKey{}, id)
}

func requestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

type bodyReadTrackerKey struct{}

// bodyReadTracker records the first non-EOF error observed while reading an
// unbuffered client request body so ReverseProxy.ErrorHandler can attribute
// client upload failures accurately instead of misreporting them as 502.
type bodyReadTracker struct {
	rc  io.ReadCloser
	err atomic.Pointer[error]
}

func (b *bodyReadTracker) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		e := err
		b.err.CompareAndSwap(nil, &e)
	}
	return n, err
}

func (b *bodyReadTracker) Close() error {
	return b.rc.Close()
}

func (b *bodyReadTracker) Err() error {
	if b == nil {
		return nil
	}
	if p := b.err.Load(); p != nil {
		return *p
	}
	return nil
}

func withBodyReadTracker(r *http.Request) *http.Request {
	if r == nil || r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
		return r
	}
	if _, buffered := r.Body.(*releaseOnEOFReader); buffered {
		return r
	}
	if existing, ok := r.Context().Value(bodyReadTrackerKey{}).(*bodyReadTracker); ok && existing != nil {
		return r
	}
	tracker := &bodyReadTracker{rc: r.Body}
	r.Body = tracker
	return r.WithContext(context.WithValue(r.Context(), bodyReadTrackerKey{}, tracker))
}

func bodyReadTrackerFromContext(ctx context.Context) *bodyReadTracker {
	if ctx == nil {
		return nil
	}
	tracker, _ := ctx.Value(bodyReadTrackerKey{}).(*bodyReadTracker)
	return tracker
}

// releaseOnEOFReader serves a buffered request body and releases its backing
// slice as soon as the upstream transport finishes reading it (EOF) or closes
// it, preventing large POST bodies from staying pinned in heap across long SSE
// response streams.
type releaseOnEOFReader struct {
	mu          sync.Mutex
	buf         []byte
	off         int
	releaseOnce sync.Once
	onRelease   func()
}

func newReleaseOnEOFReader(buf []byte, onRelease func()) *releaseOnEOFReader {
	r := &releaseOnEOFReader{buf: buf, onRelease: onRelease}
	if len(buf) == 0 {
		r.buf = nil
		r.release()
	}
	return r
}

func (r *releaseOnEOFReader) release() {
	r.releaseOnce.Do(func() {
		if r.onRelease != nil {
			r.onRelease()
		}
	})
}

func (r *releaseOnEOFReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	if r.off >= len(r.buf) {
		r.buf = nil
		r.mu.Unlock()
		r.release()
		return 0, io.EOF
	}
	n := copy(p, r.buf[r.off:])
	r.off += n
	done := r.off >= len(r.buf)
	if done {
		r.buf = nil
	}
	r.mu.Unlock()
	if done {
		r.release()
	}
	return n, nil
}

func (r *releaseOnEOFReader) Close() error {
	r.mu.Lock()
	r.buf = nil
	r.mu.Unlock()
	r.release()
	return nil
}

func (s *Server) limitBody(w http.ResponseWriter, r *http.Request) bool {
	return limitBodyWith(w, r, s.MaxBodyBytes)
}

func (s *Server) effectiveAdminMaxBodyBytes() int64 {
	limit := s.AdminMaxBodyBytes
	if limit <= 0 {
		limit = defaultAdminMaxBodyBytes
	}
	if s.MaxBodyBytes > 0 && s.MaxBodyBytes < limit {
		limit = s.MaxBodyBytes
	}
	return limit
}

func (s *Server) limitAdminBody(w http.ResponseWriter, r *http.Request) bool {
	return limitBodyWith(w, r, s.effectiveAdminMaxBodyBytes())
}

func limitBodyWith(w http.ResponseWriter, r *http.Request, limit int64) bool {
	if limit <= 0 {
		return true
	}
	if r.ContentLength > limit {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	return true
}

func isTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// abortCanceledRequest ends a request whose client disconnected without writing
// an implicit 200 OK or bogus 502. Inside net/http.Server it uses the standard
// http.ErrAbortHandler sentinel; outside http.Server (e.g. ResponseRecorder) it
// records 499.
func abortCanceledRequest(w http.ResponseWriter, r *http.Request) {
	if r != nil && r.Context().Value(http.ServerContextKey) != nil {
		panic(http.ErrAbortHandler)
	}
	w.WriteHeader(statusClientClosedRequest)
}

func writeClientBodyError(w http.ResponseWriter, r *http.Request, err error) {
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		w.Header().Set("Connection", "close")
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	if isTimeoutErr(err) {
		w.Header().Set("Connection", "close")
		http.Error(w, "request body read timed out", http.StatusRequestTimeout)
		return
	}
	if r != nil && r.Context().Err() != nil {
		abortCanceledRequest(w, r)
		return
	}
	w.Header().Set("Connection", "close")
	http.Error(w, "unable to read request", http.StatusBadRequest)
}

func writeDecodeError(w http.ResponseWriter, r *http.Request, err error, badReqMsg string) {
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	if r != nil && r.Context().Err() != nil {
		abortCanceledRequest(w, r)
		return
	}
	http.Error(w, badReqMsg, http.StatusBadRequest)
}

// bodyBudgetReservation tracks the exact buffered slice capacity reserved from
// Server.inFlightBodyBytes for a single request and guarantees once-only release.
type bodyBudgetReservation struct {
	server   *Server
	reserved atomic.Int64
	once     sync.Once
}

func (s *Server) newBodyBudgetReservation() *bodyBudgetReservation {
	return &bodyBudgetReservation{server: s}
}

func (s *Server) tryReserveBodyBytes(delta int64) bool {
	if s == nil || s.MaxInFlightBodyBytes <= 0 || delta <= 0 {
		return true
	}
	for {
		cur := s.inFlightBodyBytes.Load()
		if cur+delta > s.MaxInFlightBodyBytes {
			return false
		}
		if s.inFlightBodyBytes.CompareAndSwap(cur, cur+delta) {
			return true
		}
	}
}

func (r *bodyBudgetReservation) reserveTo(target int64) bool {
	if r == nil || r.server == nil || r.server.MaxInFlightBodyBytes <= 0 {
		return true
	}
	cur := r.reserved.Load()
	if target <= cur {
		return true
	}
	delta := target - cur
	if !r.server.tryReserveBodyBytes(delta) {
		return false
	}
	r.reserved.Add(delta)
	return true
}

func (r *bodyBudgetReservation) remaining() int64 {
	if r == nil || r.server == nil || r.server.MaxInFlightBodyBytes <= 0 {
		return -1
	}
	rem := r.server.MaxInFlightBodyBytes - r.server.inFlightBodyBytes.Load()
	if rem < 0 {
		return 0
	}
	return rem
}

func (r *bodyBudgetReservation) Release() {
	if r == nil {
		return
	}
	r.once.Do(func() {
		if n := r.reserved.Swap(0); n > 0 && r.server != nil {
			r.server.inFlightBodyBytes.Add(-n)
		}
	})
}

// slidingDeadlineReader applies a sliding read deadline to a request body via
// http.ResponseController, refreshing at most once per refreshStep and clearing
// the deadline on Clear() so keep-alive / upgraded connections are unaffected.
type slidingDeadlineReader struct {
	rc          io.ReadCloser
	ctrl        *http.ResponseController
	timeout     time.Duration
	refreshStep time.Duration
	lastSet     time.Time
	active      bool
	unsupported bool
}

func newSlidingDeadlineReader(w http.ResponseWriter, body io.ReadCloser, timeout time.Duration) *slidingDeadlineReader {
	if w == nil || timeout <= 0 {
		return &slidingDeadlineReader{rc: body, unsupported: true}
	}
	step := 5 * time.Second
	if third := timeout / 3; third > 0 && third < step {
		step = third
	}
	return &slidingDeadlineReader{
		rc:          body,
		ctrl:        http.NewResponseController(w),
		timeout:     timeout,
		refreshStep: step,
	}
}

func (s *slidingDeadlineReader) Read(p []byte) (int, error) {
	if !s.unsupported {
		now := time.Now()
		if !s.active || now.Sub(s.lastSet) >= s.refreshStep {
			err := s.ctrl.SetReadDeadline(now.Add(s.timeout))
			if errors.Is(err, http.ErrNotSupported) {
				s.unsupported = true
			} else if err == nil {
				s.active = true
				s.lastSet = now
			}
		}
	}
	return s.rc.Read(p)
}

func (s *slidingDeadlineReader) Close() error {
	if s.rc == nil {
		return nil
	}
	return s.rc.Close()
}

func (s *slidingDeadlineReader) Clear() {
	if s != nil && s.active && s.ctrl != nil {
		_ = s.ctrl.SetReadDeadline(time.Time{})
		s.active = false
	}
}

// Expire immediately expires the underlying read deadline so net/http's
// post-handler request body cleanup cannot block on an unconsumed or stalled
// client upload after an early error response.
func (s *slidingDeadlineReader) Expire() {
	if s != nil && !s.unsupported && s.ctrl != nil {
		_ = s.ctrl.SetReadDeadline(time.Now())
		s.active = false
	}
}

func readRequestBody(body io.Reader, contentLength, maxBodyBytes int64) ([]byte, error) {
	return readRequestBodyWithBudget(body, contentLength, maxBodyBytes, nil)
}

// readRequestBodyWithBudget reads body with a 3-stage preallocation ramp
// (1 MiB -> 8 MiB -> min(CL+1, 64 MiB), clamped to min(CL+1, maxBodyBytes+1))
// while accounting slice backing capacity against the optional in-flight budget.
func readRequestBodyWithBudget(body io.Reader, contentLength, maxBodyBytes int64, budget *bodyBudgetReservation) ([]byte, error) {
	var limit int64
	if maxBodyBytes > 0 {
		limit = maxBodyBytes + 1
	}
	var target int64
	if contentLength > 0 {
		target = contentLength + 1
		if limit > 0 && target > limit {
			target = limit
		}
	}
	var initial int64
	if target > 0 {
		initial = min(target, bodyStage1Prealloc)
	} else {
		initial = 512
		if limit > 0 && initial > limit {
			initial = limit
		}
		if budget != nil && budget.server != nil && budget.server.MaxInFlightBodyBytes > 0 && initial > budget.server.MaxInFlightBodyBytes {
			initial = budget.server.MaxInFlightBodyBytes
		}
	}
	if initial <= 0 {
		initial = 1
	}
	if budget != nil && !budget.reserveTo(initial) {
		return nil, errBodyBudgetExceeded
	}
	buf := make([]byte, 0, initial)
	for {
		if len(buf) == cap(buf) {
			curCap := int64(cap(buf))
			var nextCap int64
			switch {
			case target > curCap && curCap < bodyStage2Prealloc:
				nextCap = min(target, bodyStage2Prealloc)
			case target > curCap && curCap < bodyStage3MaxPrealloc:
				nextCap = min(target, bodyStage3MaxPrealloc)
			default:
				nextCap = curCap * 2
				if nextCap < 512 {
					nextCap = 512
				}
				if target > curCap && nextCap > target {
					nextCap = target
				}
			}
			if limit > 0 && nextCap > limit {
				nextCap = limit
			}
			if nextCap <= curCap {
				var probe [1]byte
				n, err := body.Read(probe[:])
				if n > 0 {
					buf = append(buf, probe[0])
				}
				if err != nil {
					if errors.Is(err, io.EOF) {
						return buf, nil
					}
					return buf, err
				}
				continue
			}
			if budget != nil {
				if rem := budget.remaining(); rem >= 0 && nextCap-curCap > rem {
					if rem == 0 {
						return nil, errBodyBudgetExceeded
					}
					nextCap = curCap + rem
				}
				if !budget.reserveTo(nextCap) {
					return nil, errBodyBudgetExceeded
				}
			}
			grown := make([]byte, len(buf), nextCap)
			copy(grown, buf)
			buf = grown
		}
		n, err := body.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err != nil {
			if errors.Is(err, io.EOF) {
				return buf, nil
			}
			return buf, err
		}
	}
}
