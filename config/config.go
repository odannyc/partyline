// Package config maps environment variables to a strongly typed configuration
// struct. It is initialized exactly once in cmd/server/main.go and the resulting
// value is injected inward into the constructors of every dependency. No other
// package reads the environment directly — this keeps dependency injection
// centralized at the composition root (the onion architecture's outer shell).
//
// Configuration follows 12-factor: every value that differs between
// environments comes from the environment, and the code carries no
// environment-specific defaults. Secret-bearing or deployment-specific settings
// (the database URL and the LiveKit URLs, key, and secret) are REQUIRED; Load
// reports every missing one in a single error so a misconfigured deploy fails
// fast at startup. Local development values live in docker-compose.yml (and the
// Makefile's `run` target), not here.
package config

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// StoreDriver selects the persistence backend. The partyline/store boundary is
// an interface, so the concrete driver is swappable via configuration without
// touching the domain or service layers.
type StoreDriver string

const (
	// DriverPostgres uses sqlc-generated queries against Postgres.
	DriverPostgres StoreDriver = "postgres"
	// DriverSQLite uses an embedded SQLite database (handy for tests/local runs).
	DriverSQLite StoreDriver = "sqlite"
)

// Environment variable names. Kept as constants so the required-variable error
// and the tests name exactly what an operator must set.
const (
	EnvPort              = "PORT"
	EnvHTTPAddr          = "PARTYLINE_HTTP_ADDR"
	EnvStoreDriver       = "PARTYLINE_STORE_DRIVER"
	EnvDatabaseURL       = "PARTYLINE_DATABASE_URL"
	EnvLiveKitURL        = "PARTYLINE_LIVEKIT_URL"
	EnvLiveKitPublicURL  = "PARTYLINE_LIVEKIT_PUBLIC_URL"
	EnvLiveKitAPIKey     = "PARTYLINE_LIVEKIT_API_KEY"
	EnvLiveKitAPISecret  = "PARTYLINE_LIVEKIT_API_SECRET"
	EnvStorageDir        = "PARTYLINE_STORAGE_DIR"
	EnvSeedDemo          = "PARTYLINE_SEED_DEMO"
	EnvAllowedWSOrigins  = "PARTYLINE_ALLOWED_WS_ORIGINS"
	EnvWSAllowPrivateLAN = "PARTYLINE_WS_ALLOW_PRIVATE_LAN"
	EnvPublicURL         = "PARTYLINE_PUBLIC_URL"
	EnvRenderExternalURL = "RENDER_EXTERNAL_URL"
	EnvCookieSecure      = "PARTYLINE_COOKIE_SECURE"
	EnvWebDir            = "PARTYLINE_WEB_DIR"
	EnvPresenceTimeout   = "PARTYLINE_PRESENCE_TIMEOUT"
	EnvRingTimeout       = "PARTYLINE_RING_TIMEOUT"
	EnvClientIPHeader    = "PARTYLINE_CLIENT_IP_HEADER"
)

// defaultHTTPAddr is the listen address when neither PORT nor
// PARTYLINE_HTTP_ADDR is set. A port default is not environment-specific.
const defaultHTTPAddr = ":8080"

// Config is the fully resolved application configuration. Every field is
// populated from the environment in Load and then passed to the constructors
// that need it. Treat instances as immutable after Load returns.
type Config struct {
	// HTTPAddr is the address the HTTP + WebSocket server binds to: ":$PORT"
	// when PORT is set (Render sets it), else PARTYLINE_HTTP_ADDR, else ":8080".
	HTTPAddr string

	// Store selects the persistence backend (postgres or sqlite).
	Store StoreDriver
	// DatabaseURL is the connection string for the selected store driver.
	// Required when the postgres driver is selected.
	DatabaseURL string

	// LiveKitURL is the backend's own server-to-server LiveKit URL (inside
	// docker compose this is ws://livekit:7880). Required.
	LiveKitURL string
	// LiveKitPublicURL is the browser-facing LiveKit URL sent to clients with
	// JOIN_ROOM (PR-F4). It differs from LiveKitURL inside docker compose,
	// where the browser cannot resolve the compose service name. Required.
	LiveKitPublicURL string
	// LiveKitAPIKey and LiveKitAPISecret authenticate the LiveKit adapter.
	// Required.
	LiveKitAPIKey    string
	LiveKitAPISecret string

	// StorageDir is the local volume path where greetings and recorded
	// messages are persisted.
	StorageDir string

	// SeedDemo controls whether the composition root seeds the fixed set of
	// demo homes at startup (Req 16.6). It defaults to OFF (PR-F5): the demo
	// homes' house keys are published in the README quick start (and in
	// docs/development.md), so a production deploy
	// must never ship them. Local compose turns it on with
	// PARTYLINE_SEED_DEMO=true. The seed is idempotent, so leaving it on across
	// restarts never duplicates or errors.
	SeedDemo bool

	// PresenceTimeout is how long a session may go without a heartbeat before
	// the reaper marks the member absent.
	PresenceTimeout time.Duration
	// RingTimeout is how long a line rings before routing to the machine.
	RingTimeout time.Duration

	// PublicURL is the service's own public URL (e.g.
	// https://party-line.onrender.com), from PARTYLINE_PUBLIC_URL or, when
	// that is unset, Render's automatically provided RENDER_EXTERNAL_URL.
	// Optional; when set, its host[:port] is added to AllowedWSOrigins.
	PublicURL string

	// CookieSecure sets the Secure attribute on the session cookie
	// (PARTYLINE_COOKIE_SECURE, default false). Production over HTTPS turns it
	// on; local plain-HTTP development leaves it off, because browsers drop a
	// Secure cookie on an http:// origin.
	CookieSecure bool

	// WSAllowPrivateLAN allows WebSocket upgrades from any loopback or
	// RFC1918-private IP origin on any port (PARTYLINE_WS_ALLOW_PRIVATE_LAN,
	// default false). Local compose turns it on so a second computer on the
	// LAN can open the app by IP with no further configuration. The allowance
	// is code in the server's origin check (path.Match globs cannot express
	// numeric IP ranges), gated by this flag.
	WSAllowPrivateLAN bool

	// ClientIPHeader names the one request header trusted to carry the real
	// client IP for rate limiting (PARTYLINE_CLIENT_IP_HEADER, default empty).
	// Set it only behind a proxy that overwrites the header, e.g.
	// True-Client-IP on Render. Empty means the connection IP is used.
	ClientIPHeader string
	// WebDir is the directory of built frontend assets the backend serves
	// (PARTYLINE_WEB_DIR, default empty = do not serve the SPA).
	WebDir string

	// AllowedWSOrigins is the effective allowlist of EXPLICIT origin host
	// patterns authorized to open a WebSocket connection. Each entry is a
	// host[:port] pattern (the coder/websocket OriginPatterns form, matched
	// with path.Match, "*" wildcard supported), preserving the handshake's CSRF
	// protection. It is the entries of PARTYLINE_ALLOWED_WS_ORIGINS plus the
	// host[:port] of PublicURL when set. There is NO code default: an
	// environment that serves browsers sets PARTYLINE_PUBLIC_URL (or runs on
	// Render, which provides RENDER_EXTERNAL_URL) and/or lists its origins
	// explicitly; docker-compose.yml lists the local origins.
	AllowedWSOrigins []string
}

// Load reads configuration from the environment. Required variables have no
// code default: when any are missing, Load returns ONE error naming every
// missing variable. It also returns an error for values that are present but
// malformed.
func Load() (Config, error) {
	cfg := Config{
		Store:             StoreDriver(getEnv(EnvStoreDriver, string(DriverPostgres))),
		DatabaseURL:       getEnv(EnvDatabaseURL, ""),
		LiveKitURL:        getEnv(EnvLiveKitURL, ""),
		LiveKitPublicURL:  getEnv(EnvLiveKitPublicURL, ""),
		LiveKitAPIKey:     getEnv(EnvLiveKitAPIKey, ""),
		LiveKitAPISecret:  getEnv(EnvLiveKitAPISecret, ""),
		StorageDir:        getEnv(EnvStorageDir, "/data/partyline"),
		SeedDemo:          getEnvBool(EnvSeedDemo, false),
		PublicURL:         getEnv(EnvPublicURL, getEnv(EnvRenderExternalURL, "")),
		CookieSecure:      getEnvBool(EnvCookieSecure, false),
		WSAllowPrivateLAN: getEnvBool(EnvWSAllowPrivateLAN, false),
		WebDir:            getEnv(EnvWebDir, ""),
		ClientIPHeader:    strings.TrimSpace(getEnv(EnvClientIPHeader, "")),
	}

	if err := cfg.checkRequired(); err != nil {
		return Config{}, err
	}

	addr, err := listenAddr()
	if err != nil {
		return Config{}, err
	}
	cfg.HTTPAddr = addr

	origins := getEnvCSV(EnvAllowedWSOrigins, nil)
	if cfg.PublicURL != "" {
		host, err := originHost(cfg.PublicURL)
		if err != nil {
			return Config{}, err
		}
		origins = appendUnique(origins, host)
	}
	cfg.AllowedWSOrigins = origins

	presence, err := getEnvDuration(EnvPresenceTimeout, 30*time.Second)
	if err != nil {
		return Config{}, err
	}
	cfg.PresenceTimeout = presence

	ring, err := getEnvDuration(EnvRingTimeout, 20*time.Second)
	if err != nil {
		return Config{}, err
	}
	cfg.RingTimeout = ring

	if err := cfg.validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// checkRequired collects every required variable that is missing and returns
// one error naming all of them, so an operator fixes a deploy in one pass. The
// database URL is required only for the postgres driver (the sqlite scaffold
// store needs none).
func (c Config) checkRequired() error {
	var missing []string
	if c.Store == DriverPostgres && c.DatabaseURL == "" {
		missing = append(missing, EnvDatabaseURL)
	}
	required := []struct {
		name string
		val  string
	}{
		{EnvLiveKitURL, c.LiveKitURL},
		{EnvLiveKitPublicURL, c.LiveKitPublicURL},
		{EnvLiveKitAPIKey, c.LiveKitAPIKey},
		{EnvLiveKitAPISecret, c.LiveKitAPISecret},
	}
	for _, r := range required {
		if r.val == "" {
			missing = append(missing, r.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("config: missing required environment variables: %s", strings.Join(missing, ", "))
	}
	return nil
}

// validate enforces invariants that cannot be expressed by types alone.
func (c Config) validate() error {
	switch c.Store {
	case DriverPostgres, DriverSQLite:
	default:
		return fmt.Errorf("config: unknown store driver %q (want %q or %q)", c.Store, DriverPostgres, DriverSQLite)
	}
	if c.HTTPAddr == "" {
		return fmt.Errorf("config: HTTP address must not be empty")
	}
	return nil
}

// listenAddr resolves the listen address: ":$PORT" when PORT is set (Render
// sets it), else PARTYLINE_HTTP_ADDR, else ":8080". A PORT that is not a valid
// TCP port number is a startup error.
func listenAddr() (string, error) {
	if port := getEnv(EnvPort, ""); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("config: %s = %q is not a valid port", EnvPort, port)
		}
		return ":" + port, nil
	}
	return getEnv(EnvHTTPAddr, defaultHTTPAddr), nil
}

// originHost derives the host[:port] WebSocket origin pattern from the
// service's public URL, e.g. https://party-line.onrender.com →
// "party-line.onrender.com". A URL with no scheme or host is a startup error.
func originHost(publicURL string) (string, error) {
	u, err := url.Parse(publicURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("config: public URL %q must be an absolute URL such as https://example.onrender.com", publicURL)
	}
	return strings.ToLower(u.Host), nil
}

// appendUnique appends v unless an equal (case-insensitive) entry exists.
func appendUnique(list []string, v string) []string {
	for _, e := range list {
		if strings.EqualFold(e, v) {
			return list
		}
	}
	return append(list, v)
}

func getEnv(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}

// getEnvCSV reads a comma-separated environment variable into a slice of
// trimmed, non-empty entries. When the variable is unset, empty, or contains
// only separators/whitespace, it returns the fallback unchanged. Each entry is
// whitespace-trimmed and empty entries (e.g. from a trailing comma or a doubled
// separator) are dropped.
func getEnvCSV(key string, fallback []string) []string {
	v, ok := os.LookupEnv(key)
	if !ok {
		return fallback
	}
	parsed := splitAndTrim(v)
	if len(parsed) == 0 {
		return fallback
	}
	return parsed
}

// splitAndTrim splits a comma-separated string, trims surrounding whitespace
// from each entry, and drops empties.
func splitAndTrim(v string) []string {
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// getEnvBool reads a boolean environment variable, falling back when it is
// unset/empty or not a recognized boolean. It accepts the usual strconv forms
// (1/0, t/f, true/false, TRUE/FALSE, etc.) so operators can toggle a flag with
// a natural value; an unparseable value keeps the fallback rather than erroring
// so a typo never prevents startup of an otherwise-valid config.
func getEnvBool(key string, fallback bool) bool {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(strings.TrimSpace(v))
	if err != nil {
		return fallback
	}
	return b
}

func getEnvDuration(key string, fallback time.Duration) (time.Duration, error) {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return fallback, nil
	}
	// Accept either a Go duration string ("30s") or a bare integer of seconds.
	if d, err := time.ParseDuration(v); err == nil {
		return d, nil
	}
	secs, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("config: %s = %q is not a valid duration", key, v)
	}
	return time.Duration(secs) * time.Second, nil
}
