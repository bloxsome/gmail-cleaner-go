package gmail

import (
	"context"
	"encoding/base64"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	gmailv1 "google.golang.org/api/gmail/v1"
	"google.golang.org/api/googleapi"

	"github.com/bloxsome/gmail-cleaner-go/internal/models"
	"github.com/bloxsome/gmail-cleaner-go/internal/state"
)

type modifyCall struct {
	ids          []string
	addLabels    []string
	removeLabels []string
}

type listCall struct {
	query      string
	maxResults int64
	pageToken  string
}

type mockClient struct {
	getProfileFn       func(ctx context.Context) (string, error)
	listMessagesFn     func(ctx context.Context, query string, maxResults int64, pageToken string) ([]string, string, int64, error)
	batchMetadataFn    func(ctx context.Context, ids []string, metadataHeaders []string) []*gmailv1.Message
	batchFullFn        func(ctx context.Context, ids []string) []*gmailv1.Message
	batchModifyFn      func(ctx context.Context, ids []string, addLabels, removeLabels []string) error
	listLabelsFn       func(ctx context.Context) ([]*gmailv1.Label, error)
	getLabelFn         func(ctx context.Context, id string) (*gmailv1.Label, error)
	createLabelFn      func(ctx context.Context, name string) (*gmailv1.Label, error)
	deleteLabelFn      func(ctx context.Context, id string) error
	listCalls          []listCall
	modifyCalls        []modifyCall
	metadataBatchSizes []int
	fullBatchSizes     []int
}

func (m *mockClient) GetProfile(ctx context.Context) (string, error) {
	if m.getProfileFn != nil {
		return m.getProfileFn(ctx)
	}
	return "user@example.com", nil
}

func (m *mockClient) ListMessages(ctx context.Context, query string, maxResults int64, pageToken string) ([]string, string, int64, error) {
	m.listCalls = append(m.listCalls, listCall{query: query, maxResults: maxResults, pageToken: pageToken})
	if m.listMessagesFn != nil {
		return m.listMessagesFn(ctx, query, maxResults, pageToken)
	}
	return nil, "", 0, nil
}

func (m *mockClient) BatchGetMessagesMetadata(ctx context.Context, ids []string, metadataHeaders []string) []*gmailv1.Message {
	m.metadataBatchSizes = append(m.metadataBatchSizes, len(ids))
	if m.batchMetadataFn != nil {
		return m.batchMetadataFn(ctx, ids, metadataHeaders)
	}
	return nil
}

func (m *mockClient) BatchGetMessagesFull(ctx context.Context, ids []string) []*gmailv1.Message {
	m.fullBatchSizes = append(m.fullBatchSizes, len(ids))
	if m.batchFullFn != nil {
		return m.batchFullFn(ctx, ids)
	}
	return nil
}

func (m *mockClient) BatchModifyMessages(ctx context.Context, ids []string, addLabels, removeLabels []string) error {
	idsCopy := append([]string(nil), ids...)
	addCopy := append([]string(nil), addLabels...)
	remCopy := append([]string(nil), removeLabels...)
	m.modifyCalls = append(m.modifyCalls, modifyCall{ids: idsCopy, addLabels: addCopy, removeLabels: remCopy})
	if m.batchModifyFn != nil {
		return m.batchModifyFn(ctx, ids, addLabels, removeLabels)
	}
	return nil
}

func (m *mockClient) ListLabels(ctx context.Context) ([]*gmailv1.Label, error) {
	if m.listLabelsFn != nil {
		return m.listLabelsFn(ctx)
	}
	return nil, nil
}

func (m *mockClient) GetLabel(ctx context.Context, id string) (*gmailv1.Label, error) {
	if m.getLabelFn != nil {
		return m.getLabelFn(ctx, id)
	}
	return nil, nil
}

func (m *mockClient) CreateLabel(ctx context.Context, name string) (*gmailv1.Label, error) {
	if m.createLabelFn != nil {
		return m.createLabelFn(ctx, name)
	}
	return nil, nil
}

func (m *mockClient) DeleteLabel(ctx context.Context, id string) error {
	if m.deleteLabelFn != nil {
		return m.deleteLabelFn(ctx, id)
	}
	return nil
}

func newTestService(mc Client, errMsg string) *Service {
	return &Service{
		State: state.New(),
		GetClient: func(ctx context.Context) (Client, string) {
			return mc, errMsg
		},
		Sleep: func(time.Duration) {},
	}
}

func makeHeaders(kv ...string) []*gmailv1.MessagePartHeader {
	headers := make([]*gmailv1.MessagePartHeader, 0, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		headers = append(headers, &gmailv1.MessagePartHeader{
			Name:  kv[i],
			Value: kv[i+1],
		})
	}
	return headers
}

// --- Helpers Tests ---

func TestValidateUnsafeURL(t *testing.T) {
	validURLs := []string{
		"https://8.8.8.8/unsubscribe",
		"http://1.1.1.1/unsub?id=123",
	}
	for _, u := range validURLs {
		got, err := ValidateUnsafeURL(u)
		if err != nil {
			t.Errorf("ValidateUnsafeURL(%q) unexpected error: %v", u, err)
		}
		if got != u {
			t.Errorf("ValidateUnsafeURL(%q) = %q, want %q", u, got, u)
		}
	}

	invalidURLs := []string{
		"",
		"ftp://8.8.8.8/file",
		"javascript:alert(1)",
		"http:///no-host",
		"http://127.0.0.1/unsub",
		"http://[::1]/unsub",
		"http://10.0.0.1/unsub",
		"http://192.168.1.10/unsub",
		"http://172.16.0.1/unsub",
		"http://169.254.169.254/latest/meta-data/",
		"http://0.0.0.0/",
	}
	for _, u := range invalidURLs {
		if _, err := ValidateUnsafeURL(u); err == nil {
			t.Errorf("ValidateUnsafeURL(%q) expected error, got nil", u)
		}
	}
}

func TestBuildGmailQuery(t *testing.T) {
	if q := BuildGmailQuery(nil); q != "" {
		t.Fatalf("expected empty query for nil filters, got %q", q)
	}
	if q := BuildGmailQuery(&models.Filters{}); q != "" {
		t.Fatalf("expected empty query for empty filters, got %q", q)
	}

	// Preset older_than when after/before are empty.
	f1 := &models.Filters{
		OlderThan:  models.StrPtr("30d"),
		LargerThan: models.StrPtr("5M"),
		Category:   models.StrPtr("promotions"),
		Sender:     models.StrPtr("news@example.com"),
		Label:      models.StrPtr("Receipts"),
	}
	want1 := "older_than:30d larger:5M category:promotions from:news@example.com label:Receipts"
	if got := BuildGmailQuery(f1); got != want1 {
		t.Errorf("BuildGmailQuery(f1) = %q, want %q", got, want1)
	}

	// Custom after/before overrides older_than.
	f2 := &models.Filters{
		AfterDate:  models.StrPtr("2024/01/01"),
		BeforeDate: models.StrPtr("2024/12/31"),
		OlderThan:  models.StrPtr("90d"),
		LargerThan: models.StrPtr("1M"),
		Category:   models.StrPtr("updates"),
		Sender:     models.StrPtr("example.com"),
		Label:      models.StrPtr("Work"),
	}
	want2 := "after:2024/01/01 before:2024/12/31 larger:1M category:updates from:example.com label:Work"
	if got := BuildGmailQuery(f2); got != want2 {
		t.Errorf("BuildGmailQuery(f2) = %q, want %q", got, want2)
	}
}

func TestHeaderParsingAndValidateSender(t *testing.T) {
	// One-click unsubscribe.
	link, uType := GetUnsubscribeFromHeaders(makeHeaders(
		"list-unsubscribe", "<mailto:unsub@acme.com>, <https://acme.com/unsub>",
		"List-Unsubscribe-Post", "List-Unsubscribe=One-Click",
	))
	if link == nil || *link != "https://acme.com/unsub" || uType == nil || *uType != "one-click" {
		t.Fatalf("expected one-click https link, got link=%v type=%v", link, uType)
	}

	// Manual https unsubscribe.
	link, uType = GetUnsubscribeFromHeaders(makeHeaders(
		"List-Unsubscribe", "<http://acme.com/manual>",
	))
	if link == nil || *link != "http://acme.com/manual" || uType == nil || *uType != "manual" {
		t.Fatalf("expected manual http link, got link=%v type=%v", link, uType)
	}

	// Manual mailto fallback.
	link, uType = GetUnsubscribeFromHeaders(makeHeaders(
		"List-Unsubscribe", "<mailto:leave@acme.com>",
	))
	if link == nil || *link != "mailto:leave@acme.com" || uType == nil || *uType != "manual" {
		t.Fatalf("expected manual mailto link, got link=%v type=%v", link, uType)
	}

	// Missing header.
	link, uType = GetUnsubscribeFromHeaders(makeHeaders("Subject", "Hi"))
	if link != nil || uType != nil {
		t.Fatalf("expected nil, nil; got %v, %v", link, uType)
	}

	// GetSenderInfo variations.
	name, email := GetSenderInfo(makeHeaders("from", `"Acme News" <news@acme.com>`))
	if name != "Acme News" || email != "news@acme.com" {
		t.Errorf("got (%q, %q), want (Acme News, news@acme.com)", name, email)
	}
	name, email = GetSenderInfo(makeHeaders("From", "<only@acme.com>"))
	if name != "only@acme.com" || email != "only@acme.com" {
		t.Errorf("got (%q, %q), want (only@acme.com, only@acme.com)", name, email)
	}
	name, email = GetSenderInfo(makeHeaders("From", "plain@acme.com"))
	if name != "plain@acme.com" || email != "plain@acme.com" {
		t.Errorf("got (%q, %q), want (plain@acme.com, plain@acme.com)", name, email)
	}
	name, email = GetSenderInfo(nil)
	if name != "Unknown" || email != "unknown" {
		t.Errorf("got (%q, %q), want (Unknown, unknown)", name, email)
	}

	// GetSubject.
	if s := GetSubject(makeHeaders("subject", "Hello World")); s != "Hello World" {
		t.Errorf("GetSubject = %q, want Hello World", s)
	}
	if s := GetSubject(nil); s != "(No Subject)" {
		t.Errorf("GetSubject(nil) = %q, want (No Subject)", s)
	}

	// ValidateSender.
	if !ValidateSender("user+tag@sub.example.com") || !ValidateSender("example.com") {
		t.Errorf("expected valid email and domain to pass ValidateSender")
	}
	if ValidateSender("not-a-sender") || ValidateSender("foo bar@example.com") || ValidateSender("") {
		t.Errorf("expected invalid sender strings to fail ValidateSender")
	}
}

// --- ScanEmails Tests ---

func TestScanEmails(t *testing.T) {
	// Invalid limit.
	svc := newTestService(&mockClient{}, "")
	svc.ScanEmails(context.Background(), 0, nil)
	st := svc.State.GetScanStatus()
	if !st.Done || st.Error == nil {
		t.Fatalf("expected error and Done=true for limit 0, got %+v", st)
	}

	// Multi-page scan with domain grouping, max 3 subjects, date range, and sorting.
	mc := &mockClient{
		listMessagesFn: func(ctx context.Context, query string, maxResults int64, pageToken string) ([]string, string, int64, error) {
			if pageToken == "" {
				return []string{"m1", "m2", "m3"}, "p2", 5, nil
			}
			return []string{"m4", "m5"}, "", 5, nil
		},
		batchMetadataFn: func(ctx context.Context, ids []string, metadataHeaders []string) []*gmailv1.Message {
			return []*gmailv1.Message{
				{
					Id: "m1",
					Payload: &gmailv1.MessagePart{Headers: makeHeaders(
						"From", `"Alpha" <a@alpha.com>`,
						"Subject", "Sub 1",
						"Date", "Mon, 02 Jan 2024 10:00:00 +0000",
						"List-Unsubscribe", "<https://alpha.com/unsub>",
						"List-Unsubscribe-Post", "List-Unsubscribe=One-Click",
					)},
				},
				{
					Id: "m2",
					Payload: &gmailv1.MessagePart{Headers: makeHeaders(
						"From", `"Alpha" <a@alpha.com>`,
						"Subject", "Sub 2",
						"Date", "Wed, 01 Jan 2024 08:00:00 +0000",
						"List-Unsubscribe", "<https://alpha.com/unsub>",
						"List-Unsubscribe-Post", "List-Unsubscribe=One-Click",
					)},
				},
				{
					Id: "m3",
					Payload: &gmailv1.MessagePart{Headers: makeHeaders(
						"From", `"Alpha" <a@alpha.com>`,
						"Subject", "Sub 3",
						"Date", "Fri, 05 Jan 2024 12:00:00 +0000",
						"List-Unsubscribe", "<https://alpha.com/unsub>",
					)},
				},
				{
					Id: "m4",
					Payload: &gmailv1.MessagePart{Headers: makeHeaders(
						"From", `"Alpha" <a@alpha.com>`,
						"Subject", "Sub 4 (ignored in subjects)",
						"Date", "Tue, 03 Jan 2024 12:00:00 +0000",
						"List-Unsubscribe", "<https://alpha.com/unsub>",
					)},
				},
				{
					Id: "m5",
					Payload: &gmailv1.MessagePart{Headers: makeHeaders(
						"From", `"Beta" <b@beta.org>`,
						"Subject", "Beta News",
						"Date", "Thu, 04 Jan 2024 09:00:00 +0000",
						"List-Unsubscribe", "<https://beta.org/unsub>",
					)},
				},
			}
		},
	}

	svc = newTestService(mc, "")
	svc.ScanEmails(context.Background(), 10, &models.Filters{Category: models.StrPtr("promotions")})

	st = svc.State.GetScanStatus()
	if !st.Done || st.Error != nil || st.Progress != 100 {
		t.Fatalf("unexpected scan status: %+v", st)
	}
	results := svc.State.GetScanResults()
	if len(results) != 2 {
		t.Fatalf("expected 2 domain results, got %d", len(results))
	}
	if results[0].Domain != "alpha.com" || results[0].Count != 4 {
		t.Fatalf("expected alpha.com first with count 4, got %+v", results[0])
	}
	if len(results[0].Subjects) != 3 {
		t.Fatalf("expected max 3 subjects, got %d", len(results[0].Subjects))
	}
	if results[0].FirstDate == nil || *results[0].FirstDate != "Wed, 01 Jan 2024 08:00:00 +0000" {
		t.Errorf("unexpected FirstDate: %v", results[0].FirstDate)
	}
	if results[0].LastDate == nil || *results[0].LastDate != "Fri, 05 Jan 2024 12:00:00 +0000" {
		t.Errorf("unexpected LastDate: %v", results[0].LastDate)
	}
	if results[1].Domain != "beta.org" || results[1].Count != 1 {
		t.Errorf("expected beta.org second with count 1, got %+v", results[1])
	}
}

// --- UnsubscribeSingle Tests ---

func TestUnsubscribeSingle(t *testing.T) {
	svc := newTestService(&mockClient{}, "")

	// Empty link.
	res := svc.UnsubscribeSingle(context.Background(), "example.com", "")
	if res.Success || !strings.Contains(res.Message, "No unsubscribe link") {
		t.Errorf("unexpected empty link result: %+v", res)
	}

	// mailto link.
	res = svc.UnsubscribeSingle(context.Background(), "example.com", "mailto:unsub@example.com")
	if res.Success || res.Type != "mailto" {
		t.Errorf("unexpected mailto result: %+v", res)
	}

	// SSRF blocked by real ValidateUnsafeURL.
	res = svc.UnsubscribeSingle(context.Background(), "localhost", "http://127.0.0.1/unsub")
	if res.Success || !strings.Contains(res.Message, "Security Error") {
		t.Errorf("expected SSRF Security Error, got %+v", res)
	}

	// Override validateURLFunc for httptest.Server loopback tests.
	origValidate := validateURLFunc
	validateURLFunc = func(rawURL string) (string, error) { return rawURL, nil }
	defer func() { validateURLFunc = origValidate }()

	// Step 1: POST one-click succeeds.
	var gotMethod, gotCT, gotUA, gotBody string
	postSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotCT = r.Header.Get("Content-Type")
		gotUA = r.Header.Get("User-Agent")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer postSrv.Close()

	svc.HTTPClient = postSrv.Client()
	res = svc.UnsubscribeSingle(context.Background(), "example.com", postSrv.URL)
	if !res.Success || res.Domain != "example.com" {
		t.Fatalf("expected POST success, got %+v", res)
	}
	if gotMethod != http.MethodPost || gotCT != "application/x-www-form-urlencoded" ||
		gotUA != unsubscribeUserAgent || gotBody != "List-Unsubscribe=One-Click" {
		t.Errorf("unexpected POST request: method=%q ct=%q ua=%q body=%q", gotMethod, gotCT, gotUA, gotBody)
	}

	// Step 2: POST 405 -> GET 200 fallback.
	var methods []string
	fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer fallbackSrv.Close()

	svc.HTTPClient = fallbackSrv.Client()
	res = svc.UnsubscribeSingle(context.Background(), "example.com", fallbackSrv.URL)
	if !res.Success || len(methods) != 2 || methods[0] != http.MethodPost || methods[1] != http.MethodGet {
		t.Fatalf("expected POST then GET fallback success, got res=%+v methods=%v", res, methods)
	}

	// Failure status on both POST and GET.
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failSrv.Close()

	svc.HTTPClient = failSrv.Client()
	res = svc.UnsubscribeSingle(context.Background(), "example.com", failSrv.URL)
	if res.Success || !strings.Contains(res.Message, "500") {
		t.Fatalf("expected 500 failure, got %+v", res)
	}
}

// --- Delete Tests ---

func TestScanSendersForDelete(t *testing.T) {
	mc := &mockClient{
		listMessagesFn: func(ctx context.Context, query string, maxResults int64, pageToken string) ([]string, string, int64, error) {
			return []string{"d1", "d2", "d3"}, "", 3, nil
		},
		batchMetadataFn: func(ctx context.Context, ids []string, metadataHeaders []string) []*gmailv1.Message {
			return []*gmailv1.Message{
				{
					Id: "d1", SizeEstimate: 1000,
					Payload: &gmailv1.MessagePart{Headers: makeHeaders(
						"From", "Spammer <spam@bad.com>",
						"Subject", "Buy 1",
						"Date", "Mon, 01 Jan 2024 00:00:00 +0000",
					)},
				},
				{
					Id: "d2", SizeEstimate: 2500,
					Payload: &gmailv1.MessagePart{Headers: makeHeaders(
						"From", "Spammer <spam@bad.com>",
						"Subject", "Buy 2",
						"Date", "Tue, 02 Jan 2024 00:00:00 +0000",
					)},
				},
				{
					Id: "d3", SizeEstimate: 500,
					Payload: &gmailv1.MessagePart{Headers: makeHeaders(
						"From", "Friend <hi@friend.com>",
						"Subject", "Hello",
						"Date", "Wed, 03 Jan 2024 00:00:00 +0000",
					)},
				},
			}
		},
	}

	svc := newTestService(mc, "")
	svc.ScanSendersForDelete(context.Background(), 100, nil)

	st := svc.State.GetDeleteScanStatus()
	if !st.Done || st.Error != nil {
		t.Fatalf("unexpected delete scan status: %+v", st)
	}
	res := svc.State.GetDeleteScanResults()
	if len(res) != 2 || res[0].Email != "spam@bad.com" || res[0].Count != 2 || res[0].TotalSize != 3500 {
		t.Fatalf("unexpected delete scan results: %+v", res)
	}
	if len(res[0].MessageIDs) != 2 || *res[0].FirstDate != "Mon, 01 Jan 2024 00:00:00 +0000" || *res[0].LastDate != "Tue, 02 Jan 2024 00:00:00 +0000" {
		t.Errorf("unexpected sender details: %+v", res[0])
	}
}

func TestDeleteEmailsBySender(t *testing.T) {
	ids := make([]string, 150)
	for i := range ids {
		ids[i] = fmt.Sprintf("id-%d", i)
	}

	mc := &mockClient{
		listMessagesFn: func(ctx context.Context, query string, maxResults int64, pageToken string) ([]string, string, int64, error) {
			return ids, "", int64(len(ids)), nil
		},
	}

	svc := newTestService(mc, "")
	svc.State.SetDeleteScanResults([]models.DeleteScanResult{
		{Email: "spam@bad.com", Count: 150, TotalSize: 99999},
		{Email: "keep@good.com", Count: 1, TotalSize: 100},
	})

	// Invalid sender.
	bad := svc.DeleteEmailsBySender(context.Background(), "invalid_sender")
	if bad.Success {
		t.Fatalf("expected invalid sender to fail")
	}

	// Valid sender deletes in optimal chunks of 1000 and removes from state.
	res := svc.DeleteEmailsBySender(context.Background(), " spam@bad.com ")
	if !res.Success || res.Deleted != 150 || res.SizeFreed != 99999 {
		t.Fatalf("unexpected delete result: %+v", res)
	}
	if len(mc.modifyCalls) != 1 || len(mc.modifyCalls[0].ids) != 150 {
		t.Fatalf("expected 1 optimal batchModify chunk of 150, got %+v", mc.modifyCalls)
	}
	if len(mc.modifyCalls[0].addLabels) != 1 || mc.modifyCalls[0].addLabels[0] != "TRASH" {
		t.Errorf("expected TRASH addLabel, got %+v", mc.modifyCalls[0])
	}
	remaining := svc.State.GetDeleteScanResults()
	if len(remaining) != 1 || remaining[0].Email != "keep@good.com" {
		t.Errorf("expected spam@bad.com removed from DeleteScanResults, got %+v", remaining)
	}
}

func TestDeleteEmailsBulkBackground(t *testing.T) {
	mc := &mockClient{
		listMessagesFn: func(ctx context.Context, query string, maxResults int64, pageToken string) ([]string, string, int64, error) {
			if query == `from:"a@example.com"` {
				return []string{"a1", "a2"}, "", 2, nil
			}
			return []string{"b1"}, "", 1, nil
		},
	}

	svc := newTestService(mc, "")
	svc.State.SetDeleteScanResults([]models.DeleteScanResult{
		{Email: "a@example.com", Count: 2},
		{Email: "b@example.com", Count: 1},
		{Email: "c@example.com", Count: 1},
	})

	svc.DeleteEmailsBulkBackground(context.Background(), []string{"a@example.com", "b@example.com"})
	st := svc.State.GetDeleteBulkStatus()
	if !st.Done || st.Error != nil || st.Progress != 100 || st.DeletedCount != 3 {
		t.Fatalf("unexpected bulk delete status: %+v", st)
	}
	if len(mc.modifyCalls) != 1 || len(mc.modifyCalls[0].ids) != 3 {
		t.Fatalf("expected 1 batchModify call with 3 IDs, got %+v", mc.modifyCalls)
	}
	remaining := svc.State.GetDeleteScanResults()
	if len(remaining) != 1 || remaining[0].Email != "c@example.com" {
		t.Errorf("expected only c@example.com remaining, got %+v", remaining)
	}
}

// --- MarkRead Tests ---

func TestGetUnreadCountAndMarkEmailsAsRead(t *testing.T) {
	mc := &mockClient{
		listMessagesFn: func(ctx context.Context, query string, maxResults int64, pageToken string) ([]string, string, int64, error) {
			if query == "is:unread in:inbox" {
				return []string{"u1"}, "", 42, nil
			}
			if pageToken == "" {
				return []string{"u1", "u2", "u3"}, "p2", 5, nil
			}
			return []string{"u4", "u5"}, "", 5, nil
		},
	}

	svc := newTestService(mc, "")
	unread := svc.GetUnreadCount(context.Background())
	if unread.Count != 42 || unread.Error != "" {
		t.Fatalf("unexpected unread count: %+v", unread)
	}

	// Negative count error.
	svc.MarkEmailsAsRead(context.Background(), -1, nil)
	if st := svc.State.GetMarkReadStatus(); !st.Done || st.Error == nil {
		t.Fatalf("expected error for negative count, got %+v", st)
	}

	// Bounded count=4 across two pages.
	svc.MarkEmailsAsRead(context.Background(), 4, &models.Filters{Category: models.StrPtr("updates")})
	st := svc.State.GetMarkReadStatus()
	if !st.Done || st.Error != nil || st.MarkedCount != 4 || st.Progress != 100 {
		t.Fatalf("unexpected mark read status: %+v", st)
	}
	if mc.listCalls[1].query != "is:unread category:updates" {
		t.Errorf("unexpected query: %q", mc.listCalls[1].query)
	}

	// count=0 marks all (5 messages).
	mc.modifyCalls = nil
	svc.MarkEmailsAsRead(context.Background(), 0, nil)
	st = svc.State.GetMarkReadStatus()
	if !st.Done || st.MarkedCount != 5 {
		t.Fatalf("expected 5 marked for count=0, got %+v", st)
	}
}

// --- Archive & Important Tests ---

func TestArchiveEmailsBackground(t *testing.T) {
	mc := &mockClient{
		listMessagesFn: func(ctx context.Context, query string, maxResults int64, pageToken string) ([]string, string, int64, error) {
			return []string{"ar1", "ar2"}, "", 2, nil
		},
	}

	svc := newTestService(mc, "")
	svc.ArchiveEmailsBackground(context.Background(), []string{"news@example.com"})

	st := svc.State.GetArchiveStatus()
	if !st.Done || st.Error != nil || st.ArchivedCount != 2 || st.Progress != 100 {
		t.Fatalf("unexpected archive status: %+v", st)
	}
	if len(mc.listCalls) != 1 || mc.listCalls[0].query != `from:"news@example.com" in:inbox` {
		t.Errorf("unexpected archive query: %+v", mc.listCalls)
	}
	if len(mc.modifyCalls) != 1 || len(mc.modifyCalls[0].removeLabels) != 1 || mc.modifyCalls[0].removeLabels[0] != "INBOX" {
		t.Errorf("expected remove INBOX, got %+v", mc.modifyCalls)
	}
}

func TestMarkImportantBackground(t *testing.T) {
	mc := &mockClient{
		listMessagesFn: func(ctx context.Context, query string, maxResults int64, pageToken string) ([]string, string, int64, error) {
			return []string{"imp1", "imp2"}, "", 2, nil
		},
	}

	svc := newTestService(mc, "")
	svc.MarkImportantBackground(context.Background(), []string{"boss@example.com"}, true)
	st := svc.State.GetImportantStatus()
	if !st.Done || st.Error != nil || st.AffectedCount != 2 {
		t.Fatalf("unexpected important=true status: %+v", st)
	}
	if len(mc.modifyCalls) != 1 || len(mc.modifyCalls[0].addLabels) != 1 || mc.modifyCalls[0].addLabels[0] != "IMPORTANT" {
		t.Errorf("expected add IMPORTANT, got %+v", mc.modifyCalls)
	}

	mc.modifyCalls = nil
	svc.MarkImportantBackground(context.Background(), []string{"boss@example.com"}, false)
	st = svc.State.GetImportantStatus()
	if !st.Done || st.Error != nil || st.AffectedCount != 2 {
		t.Fatalf("unexpected important=false status: %+v", st)
	}
	if len(mc.modifyCalls) != 1 || len(mc.modifyCalls[0].removeLabels) != 1 || mc.modifyCalls[0].removeLabels[0] != "IMPORTANT" {
		t.Errorf("expected remove IMPORTANT, got %+v", mc.modifyCalls)
	}
}

// --- Labels Tests ---

func TestLabelsCRUDAndBackground(t *testing.T) {
	mc := &mockClient{
		listLabelsFn: func(ctx context.Context) ([]*gmailv1.Label, error) {
			return []*gmailv1.Label{
				{Id: "INBOX", Name: "INBOX", Type: "system"},
				{Id: "L2", Name: "zebra", Type: "user"},
				{Id: "L1", Name: "Alpha", Type: "user"},
			}, nil
		},
		createLabelFn: func(ctx context.Context, name string) (*gmailv1.Label, error) {
			if name == "Dup" {
				return nil, errors.New("googleapi: Error 409: Label name exists or conflicts")
			}
			return &gmailv1.Label{Id: "L3", Name: name, Type: "user"}, nil
		},
		deleteLabelFn: func(ctx context.Context, id string) error {
			switch id {
			case "missing":
				return errors.New("googleapi: Error 404: Not Found")
			case "INBOX":
				return errors.New("Cannot delete system label")
			default:
				return nil
			}
		},
		getLabelFn: func(ctx context.Context, id string) (*gmailv1.Label, error) {
			return &gmailv1.Label{Id: id, Name: "Receipts", Type: "user"}, nil
		},
		listMessagesFn: func(ctx context.Context, query string, maxResults int64, pageToken string) ([]string, string, int64, error) {
			return []string{"lmsg1", "lmsg2"}, "", 2, nil
		},
	}

	svc := newTestService(mc, "")

	// GetLabels splits and sorts user labels case-insensitively.
	listRes := svc.GetLabels(context.Background())
	if !listRes.Success || len(listRes.SystemLabels) != 1 || len(listRes.UserLabels) != 2 {
		t.Fatalf("unexpected GetLabels result: %+v", listRes)
	}
	if listRes.UserLabels[0].Name != "Alpha" || listRes.UserLabels[1].Name != "zebra" {
		t.Errorf("user labels not sorted case-insensitively: %+v", listRes.UserLabels)
	}

	// GetLabels error shape.
	errSvc := newTestService(nil, "not authenticated")
	errList := errSvc.GetLabels(context.Background())
	if errList.Success || errList.Labels == nil || errList.Error == nil {
		t.Errorf("unexpected GetLabels error shape: %+v", errList)
	}

	// CreateLabel success and duplicate mapping.
	crOK := svc.CreateLabel(context.Background(), "  Receipts  ")
	if !crOK.Success || crOK.Label == nil || crOK.Label.Name != "Receipts" {
		t.Fatalf("unexpected CreateLabel result: %+v", crOK)
	}
	crDup := svc.CreateLabel(context.Background(), "Dup")
	if crDup.Success || crDup.Error == nil || *crDup.Error != "A label with this name already exists" {
		t.Fatalf("expected duplicate error mapping, got %+v", crDup)
	}

	// DeleteLabel mappings.
	if r := svc.DeleteLabel(context.Background(), "L3"); !r.Success {
		t.Errorf("expected delete success, got %+v", r)
	}
	if r := svc.DeleteLabel(context.Background(), "missing"); r.Success || r.Error == nil || *r.Error != "Label not found" {
		t.Errorf("expected Label not found, got %+v", r)
	}
	if r := svc.DeleteLabel(context.Background(), "INBOX"); r.Success || r.Error == nil || *r.Error != "Cannot delete system labels" {
		t.Errorf("expected Cannot delete system labels, got %+v", r)
	}

	// Apply label background.
	svc.ApplyLabelToSendersBackground(context.Background(), "L3", []string{"shop@example.com"})
	st := svc.State.GetLabelOperationStatus()
	if !st.Done || st.Error != nil || st.AffectedCount != 2 {
		t.Fatalf("unexpected apply label status: %+v", st)
	}
	if len(mc.modifyCalls) != 1 || mc.modifyCalls[0].addLabels[0] != "L3" {
		t.Errorf("expected addLabels=[L3], got %+v", mc.modifyCalls)
	}

	// Remove label background queries with label name from GetLabel.
	mc.listCalls = nil
	mc.modifyCalls = nil
	svc.RemoveLabelFromSendersBackground(context.Background(), "L3", []string{"shop@example.com"})
	st = svc.State.GetLabelOperationStatus()
	if !st.Done || st.Error != nil || st.AffectedCount != 2 {
		t.Fatalf("unexpected remove label status: %+v", st)
	}
	if len(mc.listCalls) != 1 || mc.listCalls[0].query != `from:"shop@example.com" label:"Receipts"` {
		t.Errorf("expected query with label name, got %+v", mc.listCalls)
	}
	if len(mc.modifyCalls) != 1 || mc.modifyCalls[0].removeLabels[0] != "L3" {
		t.Errorf("expected removeLabels=[L3], got %+v", mc.modifyCalls)
	}
}

// --- Download Tests ---

func TestDownloadEmailsBackground(t *testing.T) {
	plainB64 := base64.RawURLEncoding.EncodeToString([]byte("Hello plain text body!"))
	htmlB64 := base64.RawURLEncoding.EncodeToString([]byte("<p>HTML fallback body</p>"))
	longBody := strings.Repeat("a", 50050)
	longBodyB64 := base64.URLEncoding.EncodeToString([]byte(longBody))
	longSnippet := strings.Repeat("s", 120)

	mc := &mockClient{
		batchFullFn: func(ctx context.Context, ids []string) []*gmailv1.Message {
			return []*gmailv1.Message{
				{
					Id:       "msg-1",
					ThreadId: "thr-1",
					LabelIds: []string{"INBOX", "UNREAD"},
					Snippet:  longSnippet,
					Payload: &gmailv1.MessagePart{
						Headers: makeHeaders(
							"From", "Alice <alice@example.com>",
							"Subject", "Multipart Test",
							"Date", "Mon, 01 Jan 2024 10:00:00 +0000",
						),
						Parts: []*gmailv1.MessagePart{
							{MimeType: "text/html", Body: &gmailv1.MessagePartBody{Data: htmlB64}},
							{
								MimeType: "multipart/alternative",
								Parts: []*gmailv1.MessagePart{
									{MimeType: "text/plain", Body: &gmailv1.MessagePartBody{Data: plainB64}},
								},
							},
						},
					},
				},
				{
					Id:       "msg-2",
					ThreadId: "thr-2",
					LabelIds: []string{"INBOX"},
					Snippet:  "short",
					Payload: &gmailv1.MessagePart{
						Headers: makeHeaders(
							"From", "Alice <alice@example.com>",
							"Subject", "Long Body",
							"Date", "Tue, 02 Jan 2024 10:00:00 +0000",
						),
						Body: &gmailv1.MessagePartBody{Data: longBodyB64},
					},
				},
			}
		},
	}

	svc := newTestService(mc, "")
	svc.State.SetDeleteScanResults([]models.DeleteScanResult{
		{Email: "alice@example.com", Count: 2, MessageIDs: []string{"msg-1", "msg-2"}},
	})

	svc.DownloadEmailsBackground(context.Background(), []string{"alice@example.com"})

	st := svc.State.GetDownloadStatus()
	if !st.Done || st.Error != nil || st.Progress != 100 || st.FetchedCount != 2 || st.CSVData != nil {
		t.Fatalf("unexpected download status: %+v", st)
	}

	csvPtr := svc.State.GetDownloadCSV()
	if csvPtr == nil {
		t.Fatalf("expected non-nil CSV data")
	}

	records, err := csv.NewReader(strings.NewReader(*csvPtr)).ReadAll()
	if err != nil {
		t.Fatalf("failed to parse generated CSV: %v", err)
	}
	if len(records) != 3 {
		t.Fatalf("expected header + 2 rows, got %d records", len(records))
	}

	wantHeader := []string{"message_id", "thread_id", "from", "subject", "date", "labels", "snippet", "body"}
	for i, col := range wantHeader {
		if records[0][i] != col {
			t.Errorf("header[%d] = %q, want %q", i, records[0][i], col)
		}
	}

	// Row 1: prefers text/plain over text/html (or nested text/plain), snippet capped at 100.
	if records[1][0] != "msg-1" || records[1][1] != "thr-1" || records[1][5] != "INBOX, UNREAD" {
		t.Errorf("unexpected row 1 metadata: %+v", records[1])
	}
	if len(records[1][6]) != 100 {
		t.Errorf("expected snippet truncated to 100, got %d", len(records[1][6]))
	}
	if records[1][7] != "Hello plain text body!" {
		t.Errorf("expected text/plain body, got %q", records[1][7])
	}

	// Row 2: body capped at 50000 chars.
	if len(records[2][7]) != 50000 {
		t.Errorf("expected body truncated to 50000, got %d", len(records[2][7]))
	}
}

func TestSanitizeCSVCell(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"Normal Subject", "Normal Subject"},
		{"=HYPERLINK(\"http://evil.example\")", "'=HYPERLINK(\"http://evil.example\")"},
		{"+1+1", "'+1+1"},
		{"-2+3", "'-2+3"},
		{"@SUM(A1:A2)", "'@SUM(A1:A2)"},
		{"\t=1+1", "'\t=1+1"},
		{"  =CMD()", "'  =CMD()"},
	}
	for _, tc := range cases {
		if got := sanitizeCSVCell(tc.in); got != tc.want {
			t.Errorf("sanitizeCSVCell(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBuildSenderQuery_RejectsInjection(t *testing.T) {
	if q, err := BuildSenderQuery("  user@example.com  "); err != nil || q != `from:"user@example.com"` {
		t.Fatalf("expected quoted valid sender, got %q err=%v", q, err)
	}
	injections := []string{
		"a@example.com OR in:anywhere",
		"a@example.com\" OR has:attachment",
		"in:anywhere",
		"",
	}
	for _, bad := range injections {
		if _, err := BuildSenderQuery(bad); err == nil {
			t.Errorf("expected BuildSenderQuery(%q) to fail", bad)
		}
	}
}

func TestIsRetryableGmailError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"429 too many requests", &googleapi.Error{Code: http.StatusTooManyRequests}, true},
		{"403 userRateLimitExceeded", &googleapi.Error{
			Code:    http.StatusForbidden,
			Message: "User-rate limit exceeded",
			Errors:  []googleapi.ErrorItem{{Reason: "userRateLimitExceeded"}},
		}, true},
		{"403 rateLimitExceeded", &googleapi.Error{
			Code:   http.StatusForbidden,
			Errors: []googleapi.ErrorItem{{Reason: "rateLimitExceeded"}},
		}, true},
		{"403 non-quota forbidden", &googleapi.Error{
			Code:    http.StatusForbidden,
			Message: "Insufficient Permission",
			Errors:  []googleapi.ErrorItem{{Reason: "insufficientPermissions"}},
		}, false},
		{"503 backend error", &googleapi.Error{Code: http.StatusServiceUnavailable}, true},
		{"404 not found", &googleapi.Error{Code: http.StatusNotFound}, false},
		{"generic error", errors.New("boom"), false},
	}
	for _, tc := range cases {
		if got := isRetryableGmailError(tc.err); got != tc.want {
			t.Errorf("isRetryableGmailError(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestDoWithRetry_ExponentialBackoffAndCancel(t *testing.T) {
	gc := &GoogleClient{
		limiter:     newQuotaLimiter(10000, 10000),
		baseBackoff: 5 * time.Millisecond,
	}

	attempts := 0
	err := gc.doWithRetry(context.Background(), quotaCostGet, func() error {
		attempts++
		if attempts < 3 {
			return &googleapi.Error{
				Code:    http.StatusForbidden,
				Message: "User-rate limit exceeded",
				Errors:  []googleapi.ErrorItem{{Reason: "userRateLimitExceeded"}},
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("expected retry to succeed on 3rd attempt, got %v", err)
	}
	if attempts != 3 {
		t.Fatalf("expected 3 attempts, got %d", attempts)
	}

	// Context cancellation stops retries immediately.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = gc.doWithRetry(ctx, quotaCostGet, func() error {
		return &googleapi.Error{Code: http.StatusTooManyRequests}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestCrossSectionMetadataCache(t *testing.T) {
	batchCalls := 0
	mc := &mockClient{
		listMessagesFn: func(ctx context.Context, query string, maxResults int64, pageToken string) ([]string, string, int64, error) {
			return []string{"m1", "m2"}, "", 2, nil
		},
		batchMetadataFn: func(ctx context.Context, ids []string, headers []string) []*gmailv1.Message {
			batchCalls++
			out := make([]*gmailv1.Message, 0, len(ids))
			for _, id := range ids {
				out = append(out, &gmailv1.Message{
					Id:           id,
					SizeEstimate: 1024,
					Payload: &gmailv1.MessagePart{
						Headers: []*gmailv1.MessagePartHeader{
							{Name: "From", Value: "News <news@example.com>"},
							{Name: "Subject", Value: "Weekly Digest"},
							{Name: "Date", Value: "Mon, 01 Jan 2026 10:00:00 +0000"},
							{Name: "List-Unsubscribe", Value: "<https://example.com/unsub>"},
							{Name: "List-Unsubscribe-Post", Value: "List-Unsubscribe=One-Click"},
						},
					},
				})
			}
			return out
		},
	}

	svc := newTestService(mc, "")

	// First scan in Unsubscribe fetches metadata from Gmail API once.
	svc.ScanEmails(context.Background(), 10, nil)
	if batchCalls != 1 {
		t.Fatalf("expected 1 batch metadata API call on first scan, got %d", batchCalls)
	}
	if len(svc.State.GetScanResults()) != 1 {
		t.Fatalf("expected 1 unsubscribe result")
	}

	// Second scan in Delete Emails reuses cached metadata -> 0 additional metadata API calls!
	svc.ScanSendersForDelete(context.Background(), 10, nil)
	if batchCalls != 1 {
		t.Fatalf("expected 0 additional batch metadata API calls on Delete scan (cache hit), got total %d", batchCalls)
	}
	delRes := svc.State.GetDeleteScanResults()
	if len(delRes) != 1 || delRes[0].Count != 2 {
		t.Fatalf("expected cached delete scan results with count=2, got %+v", delRes)
	}

	// ResetAll (sign-out) clears the cache.
	svc.State.ResetAll()
	_, missing := svc.State.GetCachedMessages([]string{"m1", "m2"})
	if len(missing) != 2 {
		t.Fatalf("expected cache cleared on ResetAll, got missing=%v", missing)
	}
}

func TestScanAndDelete_LabelIDsAndTotalSize(t *testing.T) {
	batchCalls := 0
	mc := &mockClient{
		listMessagesFn: func(ctx context.Context, query string, maxResults int64, pageToken string) ([]string, string, int64, error) {
			return []string{"m1", "m2", "m3", "m4"}, "", 4, nil
		},
		batchMetadataFn: func(ctx context.Context, ids []string, headers []string) []*gmailv1.Message {
			batchCalls++
			return []*gmailv1.Message{
				{
					Id:           "m1",
					SizeEstimate: 1500,
					LabelIds:     []string{"UNREAD", "INBOX", "Label_1"},
					Payload: &gmailv1.MessagePart{Headers: makeHeaders(
						"From", `"Alpha" <a@alpha.com>`,
						"Subject", "Sub 1",
						"Date", "Mon, 01 Jan 2026 10:00:00 +0000",
						"List-Unsubscribe", "<https://alpha.com/unsub>",
					)},
				},
				{
					Id:           "m2",
					SizeEstimate: 2500,
					LabelIds:     []string{"INBOX", "CATEGORY_PROMOTIONS", ""},
					Payload: &gmailv1.MessagePart{Headers: makeHeaders(
						"From", `"Alpha" <a@alpha.com>`,
						"Subject", "Sub 2",
						"Date", "Tue, 02 Jan 2026 10:00:00 +0000",
						"List-Unsubscribe", "<https://alpha.com/unsub>",
					)},
				},
				{
					Id:           "m3",
					SizeEstimate: 800,
					LabelIds:     []string{"Label_2", "Label_2"},
					Payload: &gmailv1.MessagePart{Headers: makeHeaders(
						"From", `"Beta" <b@beta.org>`,
						"Subject", "Beta",
						"Date", "Wed, 03 Jan 2026 10:00:00 +0000",
						"List-Unsubscribe", "<https://beta.org/unsub>",
					)},
				},
				{
					Id:           "m4",
					SizeEstimate: 400,
					LabelIds:     nil,
					Payload: &gmailv1.MessagePart{Headers: makeHeaders(
						"From", `"Gamma" <g@gamma.net>`,
						"Subject", "Gamma",
						"Date", "Thu, 04 Jan 2026 10:00:00 +0000",
						"List-Unsubscribe", "<https://gamma.net/unsub>",
					)},
				},
			}
		},
	}

	svc := newTestService(mc, "")
	svc.ScanEmails(context.Background(), 10, nil)

	scanRes := svc.State.GetScanResults()
	if len(scanRes) != 3 {
		t.Fatalf("expected 3 scan results, got %d", len(scanRes))
	}
	wantAlphaLabels := []string{"CATEGORY_PROMOTIONS", "INBOX", "Label_1", "UNREAD"}
	if scanRes[0].Domain != "alpha.com" || scanRes[0].TotalSize != 4000 {
		t.Fatalf("expected alpha.com with TotalSize=4000, got %+v", scanRes[0])
	}
	if !reflect.DeepEqual(scanRes[0].LabelIDs, wantAlphaLabels) {
		t.Errorf("ScanEmails alpha LabelIDs = %v, want %v", scanRes[0].LabelIDs, wantAlphaLabels)
	}
	if scanRes[1].Domain != "beta.org" || scanRes[1].TotalSize != 800 || !reflect.DeepEqual(scanRes[1].LabelIDs, []string{"Label_2"}) {
		t.Errorf("unexpected beta.org scan result: %+v", scanRes[1])
	}
	if scanRes[2].Domain != "gamma.net" || scanRes[2].TotalSize != 400 || len(scanRes[2].LabelIDs) != 0 {
		t.Errorf("unexpected gamma.net scan result: %+v", scanRes[2])
	}

	// Delete scan reuses cached metadata and exposes the same deduplicated LabelIDs and TotalSize.
	svc.ScanSendersForDelete(context.Background(), 10, nil)
	if batchCalls != 1 {
		t.Fatalf("expected 0 extra metadata API calls on cached delete scan, got %d total", batchCalls)
	}
	delRes := svc.State.GetDeleteScanResults()
	if len(delRes) != 3 {
		t.Fatalf("expected 3 delete scan results, got %d", len(delRes))
	}
	if delRes[0].Email != "a@alpha.com" || delRes[0].TotalSize != 4000 || !reflect.DeepEqual(delRes[0].LabelIDs, wantAlphaLabels) {
		t.Errorf("unexpected alpha delete scan result: %+v", delRes[0])
	}
	if delRes[1].Email != "b@beta.org" || delRes[1].TotalSize != 800 || !reflect.DeepEqual(delRes[1].LabelIDs, []string{"Label_2"}) {
		t.Errorf("unexpected beta delete scan result: %+v", delRes[1])
	}
	if delRes[2].Email != "g@gamma.net" || delRes[2].TotalSize != 400 || len(delRes[2].LabelIDs) != 0 {
		t.Errorf("unexpected gamma delete scan result: %+v", delRes[2])
	}
}

func TestBuildGmailQuery_SpacedAndQuotedLabels(t *testing.T) {
	cases := []struct {
		name  string
		label string
		want  string
	}{
		{"simple label", "Receipts", "label:Receipts"},
		{"spaced label", "My Receipts", `label:"My Receipts"`},
		{"tabbed label", "Work\tItems", "label:\"Work\tItems\""},
		{"quoted label", `Work "Urgent"`, `label:"Work \"Urgent\""`},
		{"backslash and space", `Tax\2026 Docs`, `label:"Tax\\2026 Docs"`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := BuildGmailQuery(&models.Filters{Label: models.StrPtr(tc.label)})
			if got != tc.want {
				t.Errorf("BuildGmailQuery(label=%q) = %q, want %q", tc.label, got, tc.want)
			}
		})
	}
}

func TestMarkEmailsAsRead_BufferingAndCancellation(t *testing.T) {
	makeIDs := func(prefix string, n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("%s-%d", prefix, i)
		}
		return out
	}

	// 3 pages (500 + 500 + 250 = 1250) buffered into two batchModify calls: 1000 and 250.
	mc := &mockClient{
		listMessagesFn: func(ctx context.Context, query string, maxResults int64, pageToken string) ([]string, string, int64, error) {
			switch pageToken {
			case "":
				return makeIDs("p1", 500), "tok2", 1250, nil
			case "tok2":
				return makeIDs("p2", 500), "tok3", 1250, nil
			default:
				return makeIDs("p3", 250), "", 1250, nil
			}
		},
	}

	svc := newTestService(mc, "")
	svc.MarkEmailsAsRead(context.Background(), 0, nil)

	st := svc.State.GetMarkReadStatus()
	if !st.Done || st.Error != nil || st.Progress != 100 || st.MarkedCount != 1250 {
		t.Fatalf("unexpected mark-read status: %+v", st)
	}
	if len(mc.listCalls) != 3 {
		t.Fatalf("expected 3 list calls, got %d", len(mc.listCalls))
	}
	if len(mc.modifyCalls) != 2 {
		t.Fatalf("expected 2 optimal batchModify calls, got %d", len(mc.modifyCalls))
	}
	if len(mc.modifyCalls[0].ids) != 1000 || len(mc.modifyCalls[1].ids) != 250 {
		t.Fatalf("expected batch sizes [1000, 250], got [%d, %d]", len(mc.modifyCalls[0].ids), len(mc.modifyCalls[1].ids))
	}
	for i, call := range mc.modifyCalls {
		if !reflect.DeepEqual(call.removeLabels, []string{"UNREAD"}) || len(call.addLabels) != 0 {
			t.Errorf("modifyCalls[%d] unexpected labels: add=%v remove=%v", i, call.addLabels, call.removeLabels)
		}
	}

	// Pre-cancelled context stops before any API call.
	mcCancel := &mockClient{}
	svcCancel := newTestService(mcCancel, "")
	ctxPre, cancelPre := context.WithCancel(context.Background())
	cancelPre()
	svcCancel.MarkEmailsAsRead(ctxPre, 0, nil)
	st = svcCancel.State.GetMarkReadStatus()
	if !st.Done || st.Error == nil || *st.Error != "Operation cancelled" {
		t.Fatalf("expected Operation cancelled for pre-cancelled ctx, got %+v", st)
	}
	if len(mcCancel.listCalls) != 0 || len(mcCancel.modifyCalls) != 0 {
		t.Fatalf("expected 0 API calls when pre-cancelled, got list=%d modify=%d", len(mcCancel.listCalls), len(mcCancel.modifyCalls))
	}

	// Context cancelled during second page prevents flushPending from calling BatchModifyMessages.
	ctxMid, cancelMid := context.WithCancel(context.Background())
	mcMid := &mockClient{
		listMessagesFn: func(ctx context.Context, query string, maxResults int64, pageToken string) ([]string, string, int64, error) {
			if pageToken == "" {
				return makeIDs("p1", 500), "tok2", 1000, nil
			}
			cancelMid()
			return makeIDs("p2", 500), "", 1000, nil
		},
	}
	svcMid := newTestService(mcMid, "")
	svcMid.MarkEmailsAsRead(ctxMid, 0, nil)
	st = svcMid.State.GetMarkReadStatus()
	if !st.Done || st.Error == nil || *st.Error != "Operation cancelled" || st.MarkedCount != 0 {
		t.Fatalf("expected mid-flight cancellation before flush, got %+v", st)
	}
	if len(mcMid.modifyCalls) != 0 {
		t.Fatalf("expected 0 modify calls after mid-flight cancel, got %d", len(mcMid.modifyCalls))
	}
}

func TestQuotaLimiter_WaitAndCancel(t *testing.T) {
	// Nil limiter and non-positive cost return ctx.Err() immediately.
	var nilLimiter *quotaLimiter
	if err := nilLimiter.wait(context.Background(), 5); err != nil {
		t.Fatalf("expected nil error for nil limiter, got %v", err)
	}

	l := newQuotaLimiter(500, 10)
	if err := l.wait(context.Background(), 0); err != nil {
		t.Fatalf("expected nil error for zero cost, got %v", err)
	}

	// Drain initial burst immediately, then wait for token refill (~20ms at 500 tokens/sec).
	if err := l.wait(context.Background(), 10); err != nil {
		t.Fatalf("expected burst wait to succeed immediately, got %v", err)
	}
	start := time.Now()
	ctxRefill, cancelRefill := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelRefill()
	if err := l.wait(ctxRefill, 10); err != nil {
		t.Fatalf("expected refilled wait to succeed, got %v", err)
	}
	if elapsed := time.Since(start); elapsed < 10*time.Millisecond {
		t.Errorf("expected refill wait >= 10ms, got %v", elapsed)
	}

	// Context cancellation while waiting on a depleted slow bucket.
	slow := newQuotaLimiter(1, 5)
	if err := slow.wait(context.Background(), 5); err != nil {
		t.Fatalf("expected initial burst to succeed, got %v", err)
	}
	ctxCancel, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := slow.wait(ctxCancel, 5); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
}

func TestArchiveAndImportant_CancellationAndInvalidSender(t *testing.T) {
	t.Run("Archive empty senders", func(t *testing.T) {
		svc := newTestService(&mockClient{}, "")
		svc.ArchiveEmailsBackground(context.Background(), nil)
		st := svc.State.GetArchiveStatus()
		if !st.Done || st.Error == nil || *st.Error != "No senders specified" {
			t.Fatalf("unexpected empty senders archive status: %+v", st)
		}
	})

	t.Run("Archive invalid sender", func(t *testing.T) {
		mc := &mockClient{}
		svc := newTestService(mc, "")
		svc.ArchiveEmailsBackground(context.Background(), []string{"not-a-valid-sender"})
		st := svc.State.GetArchiveStatus()
		if !st.Done || st.Error == nil || !strings.Contains(*st.Error, "invalid sender format") {
			t.Fatalf("expected invalid sender error, got %+v", st)
		}
		if len(mc.listCalls) != 0 {
			t.Fatalf("expected 0 list calls for invalid sender, got %d", len(mc.listCalls))
		}
	})

	t.Run("Archive cancelled before and during listing", func(t *testing.T) {
		mc := &mockClient{}
		svc := newTestService(mc, "")
		ctxPre, cancelPre := context.WithCancel(context.Background())
		cancelPre()
		svc.ArchiveEmailsBackground(ctxPre, []string{"news@example.com"})
		st := svc.State.GetArchiveStatus()
		if !st.Done || st.Error == nil || *st.Error != "Operation cancelled" {
			t.Fatalf("expected pre-cancelled archive status, got %+v", st)
		}

		ctxMid, cancelMid := context.WithCancel(context.Background())
		mcMid := &mockClient{
			listMessagesFn: func(ctx context.Context, query string, maxResults int64, pageToken string) ([]string, string, int64, error) {
				cancelMid()
				return []string{"a1"}, "p2", 2, nil
			},
		}
		svcMid := newTestService(mcMid, "")
		svcMid.ArchiveEmailsBackground(ctxMid, []string{"news@example.com"})
		st = svcMid.State.GetArchiveStatus()
		if !st.Done || st.Error == nil || *st.Error != "Operation cancelled" {
			t.Fatalf("expected mid-cancelled archive status, got %+v", st)
		}
		if len(mcMid.modifyCalls) != 0 {
			t.Fatalf("expected 0 modify calls after archive cancel, got %d", len(mcMid.modifyCalls))
		}
	})

	t.Run("MarkImportant empty senders", func(t *testing.T) {
		svc := newTestService(&mockClient{}, "")
		svc.MarkImportantBackground(context.Background(), nil, true)
		st := svc.State.GetImportantStatus()
		if !st.Done || st.Error == nil || *st.Error != "No senders specified" {
			t.Fatalf("unexpected empty senders important status: %+v", st)
		}
	})

	t.Run("MarkImportant invalid sender", func(t *testing.T) {
		mc := &mockClient{}
		svc := newTestService(mc, "")
		svc.MarkImportantBackground(context.Background(), []string{"bad sender"}, true)
		st := svc.State.GetImportantStatus()
		if !st.Done || st.Error == nil || !strings.Contains(*st.Error, "invalid sender format") {
			t.Fatalf("expected invalid sender error, got %+v", st)
		}
		if len(mc.listCalls) != 0 {
			t.Fatalf("expected 0 list calls for invalid sender, got %d", len(mc.listCalls))
		}
	})

	t.Run("MarkImportant cancelled before and during listing", func(t *testing.T) {
		mc := &mockClient{}
		svc := newTestService(mc, "")
		ctxPre, cancelPre := context.WithCancel(context.Background())
		cancelPre()
		svc.MarkImportantBackground(ctxPre, []string{"boss@example.com"}, false)
		st := svc.State.GetImportantStatus()
		if !st.Done || st.Error == nil || *st.Error != "Operation cancelled" {
			t.Fatalf("expected pre-cancelled important status, got %+v", st)
		}

		ctxMid, cancelMid := context.WithCancel(context.Background())
		mcMid := &mockClient{
			listMessagesFn: func(ctx context.Context, query string, maxResults int64, pageToken string) ([]string, string, int64, error) {
				cancelMid()
				return []string{"i1"}, "", 1, nil
			},
		}
		svcMid := newTestService(mcMid, "")
		svcMid.MarkImportantBackground(ctxMid, []string{"boss@example.com"}, true)
		st = svcMid.State.GetImportantStatus()
		if !st.Done || st.Error == nil || *st.Error != "Operation cancelled" {
			t.Fatalf("expected mid-cancelled important status, got %+v", st)
		}
		if len(mcMid.modifyCalls) != 0 {
			t.Fatalf("expected 0 modify calls after important cancel, got %d", len(mcMid.modifyCalls))
		}
	})
}
