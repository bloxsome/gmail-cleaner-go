package config

import (
	"os"
	"path/filepath"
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
