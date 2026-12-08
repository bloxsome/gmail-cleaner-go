package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bloxsome/gmail-cleaner-go/internal/config"
	"github.com/bloxsome/gmail-cleaner-go/internal/gmail"
	"github.com/bloxsome/gmail-cleaner-go/internal/models"
	"github.com/bloxsome/gmail-cleaner-go/internal/state"
)

type mockAuthService struct {
	authStatus    models.AuthStatus
	webAuthStatus models.WebAuthStatus
	signOutResult models.SignOutResult
	signInCh      chan struct{}
}

func (m *mockAuthService) CheckLoginStatus(ctx context.Context) models.AuthStatus {
	return m.authStatus
}

func (m *mockAuthService) GetWebAuthStatus() models.WebAuthStatus {
	return m.webAuthStatus
}

func (m *mockAuthService) GetGmailClient(ctx context.Context) (gmail.Client, string) {
	if m.signInCh != nil {
		m.signInCh <- struct{}{}
	}
	return nil, ""
}

func (m *mockAuthService) SignOut() models.SignOutResult {
	return m.signOutResult
}

type mockGmailService struct {
	scanCh          chan int
	scanFn          func(ctx context.Context, limit int)
	markReadCh      chan int
	deleteScanCh    chan int
	deleteBulkCh    chan []string
	downloadCh      chan []string
	applyLabelCh    chan string
	removeLabelCh   chan string
	archiveCh       chan []string
	markImportantCh chan bool

	unsubscribeResult  models.UnsubscribeResult
	deleteEmailsResult models.DeleteEmailsResult
	unreadCountResult  models.UnreadCountResult
	labelsResult       models.LabelsListResult
	createLabelResult  models.CreateLabelResult
	deleteLabelResult  models.DeleteLabelResult
	deletedLabelID     string
}

func (m *mockGmailService) ScanEmails(ctx context.Context, limit int, filters *models.Filters) {
	if m.scanFn != nil {
		m.scanFn(ctx, limit)
		return
	}
	if m.scanCh != nil {
		m.scanCh <- limit
	}
}

func (m *mockGmailService) UnsubscribeSingle(ctx context.Context, domain, link string) models.UnsubscribeResult {
	return m.unsubscribeResult
}

func (m *mockGmailService) ScanSendersForDelete(ctx context.Context, limit int, filters *models.Filters) {
	if m.deleteScanCh != nil {
		m.deleteScanCh <- limit
	}
}

func (m *mockGmailService) DeleteEmailsBySender(ctx context.Context, sender string) models.DeleteEmailsResult {
	return m.deleteEmailsResult
}

func (m *mockGmailService) DeleteEmailsBulkBackground(ctx context.Context, senders []string) {
	if m.deleteBulkCh != nil {
		m.deleteBulkCh <- senders
	}
}

func (m *mockGmailService) GetUnreadCount(ctx context.Context) models.UnreadCountResult {
	return m.unreadCountResult
}

func (m *mockGmailService) MarkEmailsAsRead(ctx context.Context, count int, filters *models.Filters) {
	if m.markReadCh != nil {
		m.markReadCh <- count
	}
}

func (m *mockGmailService) ArchiveEmailsBackground(ctx context.Context, senders []string) {
	if m.archiveCh != nil {
		m.archiveCh <- senders
	}
}

func (m *mockGmailService) MarkImportantBackground(ctx context.Context, senders []string, important bool) {
	if m.markImportantCh != nil {
		m.markImportantCh <- important
	}
}

func (m *mockGmailService) GetLabels(ctx context.Context) models.LabelsListResult {
	return m.labelsResult
}

func (m *mockGmailService) CreateLabel(ctx context.Context, name string) models.CreateLabelResult {
	return m.createLabelResult
}

func (m *mockGmailService) DeleteLabel(ctx context.Context, labelID string) models.DeleteLabelResult {
	m.deletedLabelID = labelID
	return m.deleteLabelResult
}

func (m *mockGmailService) ApplyLabelToSendersBackground(ctx context.Context, labelID string, senders []string) {
	if m.applyLabelCh != nil {
		m.applyLabelCh <- labelID
	}
}

func (m *mockGmailService) RemoveLabelFromSendersBackground(ctx context.Context, labelID string, senders []string) {
	if m.removeLabelCh != nil {
		m.removeLabelCh <- labelID
	}
}

func (m *mockGmailService) DownloadEmailsBackground(ctx context.Context, senders []string) {
	if m.downloadCh != nil {
		m.downloadCh <- senders
	}
}

func newTestServer(t *testing.T) (*Server, *state.AppState, *mockAuthService, *mockGmailService) {
	t.Helper()
	cfg := &config.Settings{
		AppName:    "Gmail Cleaner",
		AppVersion: "1.2.3",
		BindHost:   "127.0.0.1",
		Port:       8766,
		OAuthHost:  "localhost",
	}
	st := state.New()
	authSvc := &mockAuthService{
		authStatus: models.AuthStatus{Email: models.StrPtr("user@example.com"), LoggedIn: true},
		webAuthStatus: models.WebAuthStatus{
			NeedsSetup:     false,
			WebAuthMode:    false,
			HasCredentials: true,
		},
		signOutResult: models.SignOutResult{Success: true, Message: "Signed out", ResultsCleared: true},
	}
	gmailSvc := &mockGmailService{
		unsubscribeResult:  models.UnsubscribeResult{Success: true, Message: "Unsubscribed", Domain: "example.com"},
		deleteEmailsResult: models.DeleteEmailsResult{Success: true, Deleted: 3, SizeFreed: 1024, Message: "Deleted 3"},
		unreadCountResult:  models.UnreadCountResult{Count: 42},
		labelsResult: models.LabelsListResult{
			Success:    true,
			UserLabels: []models.LabelInfo{{ID: "Label_1", Name: "Newsletters", Type: "user"}},
		},
		createLabelResult: models.CreateLabelResult{
			Success: true,
			Label:   &models.LabelInfo{ID: "Label_2", Name: "Receipts", Type: "user"},
		},
		deleteLabelResult: models.DeleteLabelResult{Success: true},
	}

	srv, err := New(cfg, st, authSvc, gmailSvc)
	if err != nil {
		t.Fatalf("server.New() error: %v", err)
	}
	return srv, st, authSvc, gmailSvc
}

var csrfMetaRe = regexp.MustCompile(`<meta name="csrf-token" content="([^"]+)">`)

func initTestSession(srv http.Handler) (*http.Cookie, string) {
	r := httptest.NewRequest(http.MethodGet, "http://localhost:8766/", nil)
	r.Host = "localhost:8766"
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)

	var cookie *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookieName {
			cookie = c
			break
		}
	}
	var csrf string
	if m := csrfMetaRe.FindStringSubmatch(w.Body.String()); len(m) == 2 {
		csrf = m[1]
	}
	return cookie, csrf
}

func doRequest(srv http.Handler, method, target, body string) *httptest.ResponseRecorder {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, "http://localhost:8766"+target, bytes.NewBufferString(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, "http://localhost:8766"+target, nil)
		if requiresJSONContentType(method, target) {
			r.Header.Set("Content-Type", "application/json")
		}
	}
	r.Host = "localhost:8766"
	if strings.HasPrefix(target, "/api/") {
		cookie, csrf := initTestSession(srv)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		if isStateChangingMethod(method) {
			r.Header.Set("Origin", "http://localhost:8766")
			r.Header.Set(csrfHeaderName, csrf)
		}
	}
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	return w
}

func TestIndexAndStaticAssets(t *testing.T) {
	srv, _, _, _ := newTestServer(t)

	w := doRequest(srv, http.MethodGet, "/", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Errorf("GET / Content-Type = %q, want text/html", ct)
	}
	body := w.Body.String()
	if !strings.Contains(body, "/static/js/main.js?v=1.2.3-") {
		t.Errorf("GET / body missing cache-busted main.js link")
	}

	// Non-root unknown path must not match GET /{$}
	w404 := doRequest(srv, http.MethodGet, "/does-not-exist", "")
	if w404.Code != http.StatusNotFound {
		t.Errorf("GET /does-not-exist status = %d, want 404", w404.Code)
	}

	// Embedded static JS file
	wStatic := doRequest(srv, http.MethodGet, "/static/js/main.js", "")
	if wStatic.Code != http.StatusOK {
		t.Fatalf("GET /static/js/main.js status = %d, want 200", wStatic.Code)
	}
	if wStatic.Body.Len() == 0 {
		t.Errorf("GET /static/js/main.js returned empty body")
	}
}

func TestValidationErrors(t *testing.T) {
	srv, _, _, _ := newTestServer(t)

	cases := []struct {
		name       string
		method     string
		path       string
		body       string
		wantStatus int
	}{
		{"scan limit too low", http.MethodPost, "/api/scan", `{"limit":0}`, http.StatusUnprocessableEntity},
		{"scan limit too high", http.MethodPost, "/api/scan", `{"limit":5001}`, http.StatusUnprocessableEntity},
		{"scan invalid filter", http.MethodPost, "/api/scan", `{"filters":{"older_than":"invalid"}}`, http.StatusUnprocessableEntity},
		{"scan malformed json", http.MethodPost, "/api/scan", `{bad`, http.StatusUnprocessableEntity},
		{"mark-read negative count", http.MethodPost, "/api/mark-read", `{"count":-1}`, http.StatusUnprocessableEntity},
		{"delete-scan limit too low", http.MethodPost, "/api/delete-scan", `{"limit":0}`, http.StatusUnprocessableEntity},
		{"delete-emails empty sender", http.MethodPost, "/api/delete-emails", `{"sender":"   "}`, http.StatusBadRequest},
		{"create-label empty name", http.MethodPost, "/api/labels", `{"name":""}`, http.StatusUnprocessableEntity},
		{"apply-label missing label_id", http.MethodPost, "/api/apply-label", `{"label_id":"","senders":["a@b.com"]}`, http.StatusBadRequest},
		{"apply-label missing senders", http.MethodPost, "/api/apply-label", `{"label_id":"L1","senders":[]}`, http.StatusBadRequest},
		{"remove-label missing label_id", http.MethodPost, "/api/remove-label", `{"label_id":" ","senders":["a@b.com"]}`, http.StatusBadRequest},
		{"remove-label missing senders", http.MethodPost, "/api/remove-label", `{"label_id":"L1","senders":[]}`, http.StatusBadRequest},
		{"archive empty senders", http.MethodPost, "/api/archive", `{"senders":[]}`, http.StatusBadRequest},
		{"mark-important empty senders", http.MethodPost, "/api/mark-important", `{"senders":[]}`, http.StatusBadRequest},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := doRequest(srv, tc.method, tc.path, tc.body)
			if w.Code != tc.wantStatus {
				t.Fatalf("%s %s status = %d, want %d (body: %s)", tc.method, tc.path, w.Code, tc.wantStatus, w.Body.String())
			}
			var resp map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatalf("expected JSON error body, got %q: %v", w.Body.String(), err)
			}
			if resp["detail"] == "" {
				t.Errorf("expected non-empty detail in error response, got %v", resp)
			}
		})
	}
}

func TestDownloadCSV(t *testing.T) {
	srv, st, _, _ := newTestServer(t)

	// Empty state -> 404
	w404 := doRequest(srv, http.MethodGet, "/api/download-csv", "")
	if w404.Code != http.StatusNotFound {
		t.Fatalf("GET /api/download-csv (empty) status = %d, want 404", w404.Code)
	}

	// Populated CSV -> 200 with attachment header
	csvContent := "Sender,Subject\nalice@example.com,Hello\n"
	st.UpdateDownloadStatus(func(ds *models.DownloadStatus) {
		ds.CSVData = models.StrPtr(csvContent)
		ds.Done = true
	})

	w200 := doRequest(srv, http.MethodGet, "/api/download-csv", "")
	if w200.Code != http.StatusOK {
		t.Fatalf("GET /api/download-csv (populated) status = %d, want 200", w200.Code)
	}
	if ct := w200.Header().Get("Content-Type"); ct != "text/csv" {
		t.Errorf("Content-Type = %q, want text/csv", ct)
	}
	cd := w200.Header().Get("Content-Disposition")
	pattern := regexp.MustCompile(`^attachment; filename=emails-backup-\d{4}-\d{2}-\d{2}-\d{6}\.csv$`)
	if !pattern.MatchString(cd) {
		t.Errorf("Content-Disposition = %q, want match %s", cd, pattern.String())
	}
	if w200.Body.String() != csvContent {
		t.Errorf("CSV body = %q, want %q", w200.Body.String(), csvContent)
	}
}

func TestActionEndpoints(t *testing.T) {
	srv, _, authSvc, gmailSvc := newTestServer(t)
	authSvc.signInCh = make(chan struct{}, 1)
	gmailSvc.scanCh = make(chan int, 1)
	gmailSvc.markImportantCh = make(chan bool, 2)

	// POST /api/scan with default limit (500)
	w := doRequest(srv, http.MethodPost, "/api/scan", `{}`)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/scan status = %d, want 200", w.Code)
	}
	select {
	case gotLimit := <-gmailSvc.scanCh:
		if gotLimit != 500 {
			t.Errorf("ScanEmails default limit = %d, want 500", gotLimit)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ScanEmails background call")
	}

	// POST /api/sign-in
	w = doRequest(srv, http.MethodPost, "/api/sign-in", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"signing_in"`) {
		t.Fatalf("POST /api/sign-in = %d %s", w.Code, w.Body.String())
	}
	select {
	case <-authSvc.signInCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for GetGmailClient background call")
	}

	// POST /api/sign-out
	w = doRequest(srv, http.MethodPost, "/api/sign-out", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"results_cleared":true`) {
		t.Fatalf("POST /api/sign-out = %d %s", w.Code, w.Body.String())
	}

	// POST /api/unsubscribe
	w = doRequest(srv, http.MethodPost, "/api/unsubscribe", `{"domain":"example.com","link":"https://example.com/unsub"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"success":true`) {
		t.Fatalf("POST /api/unsubscribe = %d %s", w.Code, w.Body.String())
	}

	// POST /api/mark-important defaults important=true when omitted
	w = doRequest(srv, http.MethodPost, "/api/mark-important", `{"senders":["a@example.com"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/mark-important status = %d", w.Code)
	}
	select {
	case imp := <-gmailSvc.markImportantCh:
		if !imp {
			t.Errorf("expected default important=true, got false")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for MarkImportantBackground")
	}

	// POST /api/mark-important explicit false
	w = doRequest(srv, http.MethodPost, "/api/mark-important", `{"senders":["a@example.com"],"important":false}`)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/mark-important (false) status = %d", w.Code)
	}
	select {
	case imp := <-gmailSvc.markImportantCh:
		if imp {
			t.Errorf("expected important=false, got true")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for MarkImportantBackground (false)")
	}

	// DELETE /api/labels/{label_id}
	w = doRequest(srv, http.MethodDelete, "/api/labels/Label_42", "")
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE /api/labels/Label_42 status = %d", w.Code)
	}
	if gmailSvc.deletedLabelID != "Label_42" {
		t.Errorf("deletedLabelID = %q, want Label_42", gmailSvc.deletedLabelID)
	}
}

func TestStatusEndpoints(t *testing.T) {
	srv, _, _, _ := newTestServer(t)

	endpoints := []string{
		"/api/status",
		"/api/results",
		"/api/auth-status",
		"/api/web-auth-status",
		"/api/unread-count",
		"/api/mark-read-status",
		"/api/delete-scan-status",
		"/api/delete-scan-results",
		"/api/download-status",
		"/api/delete-bulk-status",
		"/api/labels",
		"/api/label-operation-status",
		"/api/archive-status",
		"/api/important-status",
	}

	for _, ep := range endpoints {
		t.Run(ep, func(t *testing.T) {
			w := doRequest(srv, http.MethodGet, ep, "")
			if w.Code != http.StatusOK {
				t.Fatalf("GET %s status = %d, want 200", ep, w.Code)
			}
			if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
				t.Errorf("GET %s Content-Type = %q, want application/json", ep, ct)
			}
		})
	}
}
