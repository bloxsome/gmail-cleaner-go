package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/bloxsome/gmail-cleaner-go/internal/config"
	"github.com/bloxsome/gmail-cleaner-go/internal/gmail"
)

const (
	sessionCookieName = "gmail_cleaner_session"
	csrfHeaderName    = "X-CSRF-Token"
	sessionTTL        = 24 * time.Hour
	maxSessions       = 64
	maxSenders        = 500
	maxSenderLen      = 320
)

type sessionEntry struct {
	csrfToken string
	expiresAt time.Time
}

type sessionStore struct {
	mu       sync.RWMutex
	sessions map[string]sessionEntry
}

func newSessionStore() *sessionStore {
	return &sessionStore{
		sessions: make(map[string]sessionEntry),
	}
}

func (st *sessionStore) create() (sessionID, csrfToken string, err error) {
	sid, err := randomToken(32)
	if err != nil {
		return "", "", err
	}
	csrf, err := randomToken(32)
	if err != nil {
		return "", "", err
	}

	now := time.Now()
	st.mu.Lock()
	defer st.mu.Unlock()

	// Evict expired sessions and cap total sessions.
	for k, v := range st.sessions {
		if now.After(v.expiresAt) {
			delete(st.sessions, k)
		}
	}
	if len(st.sessions) >= maxSessions {
		for k := range st.sessions {
			delete(st.sessions, k)
			if len(st.sessions) < maxSessions {
				break
			}
		}
	}

	st.sessions[sid] = sessionEntry{
		csrfToken: csrf,
		expiresAt: now.Add(sessionTTL),
	}
	return sid, csrf, nil
}

func (st *sessionStore) get(sessionID string) (sessionEntry, bool) {
	if sessionID == "" {
		return sessionEntry{}, false
	}
	st.mu.RLock()
	entry, ok := st.sessions[sessionID]
	st.mu.RUnlock()
	if !ok {
		return sessionEntry{}, false
	}
	if time.Now().After(entry.expiresAt) {
		st.mu.Lock()
		delete(st.sessions, sessionID)
		st.mu.Unlock()
		return sessionEntry{}, false
	}
	return entry, true
}

func (st *sessionStore) delete(sessionID string) {
	if sessionID == "" {
		return
	}
	st.mu.Lock()
	delete(st.sessions, sessionID)
	st.mu.Unlock()
}

func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

type sessionContextKey struct{}

func sessionIDFromContext(ctx context.Context) string {
	v, _ := ctx.Value(sessionContextKey{}).(string)
	return v
}

func (s *Server) setSecurityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy",
		"default-src 'self'; "+
			"script-src 'self' 'unsafe-inline' https://cdn.jsdelivr.net; "+
			"style-src 'self' 'unsafe-inline' https://cdn.jsdelivr.net https://fonts.googleapis.com; "+
			"font-src 'self' https://fonts.gstatic.com; "+
			"img-src 'self' data:; "+
			"connect-src 'self'; "+
			"frame-ancestors 'none'; "+
			"base-uri 'self'; "+
			"object-src 'none'; "+
			"form-action 'self'",
	)
}

func (s *Server) allowedHosts() map[string]bool {
	if s.cfg != nil {
		return s.cfg.AllowedHostValues()
	}
	def := &config.Settings{Port: 8766, BindHost: "127.0.0.1", OAuthHost: "localhost"}
	return def.AllowedHostValues()
}

func (s *Server) isAllowedHost(host string) bool {
	if host == "" {
		return false
	}
	allowed := s.allowedHosts()
	return allowed[strings.ToLower(strings.TrimSpace(host))]
}

func (s *Server) hasValidBearerToken(r *http.Request) bool {
	if s.cfg == nil || s.cfg.AuthToken == "" {
		return false
	}
	authz := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(authz, prefix) {
		return false
	}
	got := strings.TrimSpace(authz[len(prefix):])
	return subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.AuthToken)) == 1
}

func (s *Server) hasValidQueryToken(r *http.Request) bool {
	if s.cfg == nil || s.cfg.AuthToken == "" {
		return false
	}
	got := r.URL.Query().Get("token")
	if got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.AuthToken)) == 1
}

func (s *Server) securityMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.setSecurityHeaders(w)

		// 1. Host header allowlist (blocks DNS rebinding).
		if !s.isAllowedHost(r.Host) {
			writeError(w, http.StatusForbidden, "Forbidden host")
			return
		}

		// 2. API protection: session/bearer auth + CSRF + Origin/Sec-Fetch-Site + Content-Type.
		if strings.HasPrefix(r.URL.Path, "/api/") {
			bearerOK := s.hasValidBearerToken(r)
			var sid string
			var entry sessionEntry
			var hasSession bool

			if !bearerOK {
				if c, err := r.Cookie(sessionCookieName); err == nil {
					if e, ok := s.sessions.get(c.Value); ok {
						sid = c.Value
						entry = e
						hasSession = true
					}
				}
				if !hasSession {
					writeError(w, http.StatusUnauthorized, "Authentication required")
					return
				}
			}

			if isStateChangingMethod(r.Method) {
				// Validate Sec-Fetch-Site when sent by browsers.
				if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" && sfs != "same-origin" && sfs != "none" {
					writeError(w, http.StatusForbidden, "Cross-site request blocked")
					return
				}

				// Validate Origin (or Referer fallback) when present.
				if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
					u, err := url.Parse(origin)
					if err != nil || !s.isAllowedHost(u.Host) {
						writeError(w, http.StatusForbidden, "Invalid request origin")
						return
					}
				} else if referer := strings.TrimSpace(r.Header.Get("Referer")); referer != "" {
					u, err := url.Parse(referer)
					if err != nil || !s.isAllowedHost(u.Host) {
						writeError(w, http.StatusForbidden, "Invalid request referer")
						return
					}
				}

				// Validate session-bound CSRF token (unless authenticated via explicit Bearer token).
				if !bearerOK {
					gotCSRF := r.Header.Get(csrfHeaderName)
					if subtle.ConstantTimeCompare([]byte(gotCSRF), []byte(entry.csrfToken)) != 1 {
						writeError(w, http.StatusForbidden, "Invalid or missing CSRF token")
						return
					}
				}

				// Require application/json on JSON-body POST endpoints.
				if requiresJSONContentType(r.Method, r.URL.Path) {
					ct := r.Header.Get("Content-Type")
					mediaType, _, err := mime.ParseMediaType(ct)
					if err != nil || mediaType != "application/json" {
						writeError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
						return
					}
				}
			}

			if sid != "" {
				r = r.WithContext(context.WithValue(r.Context(), sessionContextKey{}, sid))
			}
		}

		next.ServeHTTP(w, r)
	})
}

func isStateChangingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func requiresJSONContentType(method, path string) bool {
	if method != http.MethodPost {
		return false
	}
	switch path {
	case "/api/sign-in", "/api/sign-out":
		return false
	default:
		return true
	}
}

func (s *Server) ensureSession(w http.ResponseWriter, r *http.Request) (sessionID, csrfToken string, ok bool) {
	if c, err := r.Cookie(sessionCookieName); err == nil {
		if entry, exists := s.sessions.get(c.Value); exists {
			return c.Value, entry.csrfToken, true
		}
	}

	// If AUTH_TOKEN is configured, require it before issuing a new browser session.
	if s.cfg != nil && s.cfg.AuthToken != "" {
		if !s.hasValidBearerToken(r) && !s.hasValidQueryToken(r) {
			writeError(w, http.StatusUnauthorized, "Authentication required")
			return "", "", false
		}
	}

	sid, csrf, err := s.sessions.create()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to initialize session")
		return "", "", false
	}

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    sid,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
	return sid, csrf, true
}

func validateSenders(senders []string, requireNonEmpty bool) ([]string, error) {
	if requireNonEmpty && len(senders) == 0 {
		return nil, fmt.Errorf("At least one sender is required")
	}
	if len(senders) > maxSenders {
		return nil, fmt.Errorf("Too many senders: maximum is %d", maxSenders)
	}
	cleaned := make([]string, 0, len(senders))
	for _, sender := range senders {
		trimmed := strings.TrimSpace(sender)
		if len(trimmed) > maxSenderLen {
			return nil, fmt.Errorf("Sender value exceeds maximum length of %d characters", maxSenderLen)
		}
		if !gmail.ValidateSender(trimmed) {
			return nil, fmt.Errorf("Invalid sender format: must be a valid email address or domain")
		}
		cleaned = append(cleaned, trimmed)
	}
	return cleaned, nil
}

func (s *Server) tryStartOp(name string) (release func(), ok bool) {
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	if s.activeOps[name] {
		return nil, false
	}
	s.activeOps[name] = true
	return func() {
		s.opsMu.Lock()
		delete(s.activeOps, name)
		s.opsMu.Unlock()
	}, true
}
