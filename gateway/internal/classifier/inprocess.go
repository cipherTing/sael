package classifier

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cipherTing/sael/gateway/internal/gateway"
	"github.com/cipherTing/sael/gateway/internal/policy"
	"github.com/cipherTing/sael/sdk"
)

const maxInProcessClientPool = 64

type clientPoolKey struct {
	baseURL string
	apiKey  string
	model   string
	timeout time.Duration
}

type pooledSDKClient struct {
	client   *sdk.Client
	lastUsed atomic.Int64
}

// InProcess evaluates moderation questions directly through the Sael Go SDK
// without spawning a loopback CLI subprocess. It maintains a bounded, keyed
// client pool so draft /admin/jev/test connections never evict hot production
// clients, and disables retries on the hot path to avoid brownout retry storms.
type InProcess struct {
	httpClient *http.Client
	mu         sync.RWMutex
	pool       map[clientPoolKey]*pooledSDKClient
	clock      atomic.Int64
	closeOnce  sync.Once
}

// NewInProcess constructs a ready-to-use in-process SDK classifier.
func NewInProcess() *InProcess {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 1024
	transport.MaxIdleConnsPerHost = 1024
	transport.IdleConnTimeout = 90 * time.Second
	return &InProcess{
		httpClient: &http.Client{
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		pool: make(map[clientPoolKey]*pooledSDKClient, 8),
	}
}

// Mode returns "in_process".
func (*InProcess) Mode() string { return "in_process" }

// Done returns nil because an in-process classifier has no child process that
// can unexpectedly exit.
func (*InProcess) Done() <-chan struct{} { return nil }

// Close releases idle outbound HTTP connections held by the shared transport.
func (c *InProcess) Close() {
	c.closeOnce.Do(func() {
		if c.httpClient != nil {
			c.httpClient.CloseIdleConnections()
		}
	})
}

// Check requires a saved connection snapshot supplied through CheckConfigured.
func (*InProcess) Check(context.Context, string) ([]policy.Answer, error) {
	return nil, errors.New("saved classifier configuration is required")
}

func (c *InProcess) clientFor(settings gateway.JevConfig, timeout time.Duration) (*sdk.Client, error) {
	baseURL := strings.TrimSpace(settings.BaseURL)
	apiKey := settings.APIKey
	model := strings.TrimSpace(settings.Model)
	if baseURL == "" || apiKey == "" || model == "" {
		return nil, errors.New("classifier unavailable")
	}
	key := clientPoolKey{
		baseURL: baseURL,
		apiKey:  apiKey,
		model:   model,
		timeout: timeout,
	}

	tick := c.clock.Add(1)
	c.mu.RLock()
	entry, ok := c.pool[key]
	if ok {
		entry.lastUsed.Store(tick)
		c.mu.RUnlock()
		return entry.client, nil
	}
	c.mu.RUnlock()

	noRetry := sdk.RetryPolicy{MaxRetries: 0}
	client, err := sdk.New(
		sdk.WithBaseURL(baseURL),
		sdk.WithAPIKey(apiKey),
		sdk.WithModel(model),
		sdk.WithTimeout(timeout),
		sdk.WithTotalTimeout(timeout),
		sdk.WithRetryPolicy(noRetry),
		sdk.WithHTTPClient(c.httpClient),
	)
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if existing, exists := c.pool[key]; exists {
		existing.lastUsed.Store(c.clock.Add(1))
		return existing.client, nil
	}
	if len(c.pool) >= maxInProcessClientPool {
		var victimKey clientPoolKey
		var victimTick int64
		first := true
		for k, v := range c.pool {
			t := v.lastUsed.Load()
			if first || t < victimTick {
				first = false
				victimKey = k
				victimTick = t
			}
		}
		if !first {
			delete(c.pool, victimKey)
		}
	}
	pooled := &pooledSDKClient{client: client}
	pooled.lastUsed.Store(c.clock.Add(1))
	c.pool[key] = pooled
	return client, nil
}

// CheckConfigured evaluates text against the requested moderation questions
// using the supplied Jev configuration snapshot with MaxRetries=0.
func (c *InProcess) CheckConfigured(parent context.Context, text string, settings gateway.JevConfig, questions []string) ([]policy.Answer, error) {
	selected, err := selectModerationQuestions(questions)
	if err != nil {
		return nil, err
	}
	timeout := 5 * time.Second
	if settings.TimeoutMS > 0 {
		timeout = time.Duration(settings.TimeoutMS) * time.Millisecond
	}
	client, err := c.clientFor(settings, timeout)
	if err != nil {
		return nil, errors.New("classifier unavailable")
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	result, err := client.Evaluate(ctx, text, selected)
	if err != nil {
		switch {
		case errors.Is(parent.Err(), context.Canceled), errors.Is(err, sdk.ErrAborted):
			return nil, context.Canceled
		case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(err, sdk.ErrTimeout):
			return nil, context.DeadlineExceeded
		case errors.Is(err, sdk.ErrDecode):
			return nil, gateway.ErrInvalidClassifierResponse
		default:
			return nil, errors.New("classifier unavailable")
		}
	}
	if result == nil || len(result.Answers) != len(selected) {
		return nil, gateway.ErrInvalidClassifierResponse
	}
	answers := make([]policy.Answer, 0, len(selected))
	for _, key := range questions {
		q := selected[key]
		ans := policy.Answer{Question: key, Type: q.QuestionType()}
		if ans.Type == "noul" {
			v, ok := result.Noul(key)
			if !ok {
				return nil, gateway.ErrInvalidClassifierResponse
			}
			ans.Value = v.Noul
		} else {
			v, ok := result.Score(key)
			if !ok {
				return nil, gateway.ErrInvalidClassifierResponse
			}
			ans.Value = v.Score
		}
		answers = append(answers, ans)
	}
	if policy.ValidateAnswersFor(answers, questions) != nil {
		return nil, gateway.ErrInvalidClassifierResponse
	}
	return answers, nil
}
