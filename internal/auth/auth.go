package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	gmailv1 "google.golang.org/api/gmail/v1"
	"google.golang.org/api/option"

	"github.com/bloxsome/gmail-cleaner-go/internal/config"
	"github.com/bloxsome/gmail-cleaner-go/internal/gmail"
	"github.com/bloxsome/gmail-cleaner-go/internal/models"
	"github.com/bloxsome/gmail-cleaner-go/internal/state"
)

const (
	oauthCallbackTimeout = 300 * time.Second
	oauthShutdownTimeout = 5 * time.Second
)

var (
	errEmptyCredentials = errors.New("credentials.json file is empty! Please check your credentials.json file and ensure it contains valid OAuth credentials.")
	errNoCredentials    = errors.New("credentials.json not found or contains invalid JSON! Please check your credentials.json file and follow setup instructions.")
)

// ClientFactory constructs a gmail.Client from an OAuth2 TokenSource.
type ClientFactory func(ctx context.Context, ts oauth2.TokenSource) (gmail.Client, error)

// Manager coordinates OAuth2 authentication, token persistence, and Gmail client creation.
type Manager struct {
	cfg            *config.Settings
	state          *state.AppState
	authInProgress atomic.Bool
	oauthMu        sync.Mutex
	oauthCancel    context.CancelFunc
	oauthDone      chan struct{}
	clientFactory  ClientFactory
	openBrowser    func(string) error
	refreshFn      func(ctx context.Context, tok *oauth2.Token) (*oauth2.Token, error)
}

// NewManager creates an auth Manager with default Gmail API client construction and browser opener.
func NewManager(cfg *config.Settings, st *state.AppState) *Manager {
	return &Manager{
		cfg:   cfg,
		state: st,
		clientFactory: func(ctx context.Context, ts oauth2.TokenSource) (gmail.Client, error) {
			svc, err := gmailv1.NewService(ctx, option.WithTokenSource(ts))
			if err != nil {
				return nil, err
			}
			return gmail.NewGoogleClient(svc), nil
		},
		openBrowser: defaultOpenBrowser,
	}
}

// HasCredentials returns true if the credentials file exists on disk or GOOGLE_CREDENTIALS is set.
func (m *Manager) HasCredentials() bool {
	if fileExists(m.cfg.CredentialsFile) {
		return true
	}
	return os.Getenv("GOOGLE_CREDENTIALS") != ""
}

// EnsureCredentialsFile locates or materializes credentials.json and validates that it contains JSON.
// Precedence: existing file on disk first, then GOOGLE_CREDENTIALS environment variable.
func (m *Manager) EnsureCredentialsFile() (string, error) {
	if fileExists(m.cfg.CredentialsFile) {
		data, err := os.ReadFile(m.cfg.CredentialsFile)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return "", errNoCredentials
			}
			return "", fmt.Errorf("failed to read credentials file: %w", err)
		}
		trimmed := strings.TrimSpace(string(data))
		if trimmed == "" {
			return "", errEmptyCredentials
		}
		if !isValidJSONObject(trimmed) {
			return "", errNoCredentials
		}
		return m.cfg.CredentialsFile, nil
	}

	envCreds := os.Getenv("GOOGLE_CREDENTIALS")
	if envCreds != "" {
		if !isValidJSONObject(strings.TrimSpace(envCreds)) {
			log.Printf("GOOGLE_CREDENTIALS environment variable contains invalid JSON")
			return "", errNoCredentials
		}
		if err := os.WriteFile(m.cfg.CredentialsFile, []byte(envCreds), 0o600); err != nil {
			log.Printf("Failed to write credentials file: %v", err)
			return "", fmt.Errorf("failed to write credentials file: %w", err)
		}
		return m.cfg.CredentialsFile, nil
	}

	return "", errNoCredentials
}

// NeedsAuthSetup reports whether interactive OAuth authentication is required.
// Deletes an empty token file if encountered; returns true on parse error.
func (m *Manager) NeedsAuthSetup() bool {
	if !fileExists(m.cfg.TokenFile) {
		return true
	}
	if isFileEmpty(m.cfg.TokenFile) {
		log.Printf("Token file %s is empty", m.cfg.TokenFile)
		_ = os.Remove(m.cfg.TokenFile)
		return true
	}
	stored, err := readStoredToken(m.cfg.TokenFile)
	if err != nil {
		log.Printf("Failed to load credentials from token file: %v", err)
		return true
	}
	tok := stored.toOAuth2Token()
	if tok != nil && (tok.Valid() || tok.RefreshToken != "") {
		return false
	}
	return true
}

// GetWebAuthStatus returns the current authentication setup status for the frontend.
func (m *Manager) GetWebAuthStatus() models.WebAuthStatus {
	return models.WebAuthStatus{
		NeedsSetup:     m.NeedsAuthSetup(),
		WebAuthMode:    m.cfg.WebAuth,
		HasCredentials: m.HasCredentials(),
		PendingAuthURL: m.state.GetPendingAuthURL(),
	}
}

// CheckLoginStatus verifies whether the user has a valid (or refreshable) token and fetches
// their Gmail profile email without ever triggering an interactive OAuth flow.
func (m *Manager) CheckLoginStatus(ctx context.Context) models.AuthStatus {
	if fileExists(m.cfg.TokenFile) {
		if isFileEmpty(m.cfg.TokenFile) {
			log.Printf("Token file %s is empty", m.cfg.TokenFile)
			_ = os.Remove(m.cfg.TokenFile)
		} else {
			stored, err := readStoredToken(m.cfg.TokenFile)
			if err != nil {
				log.Printf("Failed to load credentials from token file: %v", err)
				_ = os.Remove(m.cfg.TokenFile)
			} else {
				tok := stored.toOAuth2Token()
				if tok != nil && !tok.Valid() && tok.RefreshToken != "" {
					tok = m.tryRefreshToken(ctx, stored, tok)
				}
				if tok != nil && tok.Valid() {
					client, err := m.newClient(ctx, oauth2.StaticTokenSource(tok))
					if err == nil {
						email, err := client.GetProfile(ctx)
						if err == nil {
							if email == "" {
								email = "Unknown"
							}
							m.state.SetCurrentUser(models.StrPtr(email), true)
							return m.state.GetCurrentUser()
						}
						log.Printf("Error fetching Gmail profile: %v", err)
					} else {
						log.Printf("Error creating Gmail client: %v", err)
					}
				}
			}
		}
	}

	m.state.SetCurrentUser(nil, false)
	return m.state.GetCurrentUser()
}

// GetGmailClient returns an authenticated Gmail Client, or starts a background OAuth flow
// and returns an empty client with a user-facing status/error message.
func (m *Manager) GetGmailClient(ctx context.Context) (gmail.Client, string) {
	var stored *storedToken
	var tok *oauth2.Token

	if fileExists(m.cfg.TokenFile) {
		if isFileEmpty(m.cfg.TokenFile) {
			log.Printf("Token file %s is empty", m.cfg.TokenFile)
			_ = os.Remove(m.cfg.TokenFile)
		} else {
			var err error
			stored, err = readStoredToken(m.cfg.TokenFile)
			if err != nil {
				log.Printf("Failed to load credentials from token file: %v", err)
				_ = os.Remove(m.cfg.TokenFile)
			} else {
				tok = stored.toOAuth2Token()
			}
		}
	}

	if tok != nil && !tok.Valid() && tok.RefreshToken != "" {
		tok = m.tryRefreshToken(ctx, stored, tok)
	}

	if tok == nil || !tok.Valid() {
		if m.authInProgress.Load() {
			return nil, "Sign-in already in progress. Please complete the authorization in your browser."
		}

		credsPath, err := m.EnsureCredentialsFile()
		if err != nil {
			if errors.Is(err, errEmptyCredentials) {
				return nil, errEmptyCredentials.Error()
			}
			return nil, errNoCredentials.Error()
		}

		if !m.authInProgress.CompareAndSwap(false, true) {
			return nil, "Sign-in already in progress. Please complete the authorization in your browser."
		}

		oauthCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		m.oauthMu.Lock()
		m.oauthCancel = cancel
		m.oauthDone = done
		m.oauthMu.Unlock()

		go m.runOAuthFlow(oauthCtx, credsPath, done)
		return nil, "Sign-in started. Please complete authorization in your browser."
	}

	client, err := m.newClient(ctx, oauth2.StaticTokenSource(tok))
	if err != nil {
		log.Printf("Failed to build Gmail service: %v", err)
		return nil, fmt.Sprintf("Failed to connect to Gmail API: %v. Please try signing in again.", err)
	}

	email, err := client.GetProfile(ctx)
	if err != nil || email == "" {
		m.state.SetCurrentUser(models.StrPtr("Unknown"), true)
	} else {
		m.state.SetCurrentUser(models.StrPtr(email), true)
	}

	return client, ""
}

// CancelPendingOAuth cancels any in-flight interactive OAuth flow and waits for it to exit.
func (m *Manager) CancelPendingOAuth() {
	m.oauthMu.Lock()
	cancel := m.oauthCancel
	done := m.oauthDone
	m.oauthMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// SignOut cancels any pending OAuth flow, removes the stored token file, and resets all account-derived state.
func (m *Manager) SignOut() models.SignOutResult {
	m.CancelPendingOAuth()

	if err := os.Remove(m.cfg.TokenFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("Failed to remove token file %s: %v", m.cfg.TokenFile, err)
	}

	m.state.ResetAll()

	return models.SignOutResult{
		Success:        true,
		Message:        "Signed out successfully",
		ResultsCleared: true,
	}
}

func (m *Manager) newClient(ctx context.Context, ts oauth2.TokenSource) (gmail.Client, error) {
	if m.clientFactory != nil {
		return m.clientFactory(ctx, ts)
	}
	svc, err := gmailv1.NewService(ctx, option.WithTokenSource(ts))
	if err != nil {
		return nil, err
	}
	return gmail.NewGoogleClient(svc), nil
}

func (m *Manager) tryRefreshToken(ctx context.Context, stored *storedToken, tok *oauth2.Token) *oauth2.Token {
	var refreshed *oauth2.Token
	var err error

	if m.refreshFn != nil {
		refreshed, err = m.refreshFn(ctx, tok)
	} else {
		oauthCfg, cfgErr := m.loadOAuthConfigForRefresh(stored)
		if cfgErr != nil {
			err = cfgErr
		} else {
			refreshed, err = oauthCfg.TokenSource(ctx, tok).Token()
		}
	}

	if err != nil || refreshed == nil {
		log.Printf("Token refresh failed: %v", err)
		_ = os.Remove(m.cfg.TokenFile)
		return nil
	}

	// Preserve existing refresh token if the provider did not return a new one.
	if refreshed.RefreshToken == "" && tok.RefreshToken != "" {
		refreshed.RefreshToken = tok.RefreshToken
	}

	if ctx.Err() != nil {
		return nil
	}

	if saveErr := saveToken(m.cfg.TokenFile, refreshed); saveErr != nil {
		log.Printf("Failed to save refreshed token: %v", saveErr)
	}
	return refreshed
}

func (m *Manager) loadOAuthConfigForRefresh(stored *storedToken) (*oauth2.Config, error) {
	if credsPath, err := m.EnsureCredentialsFile(); err == nil {
		if data, readErr := os.ReadFile(credsPath); readErr == nil {
			if cfg, parseErr := google.ConfigFromJSON(data, m.cfg.Scopes...); parseErr == nil {
				return cfg, nil
			}
		}
	}

	if stored != nil && stored.ClientID != "" {
		endpoint := google.Endpoint
		if stored.TokenURI != "" {
			endpoint.TokenURL = stored.TokenURI
		}
		return &oauth2.Config{
			ClientID:     stored.ClientID,
			ClientSecret: stored.ClientSecret,
			Endpoint:     endpoint,
			Scopes:       append([]string(nil), m.cfg.Scopes...),
		}, nil
	}

	return nil, errors.New("no OAuth client configuration available to refresh token")
}

func (m *Manager) runOAuthFlow(ctx context.Context, credsPath string, done chan struct{}) {
	defer func() {
		m.authInProgress.Store(false)
		m.state.SetPendingAuthURL(nil)
		m.state.SetOAuthState(nil)
		m.oauthMu.Lock()
		if m.oauthDone == done {
			m.oauthCancel = nil
			m.oauthDone = nil
		}
		m.oauthMu.Unlock()
		close(done)
	}()

	data, err := os.ReadFile(credsPath)
	if err != nil {
		log.Printf("Failed to read credentials file %s: %v", credsPath, err)
		return
	}

	oauthCfg, err := google.ConfigFromJSON(data, m.cfg.Scopes...)
	if err != nil {
		log.Printf("Failed to parse OAuth credentials from %s: %v", credsPath, err)
		return
	}

	redirectURI := fmt.Sprintf("http://%s:%d/", m.cfg.OAuthHost, m.cfg.RedirectPort())
	oauthCfg.RedirectURL = redirectURI

	csrfState, err := generateCSRFState()
	if err != nil {
		log.Printf("Failed to generate OAuth CSRF state: %v", err)
		return
	}
	m.state.SetOAuthState(&csrfState)

	authURL := oauthCfg.AuthCodeURL(csrfState, oauth2.AccessTypeOffline, oauth2.ApprovalForce)
	if m.cfg.WebAuth {
		m.state.SetPendingAuthURL(&authURL)
	}

	handler := NewOAuthCallbackHandler(m.state)
	addr := fmt.Sprintf("%s:%d", m.cfg.BindAddress(), m.cfg.OAuthPort)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Printf("OAuth callback server failed to bind %s: %v", addr, err)
		return
	}

	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), oauthShutdownTimeout)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			log.Printf("OAuth callback server error: %v", serveErr)
		}
	}()

	log.Printf("Please visit this URL to authorize the application: %s", authURL)
	if !m.cfg.WebAuth && m.openBrowser != nil {
		if openErr := m.openBrowser(authURL); openErr != nil {
			log.Printf("Failed to open browser: %v", openErr)
		}
	}

	timer := time.NewTimer(oauthCallbackTimeout)
	defer timer.Stop()

	var result CallbackResult
	select {
	case result = <-handler.Result():
	case <-ctx.Done():
		log.Printf("OAuth authorization cancelled")
		return
	case <-timer.C:
		log.Printf("OAuth authorization timed out after %v", oauthCallbackTimeout)
		return
	}

	if result.Error != "" {
		log.Printf("OAuth callback error: %s", result.Error)
		return
	}
	if result.Code == "" {
		log.Printf("OAuth callback returned no authorization code")
		return
	}

	exchangeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	tok, err := oauthCfg.Exchange(exchangeCtx, result.Code)
	if err != nil {
		log.Printf("Failed to exchange authorization code for token: %v", err)
		return
	}
	if ctx.Err() != nil {
		log.Printf("OAuth cancelled before saving token")
		return
	}

	if err := saveToken(m.cfg.TokenFile, tok); err != nil {
		log.Printf("OAuth completed but failed to save token: %v", err)
		return
	}
	log.Printf("OAuth complete! Token saved.")
}

// CallbackResult holds the outcome delivered by OAuthCallbackHandler.
type CallbackResult struct {
	Code  string
	Error string
}

// OAuthCallbackHandler processes OAuth2 redirect callbacks with constant-time CSRF validation.
type OAuthCallbackHandler struct {
	state    *state.AppState
	mu       sync.Mutex
	done     bool
	resultCh chan CallbackResult
}

// NewOAuthCallbackHandler creates a new OAuthCallbackHandler bound to st.
func NewOAuthCallbackHandler(st *state.AppState) *OAuthCallbackHandler {
	return &OAuthCallbackHandler{
		state:    st,
		resultCh: make(chan CallbackResult, 1),
	}
}

// Result returns a channel that receives the callback outcome once completed.
func (h *OAuthCallbackHandler) Result() <-chan CallbackResult {
	return h.resultCh
}

// Done reports whether the callback has already been processed.
func (h *OAuthCallbackHandler) Done() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.done
}

// ServeHTTP validates CSRF state and extracts the authorization code or error.
func (h *OAuthCallbackHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/favicon.ico" {
		http.NotFound(w, r)
		return
	}

	h.mu.Lock()
	if h.done {
		h.mu.Unlock()
		writeHTML(w, http.StatusOK, "<html><body><h1>Callback already processed</h1><p>You can close this window.</p></body></html>")
		return
	}

	q := r.URL.Query()
	storedStatePtr := h.state.GetOAuthState()

	if storedStatePtr == nil || *storedStatePtr == "" {
		log.Printf("OAuth callback rejected: no stored state found")
		h.mu.Unlock()
		writeHTML(w, http.StatusForbidden, "<html><body><h1>Security Error</h1><p>Authentication state mismatch. Please try signing in again.</p></body></html>")
		return
	}

	stateVals, hasState := q["state"]
	var incomingState string
	if hasState && len(stateVals) > 0 {
		incomingState = stateVals[0]
	}
	if !hasState || incomingState == "" {
		log.Printf("OAuth callback rejected: missing state parameter")
		h.mu.Unlock()
		writeHTML(w, http.StatusForbidden, "<html><body><h1>Security Error</h1><p>Authentication state mismatch. Please try signing in again.</p></body></html>")
		return
	}

	if subtle.ConstantTimeCompare([]byte(incomingState), []byte(*storedStatePtr)) != 1 {
		log.Printf("OAuth callback rejected: state mismatch")
		h.mu.Unlock()
		writeHTML(w, http.StatusForbidden, "<html><body><h1>Security Error</h1><p>Authentication state mismatch. Please try signing in again.</p></body></html>")
		return
	}

	if codeVals, hasCode := q["code"]; hasCode {
		if len(codeVals) > 0 && codeVals[0] != "" {
			h.finishLocked(CallbackResult{Code: codeVals[0]})
			h.mu.Unlock()
			writeHTML(w, http.StatusOK, "<html><body><h1>Authentication successful!</h1><p>You can close this window.</p></body></html>")
			return
		}
		h.finishLocked(CallbackResult{Error: "Empty authorization code"})
		h.mu.Unlock()
		writeHTML(w, http.StatusBadRequest, "<html><body><h1>Invalid request - empty authorization code</h1><p>You can close this window.</p></body></html>")
		return
	}

	if errVals, hasErr := q["error"]; hasErr {
		if len(errVals) > 0 && errVals[0] != "" {
			errMsg := errVals[0]
			if desc := q.Get("error_description"); desc != "" {
				errMsg = errMsg + " - " + desc
			}
			h.finishLocked(CallbackResult{Error: errMsg})
			h.mu.Unlock()
			writeHTML(w, http.StatusBadRequest, "<html><body><h1>Authentication failed!</h1><p>You can close this window.</p></body></html>")
			return
		}
		h.finishLocked(CallbackResult{Error: "Empty error parameter received"})
		h.mu.Unlock()
		writeHTML(w, http.StatusBadRequest, "<html><body><h1>Invalid request - empty error parameter</h1><p>You can close this window.</p></body></html>")
		return
	}

	// Missing both code and error: return 400 without closing callback so user can retry.
	h.mu.Unlock()
	writeHTML(w, http.StatusBadRequest, "<html><body><h1>Invalid request</h1><p>You can close this window.</p></body></html>")
}

func (h *OAuthCallbackHandler) finishLocked(res CallbackResult) {
	h.state.SetOAuthState(nil)
	h.done = true
	select {
	case h.resultCh <- res:
	default:
	}
}

func writeHTML(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

// storedToken supports unmarshaling both Go oauth2.Token JSON ("access_token")
// and Python google-auth Credentials JSON ("token").
type storedToken struct {
	AccessToken  string `json:"access_token"`
	Token        string `json:"token"`
	TokenType    string `json:"token_type"`
	RefreshToken string `json:"refresh_token"`
	Expiry       string `json:"expiry"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	TokenURI     string `json:"token_uri"`
}

func (s *storedToken) toOAuth2Token() *oauth2.Token {
	if s == nil {
		return nil
	}
	access := s.AccessToken
	if access == "" {
		access = s.Token
	}
	if access == "" && s.RefreshToken == "" {
		return nil
	}
	tokenType := s.TokenType
	if tokenType == "" {
		tokenType = "Bearer"
	}
	var expiry time.Time
	if s.Expiry != "" {
		if parsed, err := parseTokenExpiry(s.Expiry); err == nil {
			expiry = parsed
		}
	}
	return &oauth2.Token{
		AccessToken:  access,
		TokenType:    tokenType,
		RefreshToken: s.RefreshToken,
		Expiry:       expiry,
	}
}

func parseTokenExpiry(raw string) (time.Time, error) {
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized expiry timestamp %q", raw)
}

func readStoredToken(path string) (*storedToken, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil, errors.New("token file is empty")
	}
	var st storedToken
	if err := json.Unmarshal([]byte(trimmed), &st); err != nil {
		return nil, err
	}
	if st.AccessToken == "" && st.Token == "" && st.RefreshToken == "" {
		return nil, errors.New("token file missing access_token/token and refresh_token")
	}
	return &st, nil
}

func saveToken(path string, tok *oauth2.Token) error {
	data, err := json.MarshalIndent(tok, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

func generateCSRFState() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func isFileEmpty(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(data)) == ""
}

func isValidJSONObject(s string) bool {
	var obj map[string]any
	return json.Unmarshal([]byte(s), &obj) == nil && obj != nil
}

func defaultOpenBrowser(rawURL string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", rawURL).Start()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL).Start()
	default:
		if _, err := exec.LookPath("xdg-open"); err == nil {
			return exec.Command("xdg-open", rawURL).Start()
		}
		return nil
	}
}
