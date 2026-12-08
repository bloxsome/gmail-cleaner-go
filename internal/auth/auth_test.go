package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	gmailv1 "google.golang.org/api/gmail/v1"

	"github.com/bloxsome/gmail-cleaner-go/internal/config"
	"github.com/bloxsome/gmail-cleaner-go/internal/gmail"
	"github.com/bloxsome/gmail-cleaner-go/internal/models"
	"github.com/bloxsome/gmail-cleaner-go/internal/state"
)

type mockGmailClient struct {
	email      string
	profileErr error
}

func (m *mockGmailClient) GetProfile(context.Context) (string, error) {
	if m.profileErr != nil {
		return "", m.profileErr
	}
	return m.email, nil
}
func (m *mockGmailClient) ListMessages(context.Context, string, int64, string) ([]string, string, int64, error) {
	return nil, "", 0, nil
}
func (m *mockGmailClient) BatchGetMessagesMetadata(context.Context, []string, []string) []*gmailv1.Message {
	return nil
}
func (m *mockGmailClient) BatchGetMessagesFull(context.Context, []string) []*gmailv1.Message {
	return nil
}
func (m *mockGmailClient) BatchModifyMessages(context.Context, []string, []string, []string) error {
	return nil
}
func (m *mockGmailClient) ListLabels(context.Context) ([]*gmailv1.Label, error)       { return nil, nil }
func (m *mockGmailClient) GetLabel(context.Context, string) (*gmailv1.Label, error)   { return nil, nil }
func (m *mockGmailClient) CreateLabel(context.Context, string) (*gmailv1.Label, error) { return nil, nil }
func (m *mockGmailClient) DeleteLabel(context.Context, string) error                  { return nil }

func newTestManager(t *testing.T) (*Manager, *config.Settings, *state.AppState) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Settings{
		AppName:         "Gmail Cleaner",
		AppVersion:      "1.0.0",
		Port:            8766,
		OAuthPort:       8767,
		OAuthHost:       "localhost",
		CredentialsFile: filepath.Join(dir, "credentials.json"),
		TokenFile:       filepath.Join(dir, "token.json"),
		Scopes:          append([]string(nil), config.DefaultScopes...),
	}
	st := state.New()
	mgr := NewManager(cfg, st)
	mgr.openBrowser = func(string) error { return nil }
	return mgr, cfg, st
}

func TestOAuthCallbackHandler_ValidCode(t *testing.T) {
	st := state.New()
	expectedState := "csrf-token-12345"
	st.SetOAuthState(&expectedState)

	h := NewOAuthCallbackHandler(st)
	req := httptest.NewRequest(http.MethodGet, "/?state="+expectedState+"&code=auth-code-xyz", nil)
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Authentication successful") {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}
	if !h.Done() {
		t.Fatalf("expected handler Done() to be true")
	}
	if st.GetOAuthState() != nil {
		t.Fatalf("expected OAuth state to be cleared after success")
	}

	res := <-h.Result()
	if res.Code != "auth-code-xyz" || res.Error != "" {
		t.Fatalf("unexpected callback result: %+v", res)
	}
}

func TestOAuthCallbackHandler_CSRFProtection(t *testing.T) {
	t.Run("no stored state returns 403 without finishing handler", func(t *testing.T) {
		st := state.New()
		h := NewOAuthCallbackHandler(st)
		req := httptest.NewRequest(http.MethodGet, "/?state=some-state&code=abc", nil)
		rec := httptest.NewRecorder()

		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403, got %d", rec.Code)
		}
		if h.Done() {
			t.Fatalf("expected Done() to remain false on rejected probe")
		}
	})

	t.Run("missing state parameter returns 403 without aborting pending flow", func(t *testing.T) {
		st := state.New()
		s := "expected-state"
		st.SetOAuthState(&s)
		h := NewOAuthCallbackHandler(st)
		req := httptest.NewRequest(http.MethodGet, "/?code=abc", nil)
		rec := httptest.NewRecorder()

		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403, got %d", rec.Code)
		}
		if h.Done() {
			t.Fatalf("expected Done() to remain false so valid callback can still complete")
		}
		if got := st.GetOAuthState(); got == nil || *got != s {
			t.Fatalf("expected stored state to be preserved after invalid probe")
		}
	})

	t.Run("state mismatch returns 403 and subsequent valid callback succeeds", func(t *testing.T) {
		st := state.New()
		s := "expected-state"
		st.SetOAuthState(&s)
		h := NewOAuthCallbackHandler(st)

		badReq := httptest.NewRequest(http.MethodGet, "/?state=wrong-state&code=bad", nil)
		badRec := httptest.NewRecorder()
		h.ServeHTTP(badRec, badReq)

		if badRec.Code != http.StatusForbidden {
			t.Fatalf("expected 403, got %d", badRec.Code)
		}
		if h.Done() {
			t.Fatalf("expected Done() to remain false after mismatched state")
		}
		if got := st.GetOAuthState(); got == nil || *got != s {
			t.Fatalf("expected stored state to remain intact after mismatch")
		}

		// Real user callback with valid state still succeeds.
		okReq := httptest.NewRequest(http.MethodGet, "/?state=expected-state&code=real-code", nil)
		okRec := httptest.NewRecorder()
		h.ServeHTTP(okRec, okReq)

		if okRec.Code != http.StatusOK {
			t.Fatalf("expected 200 for valid callback after probe, got %d", okRec.Code)
		}
		if !h.Done() {
			t.Fatalf("expected Done() to be true after valid callback")
		}
		res := <-h.Result()
		if res.Code != "real-code" || res.Error != "" {
			t.Fatalf("unexpected callback result: %+v", res)
		}
	})
}

func TestOAuthCallbackHandler_ErrorAndMissingParams(t *testing.T) {
	t.Run("oauth error with description returns 400", func(t *testing.T) {
		st := state.New()
		s := "valid-state"
		st.SetOAuthState(&s)
		h := NewOAuthCallbackHandler(st)
		req := httptest.NewRequest(http.MethodGet, "/?state=valid-state&error=access_denied&error_description=User+cancelled", nil)
		rec := httptest.NewRecorder()

		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rec.Code)
		}
		res := <-h.Result()
		if res.Error != "access_denied - User cancelled" {
			t.Fatalf("unexpected error: %q", res.Error)
		}
	})

	t.Run("empty code returns 400 and completes", func(t *testing.T) {
		st := state.New()
		s := "valid-state"
		st.SetOAuthState(&s)
		h := NewOAuthCallbackHandler(st)
		req := httptest.NewRequest(http.MethodGet, "/?state=valid-state&code=", nil)
		rec := httptest.NewRecorder()

		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rec.Code)
		}
		if !h.Done() {
			t.Fatalf("expected Done() to be true")
		}
		res := <-h.Result()
		if res.Error != "Empty authorization code" {
			t.Fatalf("unexpected error: %q", res.Error)
		}
	})

	t.Run("empty error param returns 400 and completes", func(t *testing.T) {
		st := state.New()
		s := "valid-state"
		st.SetOAuthState(&s)
		h := NewOAuthCallbackHandler(st)
		req := httptest.NewRequest(http.MethodGet, "/?state=valid-state&error=", nil)
		rec := httptest.NewRecorder()

		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rec.Code)
		}
		if !h.Done() {
			t.Fatalf("expected Done() to be true")
		}
		res := <-h.Result()
		if res.Error != "Empty error parameter received" {
			t.Fatalf("unexpected error: %q", res.Error)
		}
	})

	t.Run("missing code and error returns 400 without closing callback", func(t *testing.T) {
		st := state.New()
		s := "valid-state"
		st.SetOAuthState(&s)
		h := NewOAuthCallbackHandler(st)

		req1 := httptest.NewRequest(http.MethodGet, "/?state=valid-state", nil)
		rec1 := httptest.NewRecorder()
		h.ServeHTTP(rec1, req1)

		if rec1.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rec1.Code)
		}
		if h.Done() {
			t.Fatalf("expected Done() to remain false on missing params")
		}
		if st.GetOAuthState() == nil || *st.GetOAuthState() != "valid-state" {
			t.Fatalf("expected OAuth state to remain set for retry")
		}

		// Subsequent valid callback should succeed.
		req2 := httptest.NewRequest(http.MethodGet, "/?state=valid-state&code=retry-code", nil)
		rec2 := httptest.NewRecorder()
		h.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusOK {
			t.Fatalf("expected 200 on retry, got %d", rec2.Code)
		}
		res := <-h.Result()
		if res.Code != "retry-code" {
			t.Fatalf("expected retry-code, got %+v", res)
		}
	})
}

func TestOAuthCallbackHandler_DuplicateAndFavicon(t *testing.T) {
	st := state.New()
	s := "state-abc"
	st.SetOAuthState(&s)
	h := NewOAuthCallbackHandler(st)

	// Favicon request must not close callback or clear state.
	favReq := httptest.NewRequest(http.MethodGet, "/favicon.ico", nil)
	favRec := httptest.NewRecorder()
	h.ServeHTTP(favRec, favReq)
	if favRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for favicon, got %d", favRec.Code)
	}
	if h.Done() {
		t.Fatalf("favicon request must not close callback")
	}
	if st.GetOAuthState() == nil {
		t.Fatalf("favicon request must not clear OAuth state")
	}

	// First valid callback.
	req1 := httptest.NewRequest(http.MethodGet, "/?state=state-abc&code=first-code", nil)
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec1.Code)
	}

	// Duplicate callback returns 200 "Callback already processed".
	req2 := httptest.NewRequest(http.MethodGet, "/?state=state-abc&code=second-code", nil)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 on duplicate, got %d", rec2.Code)
	}
	if !strings.Contains(rec2.Body.String(), "Callback already processed") {
		t.Fatalf("unexpected duplicate body: %s", rec2.Body.String())
	}

	res := <-h.Result()
	if res.Code != "first-code" {
		t.Fatalf("expected first-code, got %q", res.Code)
	}
}

func TestEnsureCredentialsFile(t *testing.T) {
	installedJSON := `{"installed":{"client_id":"id-1","client_secret":"sec-1","auth_uri":"https://accounts.google.com/o/oauth2/auth","token_uri":"https://oauth2.googleapis.com/token","redirect_uris":["http://localhost"]}}`
	webJSON := `{"web":{"client_id":"id-2","client_secret":"sec-2","auth_uri":"https://accounts.google.com/o/oauth2/auth","token_uri":"https://oauth2.googleapis.com/token","redirect_uris":["http://localhost:8767/"]}}`

	t.Run("desktop and web JSON files parse with google.ConfigFromJSON", func(t *testing.T) {
		for _, payload := range []string{installedJSON, webJSON} {
			mgr, cfg, _ := newTestManager(t)
			t.Setenv("GOOGLE_CREDENTIALS", "")
			if err := os.WriteFile(cfg.CredentialsFile, []byte(payload), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := mgr.EnsureCredentialsFile()
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != cfg.CredentialsFile {
				t.Fatalf("expected %s, got %s", cfg.CredentialsFile, got)
			}
			data, _ := os.ReadFile(got)
			oauthCfg, err := google.ConfigFromJSON(data, cfg.Scopes...)
			if err != nil {
				t.Fatalf("google.ConfigFromJSON failed: %v", err)
			}
			if oauthCfg.ClientID == "" {
				t.Fatalf("expected non-empty ClientID")
			}
		}
	})

	t.Run("empty file on disk returns empty credentials error", func(t *testing.T) {
		mgr, cfg, _ := newTestManager(t)
		t.Setenv("GOOGLE_CREDENTIALS", installedJSON)
		if err := os.WriteFile(cfg.CredentialsFile, []byte("   \n\t "), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := mgr.EnsureCredentialsFile()
		if !errors.Is(err, errEmptyCredentials) {
			t.Fatalf("expected errEmptyCredentials, got %v", err)
		}
	})

	t.Run("GOOGLE_CREDENTIALS env var fallback writes file", func(t *testing.T) {
		mgr, cfg, _ := newTestManager(t)
		t.Setenv("GOOGLE_CREDENTIALS", installedJSON)

		if !mgr.HasCredentials() {
			t.Fatalf("expected HasCredentials() to be true when GOOGLE_CREDENTIALS is set")
		}
		got, err := mgr.EnsureCredentialsFile()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != cfg.CredentialsFile {
			t.Fatalf("expected %s, got %s", cfg.CredentialsFile, got)
		}
		written, err := os.ReadFile(cfg.CredentialsFile)
		if err != nil {
			t.Fatalf("expected credentials file to be written: %v", err)
		}
		if string(written) != installedJSON {
			t.Fatalf("unexpected written content: %s", string(written))
		}
	})

	t.Run("invalid GOOGLE_CREDENTIALS does not write file", func(t *testing.T) {
		mgr, cfg, _ := newTestManager(t)
		t.Setenv("GOOGLE_CREDENTIALS", "not-json")

		_, err := mgr.EnsureCredentialsFile()
		if err == nil {
			t.Fatalf("expected error for invalid GOOGLE_CREDENTIALS")
		}
		if _, statErr := os.Stat(cfg.CredentialsFile); !os.IsNotExist(statErr) {
			t.Fatalf("expected credentials file not to be created on invalid env JSON")
		}
	})
}

func TestTokenCompatibilityAndNeedsAuthSetup(t *testing.T) {
	t.Run("reads Python google-auth token format", func(t *testing.T) {
		mgr, cfg, _ := newTestManager(t)
		pyToken := map[string]any{
			"token":         "py-access-token",
			"refresh_token": "py-refresh-token",
			"token_uri":     "https://oauth2.googleapis.com/token",
			"client_id":     "cid",
			"client_secret": "csec",
			"expiry":        time.Now().UTC().Add(time.Hour).Format("2006-01-02T15:04:05.000000"),
		}
		raw, _ := json.Marshal(pyToken)
		if err := os.WriteFile(cfg.TokenFile, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if mgr.NeedsAuthSetup() {
			t.Fatalf("expected NeedsAuthSetup() == false for valid Python token.json")
		}
	})

	t.Run("reads Go oauth2.Token format", func(t *testing.T) {
		mgr, cfg, _ := newTestManager(t)
		tok := &oauth2.Token{
			AccessToken:  "go-access-token",
			TokenType:    "Bearer",
			RefreshToken: "go-refresh-token",
			Expiry:       time.Now().UTC().Add(time.Hour),
		}
		if err := saveToken(cfg.TokenFile, tok); err != nil {
			t.Fatal(err)
		}
		if mgr.NeedsAuthSetup() {
			t.Fatalf("expected NeedsAuthSetup() == false for valid Go token.json")
		}
	})

	t.Run("deletes empty token file in NeedsAuthSetup", func(t *testing.T) {
		mgr, cfg, _ := newTestManager(t)
		if err := os.WriteFile(cfg.TokenFile, []byte("   "), 0o600); err != nil {
			t.Fatal(err)
		}
		if !mgr.NeedsAuthSetup() {
			t.Fatalf("expected NeedsAuthSetup() == true for empty token")
		}
		if _, err := os.Stat(cfg.TokenFile); !os.IsNotExist(err) {
			t.Fatalf("expected empty token file to be deleted")
		}
	})

	t.Run("returns true on corrupted token file in NeedsAuthSetup", func(t *testing.T) {
		mgr, cfg, _ := newTestManager(t)
		if err := os.WriteFile(cfg.TokenFile, []byte("{corrupted"), 0o600); err != nil {
			t.Fatal(err)
		}
		if !mgr.NeedsAuthSetup() {
			t.Fatalf("expected NeedsAuthSetup() == true for corrupted token")
		}
	})
}

func TestCheckLoginStatus_ValidRefreshAndCorrupted(t *testing.T) {
	t.Run("valid token returns logged in email", func(t *testing.T) {
		mgr, cfg, _ := newTestManager(t)
		mgr.clientFactory = func(context.Context, oauth2.TokenSource) (gmail.Client, error) {
			return &mockGmailClient{email: "user@example.com"}, nil
		}
		tok := &oauth2.Token{
			AccessToken: "valid-token",
			Expiry:      time.Now().UTC().Add(time.Hour),
		}
		if err := saveToken(cfg.TokenFile, tok); err != nil {
			t.Fatal(err)
		}

		status := mgr.CheckLoginStatus(context.Background())
		if !status.LoggedIn || status.Email == nil || *status.Email != "user@example.com" {
			t.Fatalf("unexpected login status: %+v", status)
		}
	})

	t.Run("expired token refreshes and saves with 0600", func(t *testing.T) {
		mgr, cfg, _ := newTestManager(t)
		mgr.clientFactory = func(context.Context, oauth2.TokenSource) (gmail.Client, error) {
			return &mockGmailClient{email: "refreshed@example.com"}, nil
		}
		mgr.refreshFn = func(_ context.Context, tok *oauth2.Token) (*oauth2.Token, error) {
			return &oauth2.Token{
				AccessToken:  "new-access-token",
				TokenType:    "Bearer",
				RefreshToken: tok.RefreshToken,
				Expiry:       time.Now().UTC().Add(time.Hour),
			}, nil
		}

		expired := &oauth2.Token{
			AccessToken:  "old-token",
			RefreshToken: "refresh-123",
			Expiry:       time.Now().UTC().Add(-time.Hour),
		}
		if err := saveToken(cfg.TokenFile, expired); err != nil {
			t.Fatal(err)
		}

		status := mgr.CheckLoginStatus(context.Background())
		if !status.LoggedIn || status.Email == nil || *status.Email != "refreshed@example.com" {
			t.Fatalf("unexpected status after refresh: %+v", status)
		}

		info, err := os.Stat(cfg.TokenFile)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("expected token file mode 0600, got %o", info.Mode().Perm())
		}
		reloaded, err := readStoredToken(cfg.TokenFile)
		if err != nil {
			t.Fatal(err)
		}
		if reloaded.AccessToken != "new-access-token" {
			t.Fatalf("expected refreshed token saved, got %q", reloaded.AccessToken)
		}
	})

	t.Run("refresh failure deletes token file", func(t *testing.T) {
		mgr, cfg, _ := newTestManager(t)
		mgr.refreshFn = func(context.Context, *oauth2.Token) (*oauth2.Token, error) {
			return nil, errors.New("invalid_grant")
		}

		expired := &oauth2.Token{
			AccessToken:  "old-token",
			RefreshToken: "bad-refresh",
			Expiry:       time.Now().UTC().Add(-time.Hour),
		}
		if err := saveToken(cfg.TokenFile, expired); err != nil {
			t.Fatal(err)
		}

		status := mgr.CheckLoginStatus(context.Background())
		if status.LoggedIn || status.Email != nil {
			t.Fatalf("expected logged out on refresh failure, got %+v", status)
		}
		if _, err := os.Stat(cfg.TokenFile); !os.IsNotExist(err) {
			t.Fatalf("expected token file to be deleted on refresh failure")
		}
	})

	t.Run("corrupted token file is deleted", func(t *testing.T) {
		mgr, cfg, _ := newTestManager(t)
		if err := os.WriteFile(cfg.TokenFile, []byte("not-json"), 0o600); err != nil {
			t.Fatal(err)
		}

		status := mgr.CheckLoginStatus(context.Background())
		if status.LoggedIn {
			t.Fatalf("expected logged out")
		}
		if _, err := os.Stat(cfg.TokenFile); !os.IsNotExist(err) {
			t.Fatalf("expected corrupted token file to be deleted")
		}
	})
}

func TestGetGmailClient_AndSignOut_AndWebAuthStatus(t *testing.T) {
	t.Run("valid token returns client and falls back to Unknown on profile error", func(t *testing.T) {
		mgr, cfg, st := newTestManager(t)
		mgr.clientFactory = func(context.Context, oauth2.TokenSource) (gmail.Client, error) {
			return &mockGmailClient{profileErr: errors.New("api error")}, nil
		}
		tok := &oauth2.Token{
			AccessToken: "valid-token",
			Expiry:      time.Now().UTC().Add(time.Hour),
		}
		if err := saveToken(cfg.TokenFile, tok); err != nil {
			t.Fatal(err)
		}

		client, msg := mgr.GetGmailClient(context.Background())
		if client == nil || msg != "" {
			t.Fatalf("expected client and empty error, got client=%v msg=%q", client, msg)
		}
		u := st.GetCurrentUser()
		if !u.LoggedIn || u.Email == nil || *u.Email != "Unknown" {
			t.Fatalf("expected Unknown email fallback, got %+v", u)
		}
	})

	t.Run("auth in progress returns message without starting another flow", func(t *testing.T) {
		mgr, _, _ := newTestManager(t)
		mgr.authInProgress.Store(true)

		client, msg := mgr.GetGmailClient(context.Background())
		if client != nil {
			t.Fatalf("expected nil client")
		}
		if msg != "Sign-in already in progress. Please complete the authorization in your browser." {
			t.Fatalf("unexpected message: %q", msg)
		}
	})

	t.Run("missing credentials returns setup error", func(t *testing.T) {
		mgr, _, _ := newTestManager(t)
		t.Setenv("GOOGLE_CREDENTIALS", "")

		client, msg := mgr.GetGmailClient(context.Background())
		if client != nil {
			t.Fatalf("expected nil client")
		}
		if !strings.Contains(msg, "credentials.json not found or contains invalid JSON!") {
			t.Fatalf("unexpected message: %q", msg)
		}
	})

	t.Run("sign out removes token and resets state", func(t *testing.T) {
		mgr, cfg, st := newTestManager(t)
		if err := os.WriteFile(cfg.TokenFile, []byte(`{"access_token":"abc"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		st.SetCurrentUser(models.StrPtr("alice@example.com"), true)
		st.SetScanResults([]models.ScanResult{{Domain: "example.com", Count: 3}})
		st.SetDeleteScanResults([]models.DeleteScanResult{{Email: "a@b.com", Count: 2}})
		st.UpdateMarkReadStatus(func(s *models.MarkReadStatus) {
			s.MarkedCount = 10
			s.Done = true
		})
		st.UpdateDownloadStatus(func(s *models.DownloadStatus) {
			s.CSVData = models.StrPtr("message_id,body\n1,secret")
			s.Done = true
		})
		st.UpdateDeleteBulkStatus(func(s *models.DeleteBulkStatus) {
			s.DeletedCount = 5
			s.Done = true
		})
		st.UpdateArchiveStatus(func(s *models.ArchiveStatus) {
			s.ArchivedCount = 4
			s.Done = true
		})
		st.UpdateLabelOperationStatus(func(s *models.LabelOperationStatus) {
			s.AffectedCount = 3
			s.Done = true
		})
		st.UpdateImportantStatus(func(s *models.ImportantStatus) {
			s.AffectedCount = 2
			s.Done = true
		})

		res := mgr.SignOut()
		if !res.Success || !res.ResultsCleared || res.Message != "Signed out successfully" {
			t.Fatalf("unexpected sign out result: %+v", res)
		}
		if _, err := os.Stat(cfg.TokenFile); !os.IsNotExist(err) {
			t.Fatalf("expected token file to be removed")
		}
		if st.GetCurrentUser().LoggedIn || st.GetCurrentUser().Email != nil {
			t.Fatalf("expected currentUser reset")
		}
		if len(st.GetScanResults()) != 0 || len(st.GetDeleteScanResults()) != 0 {
			t.Fatalf("expected scan results cleared")
		}
		if st.GetMarkReadStatus().MarkedCount != 0 || st.GetMarkReadStatus().Done {
			t.Fatalf("expected markRead status reset")
		}
		if st.GetDownloadCSV() != nil || st.GetDownloadStatus().Done {
			t.Fatalf("expected download CSV and status cleared")
		}
		if st.GetDeleteBulkStatus().DeletedCount != 0 || st.GetArchiveStatus().ArchivedCount != 0 ||
			st.GetLabelOperationStatus().AffectedCount != 0 || st.GetImportantStatus().AffectedCount != 0 {
			t.Fatalf("expected all operation statuses cleared on sign out")
		}
	})

	t.Run("sign out cancels pending OAuth flow and releases authInProgress", func(t *testing.T) {
		mgr, cfg, st := newTestManager(t)
		cfg.OAuthPort = 0 // ephemeral port
		cfg.WebAuth = true
		validCreds := `{"installed":{"client_id":"test-id","client_secret":"test-secret","auth_uri":"https://accounts.google.com/o/oauth2/auth","token_uri":"https://oauth2.googleapis.com/token","redirect_uris":["http://localhost"]}}`
		if err := os.WriteFile(cfg.CredentialsFile, []byte(validCreds), 0o600); err != nil {
			t.Fatal(err)
		}

		client, msg := mgr.GetGmailClient(context.Background())
		if client != nil || !strings.Contains(msg, "Sign-in started") {
			t.Fatalf("expected sign-in started, got client=%v msg=%q", client, msg)
		}

		// Wait briefly for the OAuth goroutine to bind and publish state.
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && st.GetOAuthState() == nil {
			time.Sleep(10 * time.Millisecond)
		}
		if !mgr.authInProgress.Load() {
			t.Fatalf("expected authInProgress to be true while OAuth is pending")
		}

		// SignOut must cancel the pending OAuth flow and wait for it to finish.
		res := mgr.SignOut()
		if !res.Success {
			t.Fatalf("expected SignOut success, got %+v", res)
		}
		if mgr.authInProgress.Load() {
			t.Fatalf("expected authInProgress to be false after SignOut")
		}
		if st.GetOAuthState() != nil || st.GetPendingAuthURL() != nil {
			t.Fatalf("expected OAuth state and pending URL cleared after SignOut")
		}
	})

	t.Run("web auth status reflects settings and pending URL", func(t *testing.T) {
		mgr, cfg, st := newTestManager(t)
		t.Setenv("GOOGLE_CREDENTIALS", "")
		cfg.WebAuth = true
		pending := "https://accounts.google.com/o/oauth2/auth?state=abc"
		st.SetPendingAuthURL(&pending)

		ws := mgr.GetWebAuthStatus()
		if !ws.NeedsSetup || !ws.WebAuthMode || ws.HasCredentials {
			t.Fatalf("unexpected web auth status: %+v", ws)
		}
		if ws.PendingAuthURL == nil || *ws.PendingAuthURL != pending {
			t.Fatalf("expected pending URL %q, got %v", pending, ws.PendingAuthURL)
		}
	})
}
