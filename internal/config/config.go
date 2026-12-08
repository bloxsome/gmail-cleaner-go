package config

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// DefaultScopes are the minimal Gmail OAuth scopes requested by the application.
var DefaultScopes = []string{
	"https://www.googleapis.com/auth/gmail.readonly",
	"https://www.googleapis.com/auth/gmail.modify",
}

// Settings holds application configuration loaded from environment variables and .env.
type Settings struct {
	AppName           string
	AppVersion        string
	Debug             bool
	BindHost          string
	Port              int
	PortExplicit      bool
	OAuthPort         int
	OAuthExternalPort *int
	WebAuth           bool
	OAuthHost         string
	AllowedHosts      []string
	AuthToken         string
	CredentialsFile   string
	TokenFile         string
	Scopes            []string
}

// Load reads optional .env file values (without overriding existing environment
// variables) and constructs validated Settings.
func Load() (*Settings, error) {
	loadDotEnv(".env")
	return LoadFromEnv("/app/data")
}

// LoadFromEnv constructs Settings from the current environment, applying Docker
// dataDir containment for TokenFile if dataDir exists and is a directory.
func LoadFromEnv(dataDir string) (*Settings, error) {
	s := &Settings{
		AppName:         envOrDefault("APP_NAME", "Gmail Cleaner"),
		AppVersion:      envOrDefault("APP_VERSION", "1.0.0"),
		Debug:           parseBool(os.Getenv("DEBUG")),
		BindHost:        envOrDefault("BIND_HOST", "127.0.0.1"),
		Port:            8766,
		OAuthPort:       8767,
		WebAuth:         parseBool(os.Getenv("WEB_AUTH")),
		OAuthHost:       envOrDefault("OAUTH_HOST", "localhost"),
		AuthToken:       strings.TrimSpace(os.Getenv("AUTH_TOKEN")),
		CredentialsFile: envOrDefault("CREDENTIALS_FILE", "credentials.json"),
		TokenFile:       envOrDefault("TOKEN_FILE", "token.json"),
		Scopes:          append([]string(nil), DefaultScopes...),
	}

	if raw := strings.TrimSpace(os.Getenv("ALLOWED_HOSTS")); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			if h := strings.TrimSpace(part); h != "" {
				s.AllowedHosts = append(s.AllowedHosts, h)
			}
		}
	}

	if raw, ok := os.LookupEnv("PORT"); ok && strings.TrimSpace(raw) != "" {
		port, err := parsePort(raw, "PORT")
		if err != nil {
			return nil, err
		}
		s.Port = port
		s.PortExplicit = true
	}

	if raw, ok := os.LookupEnv("OAUTH_PORT"); ok && strings.TrimSpace(raw) != "" {
		port, err := parsePort(raw, "OAUTH_PORT")
		if err != nil {
			return nil, err
		}
		s.OAuthPort = port
	}

	if raw, ok := os.LookupEnv("OAUTH_EXTERNAL_PORT"); ok && strings.TrimSpace(raw) != "" {
		port, err := parsePort(raw, "OAUTH_EXTERNAL_PORT")
		if err != nil {
			return nil, err
		}
		s.OAuthExternalPort = &port
	}

	if s.RedirectPort() != s.OAuthPort && strings.TrimSpace(s.OAuthHost) == "" {
		return nil, fmt.Errorf("OAUTH_HOST must be non-empty when OAUTH_EXTERNAL_PORT differs from OAUTH_PORT")
	}

	s.TokenFile = ResolveTokenPath(s.TokenFile, dataDir)
	return s, nil
}

// RedirectPort returns OAuthExternalPort if configured, otherwise OAuthPort.
func (s *Settings) RedirectPort() int {
	if s.OAuthExternalPort != nil {
		return *s.OAuthExternalPort
	}
	return s.OAuthPort
}

// BindAddress returns the OAuth callback server bind address.
func (s *Settings) BindAddress() string {
	if s.WebAuth {
		return "0.0.0.0"
	}
	return "127.0.0.1"
}

// IsLoopbackBind reports whether BindHost is a loopback address.
func (s *Settings) IsLoopbackBind() bool {
	switch strings.ToLower(strings.TrimSpace(s.BindHost)) {
	case "", "127.0.0.1", "localhost", "::1", "[::1]":
		return true
	default:
		return false
	}
}

// AllowedHostValues returns the set of permitted HTTP Host header values (lowercased).
func (s *Settings) AllowedHostValues() map[string]bool {
	allowed := make(map[string]bool)
	portStr := strconv.Itoa(s.Port)
	addHost := func(h string) {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			return
		}
		allowed[h] = true
		if !strings.Contains(h, ":") {
			allowed[h+":"+portStr] = true
		}
	}
	addHost("localhost")
	addHost("127.0.0.1")
	allowed["[::1]"] = true
	allowed["[::1]:"+portStr] = true
	if s.OAuthHost != "" {
		addHost(s.OAuthHost)
	}
	if !s.IsLoopbackBind() && s.BindHost != "0.0.0.0" && s.BindHost != "::" {
		addHost(s.BindHost)
	}
	for _, h := range s.AllowedHosts {
		addHost(h)
	}
	return allowed
}

// ResolveTokenPath enforces Docker /app/data persistence and path-traversal
// containment when dataDir exists and is a directory.
func ResolveTokenPath(tokenFile, dataDir string) string {
	if dataDir == "" {
		return tokenFile
	}
	info, err := os.Stat(dataDir)
	if err != nil || !info.IsDir() {
		return tokenFile
	}

	baseDir, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		baseDir, err = filepath.Abs(dataDir)
		if err != nil {
			return tokenFile
		}
	}
	baseDir = filepath.Clean(baseDir)

	var candidate string
	if filepath.IsAbs(tokenFile) {
		candidate = tokenFile
	} else {
		candidate = filepath.Join(baseDir, tokenFile)
	}

	resolved := resolvePathBestEffort(candidate)
	prefix := baseDir + string(filepath.Separator)

	unsafe := !strings.HasPrefix(resolved, prefix) || resolved == baseDir
	if !unsafe {
		if st, statErr := os.Stat(resolved); statErr == nil && st.IsDir() {
			unsafe = true
		}
	}

	if unsafe {
		name := filepath.Base(tokenFile)
		if name == "" || name == "." || name == string(filepath.Separator) {
			name = "token.json"
		}
		return filepath.Join(baseDir, name)
	}
	return resolved
}

func resolvePathBestEffort(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(real)
	}
	// If the target file doesn't exist yet, resolve its parent directory symlinks.
	dir := filepath.Dir(abs)
	base := filepath.Base(abs)
	if realDir, err := filepath.EvalSymlinks(dir); err == nil {
		return filepath.Clean(filepath.Join(realDir, base))
	}
	return filepath.Clean(abs)
}

func envOrDefault(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func parseBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1", "yes", "on":
		return true
	default:
		return false
	}
}

func parsePort(raw, name string) (int, error) {
	p, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || p < 1 || p > 65535 {
		return 0, fmt.Errorf("%s must be an integer between 1 and 65535, got %q", name, raw)
	}
	return p, nil
}

func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		val := strings.TrimSpace(line[idx+1:])
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, val)
		}
	}
}
