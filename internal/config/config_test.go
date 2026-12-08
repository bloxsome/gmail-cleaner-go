package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func clearConfigEnv(t *testing.T) {
	t.Helper()
	keys := []string{
		"APP_NAME",
		"APP_VERSION",
		"DEBUG",
		"BIND_HOST",
		"PORT",
		"OAUTH_PORT",
		"OAUTH_EXTERNAL_PORT",
		"WEB_AUTH",
		"OAUTH_HOST",
		"ALLOWED_HOSTS",
		"AUTH_TOKEN",
		"CREDENTIALS_FILE",
		"TOKEN_FILE",
	}
	for _, k := range keys {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
}

func TestLoadFromEnv_Defaults(t *testing.T) {
	clearConfigEnv(t)

	s, err := LoadFromEnv(filepath.Join(t.TempDir(), "nonexistent-data"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if s.AppName != "Gmail Cleaner" {
		t.Fatalf("expected default AppName, got %q", s.AppName)
	}
	if s.AppVersion != "1.0.0" {
		t.Fatalf("expected default AppVersion, got %q", s.AppVersion)
	}
	if s.Debug {
		t.Fatalf("expected Debug=false")
	}
	if s.Port != 8766 || s.PortExplicit {
		t.Fatalf("expected default Port=8766 PortExplicit=false, got %d %v", s.Port, s.PortExplicit)
	}
	if s.OAuthPort != 8767 || s.OAuthExternalPort != nil || s.RedirectPort() != 8767 {
		t.Fatalf("unexpected OAuth port defaults: port=%d ext=%v redirect=%d", s.OAuthPort, s.OAuthExternalPort, s.RedirectPort())
	}
	if s.BindHost != "127.0.0.1" || !s.IsLoopbackBind() {
		t.Fatalf("expected default BindHost=127.0.0.1, got %q", s.BindHost)
	}
	if s.WebAuth || s.BindAddress() != "127.0.0.1" {
		t.Fatalf("expected WebAuth=false and BindAddress=127.0.0.1, got %v %q", s.WebAuth, s.BindAddress())
	}
	if s.OAuthHost != "localhost" {
		t.Fatalf("expected OAuthHost=localhost, got %q", s.OAuthHost)
	}
	if s.CredentialsFile != "credentials.json" || s.TokenFile != "token.json" {
		t.Fatalf("unexpected file defaults: creds=%q token=%q", s.CredentialsFile, s.TokenFile)
	}
	if len(s.Scopes) != 2 {
		t.Fatalf("expected 2 minimal Gmail scopes, got %d", len(s.Scopes))
	}
}

func TestLoadFromEnv_CustomEnvParsing(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("APP_NAME", "Custom Cleaner")
	t.Setenv("DEBUG", "true")
	t.Setenv("PORT", "9000")
	t.Setenv("OAUTH_PORT", "9001")
	t.Setenv("OAUTH_EXTERNAL_PORT", "19001")
	t.Setenv("WEB_AUTH", "1")
	t.Setenv("OAUTH_HOST", "example.local")
	t.Setenv("CREDENTIALS_FILE", "/tmp/my-creds.json")
	t.Setenv("TOKEN_FILE", "custom-token.json")

	s, err := LoadFromEnv(filepath.Join(t.TempDir(), "no-data-dir"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if s.AppName != "Custom Cleaner" || !s.Debug {
		t.Fatalf("unexpected app/debug: %q %v", s.AppName, s.Debug)
	}
	if s.Port != 9000 || !s.PortExplicit {
		t.Fatalf("expected Port=9000 PortExplicit=true, got %d %v", s.Port, s.PortExplicit)
	}
	if s.OAuthPort != 9001 || s.RedirectPort() != 19001 {
		t.Fatalf("expected OAuthPort=9001 RedirectPort=19001, got %d %d", s.OAuthPort, s.RedirectPort())
	}
	if !s.WebAuth || s.BindAddress() != "0.0.0.0" {
		t.Fatalf("expected WebAuth=true and BindAddress=0.0.0.0, got %v %q", s.WebAuth, s.BindAddress())
	}
	if s.OAuthHost != "example.local" {
		t.Fatalf("expected OAuthHost=example.local, got %q", s.OAuthHost)
	}
}

func TestLoadFromEnv_PortValidation(t *testing.T) {
	cases := []struct {
		name string
		env  string
		val  string
	}{
		{"PORT zero", "PORT", "0"},
		{"PORT too high", "PORT", "65536"},
		{"PORT non-numeric", "PORT", "abc"},
		{"OAUTH_PORT negative", "OAUTH_PORT", "-5"},
		{"OAUTH_EXTERNAL_PORT too high", "OAUTH_EXTERNAL_PORT", "70000"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)
			t.Setenv(tc.env, tc.val)
			if _, err := LoadFromEnv(""); err == nil {
				t.Fatalf("expected validation error for %s=%s", tc.env, tc.val)
			}
		})
	}
}

func TestResolveTokenPath_DockerDataDirContainment(t *testing.T) {
	dataDir := t.TempDir()
	realDataDir, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		realDataDir = dataDir
	}

	t.Run("relative filename resolves inside dataDir", func(t *testing.T) {
		got := ResolveTokenPath("token.json", dataDir)
		want := filepath.Join(realDataDir, "token.json")
		if got != want {
			t.Fatalf("expected %q, got %q", want, got)
		}
	})

	t.Run("relative path traversal is contained to dataDir basename", func(t *testing.T) {
		got := ResolveTokenPath("../../etc/passwd", dataDir)
		want := filepath.Join(realDataDir, "passwd")
		if got != want {
			t.Fatalf("expected %q, got %q", want, got)
		}
	})

	t.Run("absolute path outside dataDir is contained to dataDir basename", func(t *testing.T) {
		got := ResolveTokenPath("/tmp/outside-token.json", dataDir)
		want := filepath.Join(realDataDir, "outside-token.json")
		if got != want {
			t.Fatalf("expected %q, got %q", want, got)
		}
	})

	t.Run("absolute path inside dataDir is preserved", func(t *testing.T) {
		inside := filepath.Join(realDataDir, "sub", "my-token.json")
		got := ResolveTokenPath(inside, dataDir)
		if got != inside {
			t.Fatalf("expected %q, got %q", inside, got)
		}
	})

	t.Run("directory target falls back to safe filename inside dataDir", func(t *testing.T) {
		got := ResolveTokenPath(".", dataDir)
		want := filepath.Join(realDataDir, "token.json")
		if got != want {
			t.Fatalf("expected %q, got %q", want, got)
		}
	})

	t.Run("non-existent dataDir returns tokenFile unchanged", func(t *testing.T) {
		got := ResolveTokenPath("token.json", filepath.Join(dataDir, "does-not-exist"))
		if got != "token.json" {
			t.Fatalf("expected token.json, got %q", got)
		}
	})
}

func TestSettings_IsLoopbackBind(t *testing.T) {
	cases := []struct {
		host string
		want bool
	}{
		{"", true},
		{"127.0.0.1", true},
		{" 127.0.0.1 ", true},
		{"localhost", true},
		{"LOCALHOST", true},
		{"::1", true},
		{"[::1]", true},
		{"0.0.0.0", false},
		{"::", false},
		{"192.168.1.20", false},
		{"cleaner.local", false},
	}

	for _, tc := range cases {
		s := &Settings{BindHost: tc.host}
		if got := s.IsLoopbackBind(); got != tc.want {
			t.Errorf("IsLoopbackBind(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
}

func TestSettings_AllowedHostValues(t *testing.T) {
	// Default loopback configuration includes localhost, 127.0.0.1, [::1] with and without port.
	def := &Settings{
		Port:      8766,
		BindHost:  "127.0.0.1",
		OAuthHost: "localhost",
	}
	gotDef := def.AllowedHostValues()
	for _, h := range []string{"localhost", "localhost:8766", "127.0.0.1", "127.0.0.1:8766", "[::1]", "[::1]:8766"} {
		if !gotDef[h] {
			t.Errorf("expected default AllowedHostValues to include %q", h)
		}
	}
	if gotDef["0.0.0.0"] {
		t.Errorf("did not expect 0.0.0.0 in default AllowedHostValues")
	}

	// Custom bind host, OAuth host, and AllowedHosts (including explicit port and whitespace).
	custom := &Settings{
		Port:         9000,
		BindHost:     "192.168.1.50",
		OAuthHost:    "Cleaner.Local",
		AllowedHosts: []string{"App.Example.com", "proxy.local:8080", "  "},
	}
	gotCustom := custom.AllowedHostValues()
	for _, h := range []string{
		"192.168.1.50", "192.168.1.50:9000",
		"cleaner.local", "cleaner.local:9000",
		"app.example.com", "app.example.com:9000",
		"proxy.local:8080",
	} {
		if !gotCustom[h] {
			t.Errorf("expected custom AllowedHostValues to include %q", h)
		}
	}
	if gotCustom["proxy.local:8080:9000"] {
		t.Errorf("did not expect port appended to host that already contains a port")
	}

	// Wildcard bind hosts (0.0.0.0, ::) are not added to AllowedHostValues.
	for _, wildcard := range []string{"0.0.0.0", "::"} {
		w := &Settings{Port: 8766, BindHost: wildcard, OAuthHost: "localhost"}
		if w.AllowedHostValues()[wildcard] {
			t.Errorf("wildcard BindHost %q must not be included in AllowedHostValues", wildcard)
		}
	}
}

func TestLoadFromEnv_SecurityEnvVars(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("AUTH_TOKEN", "  super-secret-token  ")
	t.Setenv("ALLOWED_HOSTS", " app.local, , proxy.local:8443 , ")
	t.Setenv("BIND_HOST", "0.0.0.0")

	s, err := LoadFromEnv(filepath.Join(t.TempDir(), "no-data"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if s.AuthToken != "super-secret-token" {
		t.Errorf("expected trimmed AuthToken, got %q", s.AuthToken)
	}
	wantHosts := []string{"app.local", "proxy.local:8443"}
	if !reflect.DeepEqual(s.AllowedHosts, wantHosts) {
		t.Errorf("AllowedHosts = %v, want %v", s.AllowedHosts, wantHosts)
	}
	if s.BindHost != "0.0.0.0" || s.IsLoopbackBind() {
		t.Errorf("expected non-loopback BindHost=0.0.0.0, got %q (loopback=%v)", s.BindHost, s.IsLoopbackBind())
	}
}

func TestLoadDotEnv(t *testing.T) {
	// Missing file is a silent no-op.
	loadDotEnv(filepath.Join(t.TempDir(), "missing.env"))

	envKeys := []string{
		"DOTENV_TEST_PLAIN",
		"DOTENV_TEST_DOUBLE",
		"DOTENV_TEST_SINGLE",
		"DOTENV_TEST_EXISTING",
	}
	for _, k := range envKeys {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
	t.Setenv("DOTENV_TEST_EXISTING", "from_env")

	envPath := filepath.Join(t.TempDir(), ".env")
	content := strings.Join([]string{
		"# comment line",
		"",
		"INVALID_LINE_WITHOUT_EQUALS",
		"=missing_key",
		"DOTENV_TEST_PLAIN = plain_value",
		`DOTENV_TEST_DOUBLE="hello world"`,
		"DOTENV_TEST_SINGLE='single value'",
		"DOTENV_TEST_EXISTING=from_file",
	}, "\n") + "\n"
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write temp .env: %v", err)
	}

	loadDotEnv(envPath)

	if got := os.Getenv("DOTENV_TEST_PLAIN"); got != "plain_value" {
		t.Errorf("DOTENV_TEST_PLAIN = %q, want plain_value", got)
	}
	if got := os.Getenv("DOTENV_TEST_DOUBLE"); got != "hello world" {
		t.Errorf("DOTENV_TEST_DOUBLE = %q, want %q", got, "hello world")
	}
	if got := os.Getenv("DOTENV_TEST_SINGLE"); got != "single value" {
		t.Errorf("DOTENV_TEST_SINGLE = %q, want %q", got, "single value")
	}
	if got := os.Getenv("DOTENV_TEST_EXISTING"); got != "from_env" {
		t.Errorf("existing env var should not be overwritten: got %q, want from_env", got)
	}
}
