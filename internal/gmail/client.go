package gmail

import (
	"context"
	"net/http"
	"sync"
	"time"

	gmailv1 "google.golang.org/api/gmail/v1"

	"github.com/bloxsome/gmail-cleaner-go/internal/state"
)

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

// GoogleClient implements Client using the official Google Gmail v1 API.
type GoogleClient struct {
	svc *gmailv1.Service
}

// NewGoogleClient wraps an authenticated *gmailv1.Service.
func NewGoogleClient(svc *gmailv1.Service) *GoogleClient {
	return &GoogleClient{svc: svc}
}

func (g *GoogleClient) GetProfile(ctx context.Context) (string, error) {
	p, err := g.svc.Users.GetProfile("me").Context(ctx).Do()
	if err != nil {
		return "", err
	}
	return p.EmailAddress, nil
}

func (g *GoogleClient) ListMessages(ctx context.Context, query string, maxResults int64, pageToken string) ([]string, string, int64, error) {
	call := g.svc.Users.Messages.List("me").Context(ctx).MaxResults(maxResults)
	if query != "" {
		call = call.Q(query)
	}
	if pageToken != "" {
		call = call.PageToken(pageToken)
	}
	resp, err := call.Do()
	if err != nil {
		return nil, "", 0, err
	}
	ids := make([]string, 0, len(resp.Messages))
	for _, m := range resp.Messages {
		ids = append(ids, m.Id)
	}
	return ids, resp.NextPageToken, resp.ResultSizeEstimate, nil
}

// BatchGetMessagesMetadata fetches metadata for ids concurrently using a bounded worker pool.
func (g *GoogleClient) BatchGetMessagesMetadata(ctx context.Context, ids []string, metadataHeaders []string) []*gmailv1.Message {
	results := make([]*gmailv1.Message, len(ids))
	if len(ids) == 0 {
		return results
	}

	const maxWorkers = 10
	workers := maxWorkers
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
				msg, err := g.svc.Users.Messages.Get("me", ids[idx]).
					Context(ctx).
					Format("metadata").
					MetadataHeaders(metadataHeaders...).
					Do()
				if err == nil {
					results[idx] = msg
				}
			}
		}()
	}
	wg.Wait()
	return results
}

// BatchGetMessagesFull fetches full message payloads for ids concurrently using a bounded worker pool.
func (g *GoogleClient) BatchGetMessagesFull(ctx context.Context, ids []string) []*gmailv1.Message {
	results := make([]*gmailv1.Message, len(ids))
	if len(ids) == 0 {
		return results
	}

	const maxWorkers = 10
	workers := maxWorkers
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
				msg, err := g.svc.Users.Messages.Get("me", ids[idx]).
					Context(ctx).
					Format("full").
					Do()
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
	return g.svc.Users.Messages.BatchModify("me", req).Context(ctx).Do()
}

func (g *GoogleClient) ListLabels(ctx context.Context) ([]*gmailv1.Label, error) {
	resp, err := g.svc.Users.Labels.List("me").Context(ctx).Do()
	if err != nil {
		return nil, err
	}
	return resp.Labels, nil
}

func (g *GoogleClient) GetLabel(ctx context.Context, id string) (*gmailv1.Label, error) {
	return g.svc.Users.Labels.Get("me", id).Context(ctx).Do()
}

func (g *GoogleClient) CreateLabel(ctx context.Context, name string) (*gmailv1.Label, error) {
	lbl := &gmailv1.Label{
		Name:                  name,
		LabelListVisibility:   "labelShow",
		MessageListVisibility: "show",
	}
	return g.svc.Users.Labels.Create("me", lbl).Context(ctx).Do()
}

func (g *GoogleClient) DeleteLabel(ctx context.Context, id string) error {
	return g.svc.Users.Labels.Delete("me", id).Context(ctx).Do()
}
