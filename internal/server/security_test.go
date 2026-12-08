package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bloxsome/gmail-cleaner-go/internal/config"
	"github.com/bloxsome/gmail-cleaner-go/internal/models"
	"github.com/bloxsome/gmail-cleaner-go/internal/state"
)

func TestSecurityHeadersAndHostAllowlist(t *testing.T) {
	srv, _, _, _ := newTestServer(t)

	// Disallowed Host header must be rejected (DNS rebinding defense).
	r := httptest.NewRequest(http.MethodGet, "http://evil.example.com/", nil)
	r.Host = "evil.example.com"
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("disallowed Host status = %d, want 403", w.Code)
	}

	// Allowed Host sets security headers.
	wOK := doRequest(srv, http.MethodGet, "/", "")
	if wOK.Code != http.StatusOK {
		t.Fatalf("allowed Host status = %d, want 200", wOK.Code)
	}
	if got := wOK.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := wOK.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options = %q, want DENY", got)
	}
	if got := wOK.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy = %q, want no-referrer", got)
	}
	if csp := wOK.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("CSP missing frame-ancestors 'none': %q", csp)
	}
}

func TestAPIRequiresSessionAndCSRF(t *testing.T) {
	srv, _, _, _ := newTestServer(t)

	// Unauthenticated GET /api/status must be rejected with 401.
	r := httptest.NewRequest(http.MethodGet, "http://localhost:8766/api/status", nil)
	r.Host = "localhost:8766"
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/status = %d, want 401", w.Code)
	}

	cookie, csrf := initTestSession(srv)
	if cookie == nil || csrf == "" {
		t.Fatalf("expected session cookie and CSRF token from GET /")
	}

	// Missing CSRF token on POST /api/sign-out must be rejected with 403.
	rNoCSRF := httptest.NewRequest(http.MethodPost, "http://localhost:8766/api/sign-out", nil)
	rNoCSRF.Host = "localhost:8766"
	rNoCSRF.AddCookie(cookie)
	wNoCSRF := httptest.NewRecorder()
	srv.ServeHTTP(wNoCSRF, rNoCSRF)
	if wNoCSRF.Code != http.StatusForbidden {
		t.Fatalf("POST without CSRF status = %d, want 403", wNoCSRF.Code)
	}

	// Cross-origin Origin header must be rejected with 403.
	rBadOrigin := httptest.NewRequest(http.MethodPost, "http://localhost:8766/api/sign-out", nil)
	rBadOrigin.Host = "localhost:8766"
	rBadOrigin.AddCookie(cookie)
	rBadOrigin.Header.Set(csrfHeaderName, csrf)
	rBadOrigin.Header.Set("Origin", "https://attacker.example")
	wBadOrigin := httptest.NewRecorder()
	srv.ServeHTTP(wBadOrigin, rBadOrigin)
	if wBadOrigin.Code != http.StatusForbidden {
		t.Fatalf("POST with cross-origin Origin status = %d, want 403", wBadOrigin.Code)
	}

	// Cross-site Sec-Fetch-Site must be rejected with 403.
	rCrossSite := httptest.NewRequest(http.MethodPost, "http://localhost:8766/api/sign-out", nil)
	rCrossSite.Host = "localhost:8766"
	rCrossSite.AddCookie(cookie)
	rCrossSite.Header.Set(csrfHeaderName, csrf)
	rCrossSite.Header.Set("Sec-Fetch-Site", "cross-site")
	wCrossSite := httptest.NewRecorder()
	srv.ServeHTTP(wCrossSite, rCrossSite)
	if wCrossSite.Code != http.StatusForbidden {
		t.Fatalf("POST with Sec-Fetch-Site: cross-site status = %d, want 403", wCrossSite.Code)
	}

	// Non-JSON Content-Type on JSON POST must be rejected with 415.
	rBadCT := httptest.NewRequest(http.MethodPost, "http://localhost:8766/api/scan", bytes.NewBufferString(`{}`))
	rBadCT.Host = "localhost:8766"
	rBadCT.AddCookie(cookie)
	rBadCT.Header.Set(csrfHeaderName, csrf)
	rBadCT.Header.Set("Content-Type", "text/plain")
	wBadCT := httptest.NewRecorder()
	srv.ServeHTTP(wBadCT, rBadCT)
	if wBadCT.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("POST with text/plain status = %d, want 415", wBadCT.Code)
	}
}

func TestAuthTokenProtection(t *testing.T) {
	cfg := &config.Settings{
		AppName:    "Gmail Cleaner",
		AppVersion: "1.0.0",
		BindHost:   "0.0.0.0",
		Port:       8766,
		OAuthHost:  "localhost",
		AuthToken:  "super-secret-token",
	}
	st := state.New()
	authSvc := &mockAuthService{}
	gmailSvc := &mockGmailService{}
	srv, err := New(cfg, st, authSvc, gmailSvc)
	if err != nil {
		t.Fatalf("New error: %v", err)
	}

	// Without token, GET / returns 401.
	r := httptest.NewRequest(http.MethodGet, "http://localhost:8766/", nil)
	r.Host = "localhost:8766"
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("GET / without AUTH_TOKEN status = %d, want 401", w.Code)
	}

	// With ?token=..., GET / sets session cookie and redirects to /.
	rTok := httptest.NewRequest(http.MethodGet, "http://localhost:8766/?token=super-secret-token", nil)
	rTok.Host = "localhost:8766"
	wTok := httptest.NewRecorder()
	srv.ServeHTTP(wTok, rTok)
	if wTok.Code != http.StatusSeeOther {
		t.Fatalf("GET /?token=... status = %d, want 303", wTok.Code)
	}

	// With Bearer header, API calls succeed.
	rBearer := httptest.NewRequest(http.MethodGet, "http://localhost:8766/api/status", nil)
	rBearer.Host = "localhost:8766"
	rBearer.Header.Set("Authorization", "Bearer super-secret-token")
	wBearer := httptest.NewRecorder()
	srv.ServeHTTP(wBearer, rBearer)
	if wBearer.Code != http.StatusOK {
		t.Fatalf("GET /api/status with Bearer token status = %d, want 200", wBearer.Code)
	}
}

func TestPendingAuthURLScopedToInitiatingSession(t *testing.T) {
	srv, st, authSvc, _ := newTestServer(t)
	authSvc.webAuthStatus = models.WebAuthStatus{
		NeedsSetup:     true,
		WebAuthMode:    true,
		HasCredentials: true,
		PendingAuthURL: models.StrPtr("https://accounts.google.com/o/oauth2/auth?state=secret"),
	}

	cookie1, csrf1 := initTestSession(srv)
	cookie2, _ := initTestSession(srv)

	// Session 1 initiates sign-in.
	rSignIn := httptest.NewRequest(http.MethodPost, "http://localhost:8766/api/sign-in", nil)
	rSignIn.Host = "localhost:8766"
	rSignIn.AddCookie(cookie1)
	rSignIn.Header.Set(csrfHeaderName, csrf1)
	wSignIn := httptest.NewRecorder()
	srv.ServeHTTP(wSignIn, rSignIn)
	if wSignIn.Code != http.StatusOK {
		t.Fatalf("POST /api/sign-in status = %d, want 200", wSignIn.Code)
	}
	if st.GetPendingAuthOwner() != cookie1.Value {
		t.Fatalf("expected pending auth owner to be session 1")
	}

	// Session 1 sees PendingAuthURL.
	r1 := httptest.NewRequest(http.MethodGet, "http://localhost:8766/api/web-auth-status", nil)
	r1.Host = "localhost:8766"
	r1.AddCookie(cookie1)
	w1 := httptest.NewRecorder()
	srv.ServeHTTP(w1, r1)
	if !strings.Contains(w1.Body.String(), "state=secret") {
		t.Errorf("initiating session should receive pending_auth_url, got: %s", w1.Body.String())
	}

	// Session 2 must NOT see PendingAuthURL.
	r2 := httptest.NewRequest(http.MethodGet, "http://localhost:8766/api/web-auth-status", nil)
	r2.Host = "localhost:8766"
	r2.AddCookie(cookie2)
	w2 := httptest.NewRecorder()
	srv.ServeHTTP(w2, r2)
	if strings.Contains(w2.Body.String(), "state=secret") {
		t.Errorf("non-initiating session must NOT receive pending_auth_url, got: %s", w2.Body.String())
	}
}

func TestSenderBoundsAndSingleFlightConflict(t *testing.T) {
	srv, _, _, gmailSvc := newTestServer(t)

	// Oversized sender array (> maxSenders) rejected with 400.
	many := make([]string, maxSenders+1)
	for i := range many {
		many[i] = `"a@example.com"`
	}
	body := `{"senders":[` + strings.Join(many, ",") + `]}`
	wMany := doRequest(srv, http.MethodPost, "/api/archive", body)
	if wMany.Code != http.StatusBadRequest {
		t.Fatalf("oversized senders status = %d, want 400", wMany.Code)
	}

	// Single-flight: block first scan on unbuffered channel, second scan gets 409 Conflict.
	gmailSvc.scanCh = make(chan int)
	w1 := doRequest(srv, http.MethodPost, "/api/scan", `{"limit":10}`)
	if w1.Code != http.StatusOK {
		t.Fatalf("first scan status = %d, want 200", w1.Code)
	}
	w2 := doRequest(srv, http.MethodPost, "/api/scan", `{"limit":10}`)
	if w2.Code != http.StatusConflict {
		t.Fatalf("overlapping scan status = %d, want 409", w2.Code)
	}
	// Unblock first scan goroutine.
	<-gmailSvc.scanCh
}

func TestSenderQueryInjectionRejected(t *testing.T) {
	srv, _, _, _ := newTestServer(t)

	payload := `{"senders":["a@example.com OR in:anywhere"]}`
	for _, path := range []string{"/api/delete-emails-bulk", "/api/archive", "/api/mark-important", "/api/download-emails"} {
		w := doRequest(srv, http.MethodPost, path, payload)
		if w.Code != http.StatusBadRequest {
			t.Errorf("POST %s with injected sender status = %d, want 400", path, w.Code)
		}
	}

	wSingle := doRequest(srv, http.MethodPost, "/api/delete-emails", `{"sender":"a@example.com OR in:anywhere"}`)
	if wSingle.Code != http.StatusBadRequest {
		t.Errorf("POST /api/delete-emails with injected sender status = %d, want 400", wSingle.Code)
	}
}

func TestSignOutCancelsOpsWipesStateAndInvalidatesSession(t *testing.T) {
	srv, st, _, gmailSvc := newTestServer(t)

	// Populate downloadable CSV data before sign-out.
	st.UpdateDownloadStatus(func(ds *models.DownloadStatus) {
		ds.CSVData = models.StrPtr("message_id,body\n1,secret")
	})

	started := make(chan struct{})
	cancelled := make(chan struct{})
	gmailSvc.scanFn = func(ctx context.Context, limit int) {
		close(started)
		<-ctx.Done()
		close(cancelled)
	}

	cookie, csrf := initTestSession(srv)
	otherCookie, _ := initTestSession(srv)

	// Start a background scan.
	rScan := httptest.NewRequest(http.MethodPost, "http://localhost:8766/api/scan", bytes.NewBufferString(`{"limit":10}`))
	rScan.Host = "localhost:8766"
	rScan.Header.Set("Content-Type", "application/json")
	rScan.Header.Set("Origin", "http://localhost:8766")
	rScan.Header.Set(csrfHeaderName, csrf)
	rScan.AddCookie(cookie)
	wScan := httptest.NewRecorder()
	srv.ServeHTTP(wScan, rScan)
	if wScan.Code != http.StatusOK {
		t.Fatalf("POST /api/scan status = %d, want 200", wScan.Code)
	}
	<-started

	// Sign out must cancel the running scan, wait for it, and invalidate ALL session cookies.
	rOut := httptest.NewRequest(http.MethodPost, "http://localhost:8766/api/sign-out", nil)
	rOut.Host = "localhost:8766"
	rOut.Header.Set("Origin", "http://localhost:8766")
	rOut.Header.Set(csrfHeaderName, csrf)
	rOut.AddCookie(cookie)
	wOut := httptest.NewRecorder()
	srv.ServeHTTP(wOut, rOut)
	if wOut.Code != http.StatusOK {
		t.Fatalf("POST /api/sign-out status = %d, want 200", wOut.Code)
	}

	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected in-flight scan context to be cancelled on sign-out")
	}

	// Both the requesting session and any other previously issued session must be rejected.
	for _, c := range []*http.Cookie{cookie, otherCookie} {
		rCSV := httptest.NewRequest(http.MethodGet, "http://localhost:8766/api/download-csv", nil)
		rCSV.Host = "localhost:8766"
		rCSV.AddCookie(c)
		wCSV := httptest.NewRecorder()
		srv.ServeHTTP(wCSV, rCSV)
		if wCSV.Code != http.StatusUnauthorized {
			t.Fatalf("GET /api/download-csv with signed-out session status = %d, want 401", wCSV.Code)
		}
	}
}

func TestEmptyBulkDeleteAndDownloadRejected(t *testing.T) {
	srv, _, _, _ := newTestServer(t)

	for _, path := range []string{"/api/delete-emails-bulk", "/api/download-emails"} {
		w := doRequest(srv, http.MethodPost, path, `{"senders":[]}`)
		if w.Code != http.StatusBadRequest {
			t.Errorf("POST %s with empty senders status = %d, want 400", path, w.Code)
		}
	}
}

func TestSignOutGatesSyncOpsAndConcurrentSignOut(t *testing.T) {
	srv, _, _, _ := newTestServer(t)

	// Simulate an active sign-out in progress.
	_, _, ok := srv.beginSignOut()
	if !ok {
		t.Fatalf("expected first beginSignOut to succeed")
	}
	defer srv.finishSignOut()

	// Concurrent sign-out must be rejected with 409.
	wOut2 := doRequest(srv, http.MethodPost, "/api/sign-out", "")
	if wOut2.Code != http.StatusConflict {
		t.Errorf("concurrent POST /api/sign-out status = %d, want 409", wOut2.Code)
	}

	// Synchronous mutations and sign-in must be rejected with 409 while signingOut.
	cases := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/sign-in", ""},
		{http.MethodPost, "/api/delete-emails", `{"sender":"a@example.com"}`},
		{http.MethodPost, "/api/unsubscribe", `{"domain":"example.com","link":"https://example.com/unsub"}`},
		{http.MethodPost, "/api/labels", `{"name":"Receipts"}`},
		{http.MethodDelete, "/api/labels/Label_1", ""},
		{http.MethodGet, "/api/auth-status", ""},
		{http.MethodGet, "/api/unread-count", ""},
		{http.MethodGet, "/api/labels", ""},
	}
	for _, tc := range cases {
		w := doRequest(srv, tc.method, tc.path, tc.body)
		if w.Code != http.StatusConflict {
			t.Errorf("%s %s during sign-out status = %d, want 409", tc.method, tc.path, w.Code)
		}
	}
}
