package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// allEnvVars is every variable Load reads. isolateEnv blanks them so a test
// sees only what it sets, independent of the developer's shell. Load treats an
// empty value as unset, so t.Setenv(k, "") is equivalent to unsetting k (and is
// restored on cleanup).
var allEnvVars = []string{
	EnvPort, EnvHTTPAddr, EnvStoreDriver, EnvDatabaseURL,
	EnvLiveKitURL, EnvLiveKitPublicURL, EnvLiveKitAPIKey, EnvLiveKitAPISecret,
	EnvStorageDir, EnvSeedDemo, EnvAllowedWSOrigins,
	EnvWSAllowPrivateLAN, EnvPublicURL, EnvRenderExternalURL, EnvCookieSecure,
	EnvWebDir, EnvPresenceTimeout, EnvRingTimeout,
}

func isolateEnv(t *testing.T) {
	t.Helper()
	for _, k := range allEnvVars {
		t.Setenv(k, "")
	}
}

// setRequired isolates the environment and sets every required variable to a
// valid value, so a test can focus on the one setting it exercises.
func setRequired(t *testing.T) {
	t.Helper()
	isolateEnv(t)
	t.Setenv(EnvDatabaseURL, "postgres://u:p@db:5432/partyline")
	t.Setenv(EnvLiveKitURL, "ws://livekit:7880")
	t.Setenv(EnvLiveKitPublicURL, "ws://localhost:7880")
	t.Setenv(EnvLiveKitAPIKey, "key")
	t.Setenv(EnvLiveKitAPISecret, "secret")
}

// TestGetEnvCSV covers the comma-separated env parsing used for the WebSocket
// origin allowlist: unset falls back to the default, a set value is split on
// commas with surrounding whitespace trimmed and empty entries dropped, and a
// value that trims down to nothing also falls back to the default.
func TestGetEnvCSV(t *testing.T) {
	const key = "PARTYLINE_TEST_CSV"
	fallback := []string{"localhost:5173", "127.0.0.1"}

	tests := []struct {
		name string
		set  bool
		val  string
		want []string
	}{
		{name: "unset uses fallback", set: false, want: fallback},
		{name: "empty uses fallback", set: true, val: "", want: fallback},
		{name: "single value", set: true, val: "example.com", want: []string{"example.com"}},
		{name: "comma separated", set: true, val: "a.com,b.com,c.com", want: []string{"a.com", "b.com", "c.com"}},
		{name: "whitespace trimmed", set: true, val: "  a.com ,\tb.com\t, c.com  ", want: []string{"a.com", "b.com", "c.com"}},
		{name: "empty entries dropped", set: true, val: "a.com,,b.com,", want: []string{"a.com", "b.com"}},
		{name: "only separators and whitespace uses fallback", set: true, val: " , , ", want: fallback},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// When tt.set is false we need the var UNSET: the test binary
			// starts with it unset and the other cases use t.Setenv (which
			// restores on cleanup), so there is nothing to do in that branch.
			if tt.set {
				t.Setenv(key, tt.val)
			}
			got := getEnvCSV(key, fallback)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("getEnvCSV() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

// TestGetEnvBool covers the boolean env parsing used for feature toggles like
// PARTYLINE_SEED_DEMO: unset/empty and unparseable values keep the fallback,
// while recognized boolean forms override it.
func TestGetEnvBool(t *testing.T) {
	const key = "PARTYLINE_TEST_BOOL"

	tests := []struct {
		name     string
		set      bool
		val      string
		fallback bool
		want     bool
	}{
		{name: "unset uses fallback true", set: false, fallback: true, want: true},
		{name: "unset uses fallback false", set: false, fallback: false, want: false},
		{name: "empty uses fallback", set: true, val: "", fallback: true, want: true},
		{name: "true", set: true, val: "true", fallback: false, want: true},
		{name: "false", set: true, val: "false", fallback: true, want: false},
		{name: "one", set: true, val: "1", fallback: false, want: true},
		{name: "zero", set: true, val: "0", fallback: true, want: false},
		{name: "mixed case TRUE", set: true, val: "TRUE", fallback: false, want: true},
		{name: "whitespace trimmed", set: true, val: "  false  ", fallback: true, want: false},
		{name: "unparseable keeps fallback", set: true, val: "nope", fallback: true, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.set {
				t.Setenv(key, tt.val)
			}
			if got := getEnvBool(key, tt.fallback); got != tt.want {
				t.Fatalf("getEnvBool() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestLoadRequiredVariables asserts the required settings have no code
// defaults: each missing one is named, all missing names come back in ONE
// error, and the database URL is required only for the postgres driver.
func TestLoadRequiredVariables(t *testing.T) {
	allLiveKit := []string{EnvLiveKitURL, EnvLiveKitPublicURL, EnvLiveKitAPIKey, EnvLiveKitAPISecret}

	tests := []struct {
		name        string
		env         map[string]string
		wantMissing []string // nil = Load must succeed
	}{
		{
			name:        "nothing set names every required variable",
			env:         map[string]string{},
			wantMissing: append([]string{EnvDatabaseURL}, allLiveKit...),
		},
		{
			name: "only database URL missing",
			env: map[string]string{
				EnvLiveKitURL: "ws://lk", EnvLiveKitPublicURL: "ws://lk-pub",
				EnvLiveKitAPIKey: "k", EnvLiveKitAPISecret: "s",
			},
			wantMissing: []string{EnvDatabaseURL},
		},
		{
			name: "only LiveKit public URL and secret missing",
			env: map[string]string{
				EnvDatabaseURL: "postgres://db", EnvLiveKitURL: "ws://lk", EnvLiveKitAPIKey: "k",
			},
			wantMissing: []string{EnvLiveKitPublicURL, EnvLiveKitAPISecret},
		},
		{
			name: "sqlite driver does not require a database URL",
			env: map[string]string{
				EnvStoreDriver: "sqlite",
				EnvLiveKitURL:  "ws://lk", EnvLiveKitPublicURL: "ws://lk-pub",
				EnvLiveKitAPIKey: "k", EnvLiveKitAPISecret: "s",
			},
			wantMissing: nil,
		},
		{
			name:        "sqlite driver still requires the LiveKit settings",
			env:         map[string]string{EnvStoreDriver: "sqlite"},
			wantMissing: allLiveKit,
		},
		{
			name: "all required present succeeds",
			env: map[string]string{
				EnvDatabaseURL: "postgres://db",
				EnvLiveKitURL:  "ws://lk", EnvLiveKitPublicURL: "ws://lk-pub",
				EnvLiveKitAPIKey: "k", EnvLiveKitAPISecret: "s",
			},
			wantMissing: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateEnv(t)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			cfg, err := Load()
			if tt.wantMissing == nil {
				if err != nil {
					t.Fatalf("Load() error = %v, want nil", err)
				}
				if cfg.LiveKitPublicURL != tt.env[EnvLiveKitPublicURL] {
					t.Fatalf("LiveKitPublicURL = %q, want %q", cfg.LiveKitPublicURL, tt.env[EnvLiveKitPublicURL])
				}
				return
			}
			if err == nil {
				t.Fatalf("Load() error = nil, want missing %v", tt.wantMissing)
			}
			want := "missing required environment variables: " + strings.Join(tt.wantMissing, ", ")
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("Load() error = %q, want it to contain %q", err.Error(), want)
			}
		})
	}
}

// TestLoadListenAddr asserts the listen-address precedence: PORT (Render) wins,
// then PARTYLINE_HTTP_ADDR, then ":8080"; a non-numeric PORT is an error.
func TestLoadListenAddr(t *testing.T) {
	tests := []struct {
		name     string
		port     string
		httpAddr string
		want     string
		wantErr  bool
	}{
		{name: "PORT set wins over HTTP_ADDR", port: "10000", httpAddr: ":9090", want: ":10000"},
		{name: "PORT set alone", port: "10000", want: ":10000"},
		{name: "only HTTP_ADDR", httpAddr: "127.0.0.1:9090", want: "127.0.0.1:9090"},
		{name: "neither uses :8080", want: ":8080"},
		{name: "invalid PORT is an error", port: "http", wantErr: true},
		{name: "out-of-range PORT is an error", port: "70000", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setRequired(t)
			t.Setenv(EnvPort, tt.port)
			t.Setenv(EnvHTTPAddr, tt.httpAddr)
			cfg, err := Load()
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Load() error = nil, want error for PORT=%q", tt.port)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.HTTPAddr != tt.want {
				t.Fatalf("HTTPAddr = %q, want %q", cfg.HTTPAddr, tt.want)
			}
		})
	}
}

// TestLoadPublicURLAndOrigins asserts PARTYLINE_PUBLIC_URL takes precedence
// over RENDER_EXTERNAL_URL, and that the effective WebSocket allowlist is the
// explicit PARTYLINE_ALLOWED_WS_ORIGINS entries plus the public URL's host,
// with no code default when neither is set.
func TestLoadPublicURLAndOrigins(t *testing.T) {
	tests := []struct {
		name        string
		publicURL   string
		renderURL   string
		origins     string
		wantPublic  string
		wantOrigins []string
		wantErr     bool
	}{
		{
			name:        "nothing set: no public URL and an empty allowlist",
			wantOrigins: nil,
		},
		{
			name:        "Render external URL is the fallback",
			renderURL:   "https://party-line.onrender.com",
			wantPublic:  "https://party-line.onrender.com",
			wantOrigins: []string{"party-line.onrender.com"},
		},
		{
			name:        "PARTYLINE_PUBLIC_URL wins over the Render URL",
			publicURL:   "https://phones.example.com",
			renderURL:   "https://party-line.onrender.com",
			wantPublic:  "https://phones.example.com",
			wantOrigins: []string{"phones.example.com"},
		},
		{
			name:        "public URL port is kept",
			publicURL:   "http://localhost:5173",
			wantPublic:  "http://localhost:5173",
			wantOrigins: []string{"localhost:5173"},
		},
		{
			name:        "explicit origins plus public host",
			publicURL:   "https://party-line.onrender.com/",
			origins:     "localhost:5173, app.local",
			wantPublic:  "https://party-line.onrender.com/",
			wantOrigins: []string{"localhost:5173", "app.local", "party-line.onrender.com"},
		},
		{
			name:        "public host already listed is not duplicated",
			publicURL:   "https://party-line.onrender.com",
			origins:     "party-line.onrender.com",
			wantPublic:  "https://party-line.onrender.com",
			wantOrigins: []string{"party-line.onrender.com"},
		},
		{
			name:        "explicit origins only",
			origins:     "localhost:5173,127.0.0.1:5173",
			wantOrigins: []string{"localhost:5173", "127.0.0.1:5173"},
		},
		{
			name:      "public URL without scheme is an error",
			publicURL: "party-line.onrender.com",
			wantErr:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setRequired(t)
			t.Setenv(EnvPublicURL, tt.publicURL)
			t.Setenv(EnvRenderExternalURL, tt.renderURL)
			t.Setenv(EnvAllowedWSOrigins, tt.origins)
			cfg, err := Load()
			if tt.wantErr {
				if err == nil {
					t.Fatal("Load() error = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.PublicURL != tt.wantPublic {
				t.Fatalf("PublicURL = %q, want %q", cfg.PublicURL, tt.wantPublic)
			}
			if len(cfg.AllowedWSOrigins) != len(tt.wantOrigins) ||
				(len(tt.wantOrigins) > 0 && !reflect.DeepEqual(cfg.AllowedWSOrigins, tt.wantOrigins)) {
				t.Fatalf("AllowedWSOrigins = %#v, want %#v", cfg.AllowedWSOrigins, tt.wantOrigins)
			}
		})
	}
}

// TestLoadFlagsAndDefaults asserts the production-safe defaults (PR-F5: seed
// off, Secure cookie off, private-LAN origins off, no web dir) and that each
// flag/setting is read from its variable.
func TestLoadFlagsAndDefaults(t *testing.T) {
	t.Run("defaults when unset", func(t *testing.T) {
		setRequired(t)
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if cfg.SeedDemo || cfg.CookieSecure || cfg.WSAllowPrivateLAN {
			t.Fatalf("flags = seed:%v cookieSecure:%v privateLAN:%v, want all false",
				cfg.SeedDemo, cfg.CookieSecure, cfg.WSAllowPrivateLAN)
		}
		if cfg.WebDir != "" {
			t.Fatalf("WebDir = %q, want empty", cfg.WebDir)
		}
		if cfg.PresenceTimeout != 30*time.Second || cfg.RingTimeout != 20*time.Second {
			t.Fatalf("timeouts = %v/%v, want 30s/20s", cfg.PresenceTimeout, cfg.RingTimeout)
		}
	})

	tests := []struct {
		name  string
		key   string
		val   string
		check func(Config) bool
	}{
		{name: "seed demo on", key: EnvSeedDemo, val: "true", check: func(c Config) bool { return c.SeedDemo }},
		{name: "seed demo off", key: EnvSeedDemo, val: "false", check: func(c Config) bool { return !c.SeedDemo }},
		{name: "cookie secure on", key: EnvCookieSecure, val: "true", check: func(c Config) bool { return c.CookieSecure }},
		{name: "cookie secure 1", key: EnvCookieSecure, val: "1", check: func(c Config) bool { return c.CookieSecure }},
		{name: "cookie secure off", key: EnvCookieSecure, val: "false", check: func(c Config) bool { return !c.CookieSecure }},
		{name: "private LAN on", key: EnvWSAllowPrivateLAN, val: "true", check: func(c Config) bool { return c.WSAllowPrivateLAN }},
		{name: "private LAN off", key: EnvWSAllowPrivateLAN, val: "false", check: func(c Config) bool { return !c.WSAllowPrivateLAN }},
		{name: "web dir", key: EnvWebDir, val: "/app/web", check: func(c Config) bool { return c.WebDir == "/app/web" }},
		{name: "presence timeout", key: EnvPresenceTimeout, val: "45s", check: func(c Config) bool { return c.PresenceTimeout == 45*time.Second }},
		{name: "presence timeout seconds", key: EnvPresenceTimeout, val: "12", check: func(c Config) bool { return c.PresenceTimeout == 12*time.Second }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setRequired(t)
			t.Setenv(tt.key, tt.val)
			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if !tt.check(cfg) {
				t.Fatalf("%s=%q not applied: %+v", tt.key, tt.val, cfg)
			}
		})
	}
}
