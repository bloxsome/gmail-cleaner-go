package gmail

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"time"

	gmailv1 "google.golang.org/api/gmail/v1"
	"google.golang.org/api/googleapi"

	"github.com/bloxsome/gmail-cleaner-go/internal/state"
)

// Gmail API quota costs per official documentation (per-user limit: 6,000 units/min = 100 units/sec).
const (
	quotaCostProfile     = 1
	quotaCostList        = 5
	quotaCostGet         = 5
	quotaCostBatchModify = 50
	quotaCostLabelRead   = 1
	quotaCostLabelWrite  = 5

	// Stay safely under Gmail's 100 units/sec per-user sustained limit.
	defaultQuotaRatePerSec = 85.0
	defaultQuotaBurst      = 150.0
	maxBatchWorkers        = 5
	maxBatchModifySize     = 1000
	maxRetryAttempts       = 6
	baseRetryBackoff       = 1 * time.Second
	maxRetryBackoff        = 32 * time.Second
)

var sharedQuotaLimiter = newQuotaLimiter(defaultQuotaRatePerSec, defaultQuotaBurst)

// quotaLimiter is a lightweight, context-aware token bucket for Gmail API quota units.
type quotaLimiter struct {
	mu       sync.Mutex
	rate     float64
	burst    float64
	tokens   float64
	lastTime time.Time
}

func newQuotaLimiter(ratePerSec, burst float64) *quotaLimiter {
	return &quotaLimiter{
		rate:     ratePerSec,
		burst:    burst,
		tokens:   burst,
		lastTime: time.Now(),
	}
}

func (l *quotaLimiter) wait(ctx context.Context, cost int) error {
	if l == nil || cost <= 0 {
		return ctx.Err()
	}
	needed := float64(cost)
	for {
		l.mu.Lock()
		now := time.Now()
		elapsed := now.Sub(l.lastTime).Seconds()
		if elapsed > 0 {
			l.tokens += elapsed * l.rate
			if l.tokens > l.burst {
				l.tokens = l.burst
			}
			l.lastTime = now
		}

		if l.tokens >= needed {
			l.tokens -= needed
			l.mu.Unlock()
			return nil
		}

		deficit := needed - l.tokens
		waitDur := time.Duration((deficit / l.rate) * float64(time.Second))
		if waitDur < 10*time.Millisecond {
			waitDur = 10 * time.Millisecond
		}
		l.mu.Unlock()

		timer := time.NewTimer(waitDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// Client abstracts the Gmail API calls used by Gmail Cleaner for clean testing.
type Client interface {
	GetProfile(ctx context.Context) (string, error)
	ListMessages(ctx context.Context, query string, maxResults int64, pageToken string) (ids []string, nextPageToken string, resultSizeEstimate int64, err error)
	BatchGetMessagesMetadata(ctx context.Context, ids []string, metadataHeaders []string) []*gmailv1.Message
	BatchGetMessagesFull(ctx context.Context, ids []string) []*gmailv1.Message
	BatchModifyMessages(ctx context.Context, ids []string, addLabels, removeLabels []string) error
	ListLabels(ctx context.Context) ([]*gmailv1.Label, error)
	GetLabel(ctx context.Context, id string) (*gmailv1.Label, error)
	CreateLabel(ctx context.Context, name string) (*gmailv1.Label, error)
	DeleteLabel(ctx context.Context, id string) error
}

// ClientProvider returns an authenticated Gmail Client or a user-facing error message.
type ClientProvider func(ctx context.Context) (Client, string)

// Service orchestrates Gmail operations against AppState and a Gmail ClientProvider.
type Service struct {
	State      *state.AppState
	GetClient  ClientProvider
	HTTPClient *http.Client
	Sleep      func(time.Duration)
}

// NewService creates a Service with default SSRF-safe HTTP client and time.Sleep.
func NewService(st *state.AppState, provider ClientProvider) *Service {
	return &Service{
		State:      st,
		GetClient:  provider,
		HTTPClient: newSafeHTTPClient(10 * time.Second),
		Sleep:      time.Sleep,
	}
}

func (s *Service) sleep(d time.Duration) {
	if s.Sleep != nil {
		s.Sleep(d)
		return
	}
	time.Sleep(d)
}

// GoogleClient implements Client using the official Google Gmail v1 API with
// quota pacing and exponential backoff retry on rate-limit errors.
type GoogleClient struct {
	svc         *gmailv1.Service
	limiter     *quotaLimiter
	baseBackoff time.Duration
}

// NewGoogleClient wraps an authenticated *gmailv1.Service.
func NewGoogleClient(svc *gmailv1.Service) *GoogleClient {
	return &GoogleClient{
		svc:         svc,
		limiter:     sharedQuotaLimiter,
		baseBackoff: baseRetryBackoff,
	}
}

func isRetryableGmailError(err error) bool {
	if err == nil {
		return false
	}
	var gErr *googleapi.Error
	if !errors.As(err, &gErr) {
		return false
	}
	switch gErr.Code {
	case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	case http.StatusForbidden:
		for _, item := range gErr.Errors {
			switch item.Reason {
			case "rateLimitExceeded", "userRateLimitExceeded", "quotaExceeded", "dailyLimitExceeded":
				return true
			}
		}
		lower := strings.ToLower(gErr.Message)
		return strings.Contains(lower, "rate limit") || strings.Contains(lower, "quota")
	default:
		return false
	}
}

func (g *GoogleClient) doWithRetry(ctx context.Context, quotaCost int, fn func() error) error {
	backoff := g.baseBackoff
	if backoff <= 0 {
		backoff = baseRetryBackoff
	}

	var lastErr error
	for attempt := 0; attempt <= maxRetryAttempts; attempt++ {
		if err := g.limiter.wait(ctx, quotaCost); err != nil {
			return err
		}

		err := fn()
		if err == nil {
			return nil
		}
		lastErr = err

		if !isRetryableGmailError(err) || attempt == maxRetryAttempts {
			return err
		}

		// Exponential backoff with jitter (50%..100% of current window, capped at maxRetryBackoff).
		delay := backoff
		if delay > maxRetryBackoff {
			delay = maxRetryBackoff
		}
		jittered := delay/2 + time.Duration(rand.Int64N(int64(delay/2)+1))

		timer := time.NewTimer(jittered)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}

		backoff *= 2
		if backoff > maxRetryBackoff {
			backoff = maxRetryBackoff
		}
	}
	return lastErr
}

func (g *GoogleClient) GetProfile(ctx context.Context) (string, error) {
	var email string
	err := g.doWithRetry(ctx, quotaCostProfile, func() error {
		p, err := g.svc.Users.GetProfile("me").Context(ctx).Do()
		if err != nil {
			return err
		}
		email = p.EmailAddress
		return nil
	})
	return email, err
}

func (g *GoogleClient) ListMessages(ctx context.Context, query string, maxResults int64, pageToken string) ([]string, string, int64, error) {
	var (
		ids      []string
		nextTok  string
		estimate int64
	)
	err := g.doWithRetry(ctx, quotaCostList, func() error {
		call := g.svc.Users.Messages.List("me").Context(ctx).MaxResults(maxResults)
		if query != "" {
			call = call.Q(query)
		}
		if pageToken != "" {
			call = call.PageToken(pageToken)
		}
		resp, err := call.Do()
		if err != nil {
			return err
		}
		ids = make([]string, 0, len(resp.Messages))
		for _, m := range resp.Messages {
			ids = append(ids, m.Id)
		}
		nextTok = resp.NextPageToken
		estimate = resp.ResultSizeEstimate
		return nil
	})
	if err != nil {
		return nil, "", 0, err
	}
	return ids, nextTok, estimate, nil
}

// BatchGetMessagesMetadata fetches metadata for ids concurrently using a quota-paced worker pool.
func (g *GoogleClient) BatchGetMessagesMetadata(ctx context.Context, ids []string, metadataHeaders []string) []*gmailv1.Message {
	results := make([]*gmailv1.Message, len(ids))
	if len(ids) == 0 {
		return results
	}

	workers := maxBatchWorkers
	if len(ids) < workers {
		workers = len(ids)
	}

	jobs := make(chan int, len(ids))
	for i := range ids {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if ctx.Err() != nil {
					return
				}
				var msg *gmailv1.Message
				err := g.doWithRetry(ctx, quotaCostGet, func() error {
					var callErr error
					msg, callErr = g.svc.Users.Messages.Get("me", ids[idx]).
						Context(ctx).
						Format("metadata").
						MetadataHeaders(metadataHeaders...).
						Do()
					return callErr
				})
				if err == nil {
					results[idx] = msg
				}
			}
		}()
	}
	wg.Wait()
	return results
}

// BatchGetMessagesFull fetches full message payloads for ids concurrently using a quota-paced worker pool.
func (g *GoogleClient) BatchGetMessagesFull(ctx context.Context, ids []string) []*gmailv1.Message {
	results := make([]*gmailv1.Message, len(ids))
	if len(ids) == 0 {
		return results
	}

	workers := maxBatchWorkers
	if len(ids) < workers {
		workers = len(ids)
	}

	jobs := make(chan int, len(ids))
	for i := range ids {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if ctx.Err() != nil {
					return
				}
				var msg *gmailv1.Message
				err := g.doWithRetry(ctx, quotaCostGet, func() error {
					var callErr error
					msg, callErr = g.svc.Users.Messages.Get("me", ids[idx]).
						Context(ctx).
						Format("full").
						Do()
					return callErr
				})
				if err == nil {
					results[idx] = msg
				}
			}
		}()
	}
	wg.Wait()
	return results
}

func (g *GoogleClient) BatchModifyMessages(ctx context.Context, ids []string, addLabels, removeLabels []string) error {
	req := &gmailv1.BatchModifyMessagesRequest{
		Ids:            ids,
		AddLabelIds:    addLabels,
		RemoveLabelIds: removeLabels,
	}
	return g.doWithRetry(ctx, quotaCostBatchModify, func() error {
		return g.svc.Users.Messages.BatchModify("me", req).Context(ctx).Do()
	})
}

func (g *GoogleClient) ListLabels(ctx context.Context) ([]*gmailv1.Label, error) {
	var labels []*gmailv1.Label
	err := g.doWithRetry(ctx, quotaCostLabelRead, func() error {
		resp, err := g.svc.Users.Labels.List("me").Context(ctx).Do()
		if err != nil {
			return err
		}
		labels = resp.Labels
		return nil
	})
	return labels, err
}

func (g *GoogleClient) GetLabel(ctx context.Context, id string) (*gmailv1.Label, error) {
	var lbl *gmailv1.Label
	err := g.doWithRetry(ctx, quotaCostLabelRead, func() error {
		var callErr error
		lbl, callErr = g.svc.Users.Labels.Get("me", id).Context(ctx).Do()
		return callErr
	})
	return lbl, err
}

func (g *GoogleClient) CreateLabel(ctx context.Context, name string) (*gmailv1.Label, error) {
	lblReq := &gmailv1.Label{
		Name:                  name,
		LabelListVisibility:   "labelShow",
		MessageListVisibility: "show",
	}
	var created *gmailv1.Label
	err := g.doWithRetry(ctx, quotaCostLabelWrite, func() error {
		var callErr error
		created, callErr = g.svc.Users.Labels.Create("me", lblReq).Context(ctx).Do()
		return callErr
	})
	return created, err
}

func (g *GoogleClient) DeleteLabel(ctx context.Context, id string) error {
	return g.doWithRetry(ctx, quotaCostLabelWrite, func() error {
		return g.svc.Users.Labels.Delete("me", id).Context(ctx).Do()
	})
}
