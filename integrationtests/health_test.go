package integrationtests

import (
	"context"
	"encoding/json"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"
)

// baseURL returns the public base URL of the running Party Line backend. Under
// docker compose this is injected via PARTYLINE_BASE_URL; locally it defaults to
// the backend's published port.
func baseURL() string {
	if v := os.Getenv("PARTYLINE_BASE_URL"); v != "" {
		return v
	}
	return "http://localhost:8080"
}

// requireServer skips the test when no backend is reachable at baseURL. This
// keeps `go test ./...` green on a machine that doesn't have the stack running,
// while still exercising the public surface under `docker compose`.
func requireServer(t *testing.T) {
	t.Helper()
	u, err := url.Parse(baseURL())
	if err != nil {
		t.Fatalf("invalid PARTYLINE_BASE_URL %q: %v", baseURL(), err)
	}
	conn, err := net.DialTimeout("tcp", u.Host, 1*time.Second)
	if err != nil {
		t.Skipf("no Party Line backend reachable at %s (skipping black-box test): %v", baseURL(), err)
	}
	_ = conn.Close()
}

// getResult is what get observed: the status code, the response media type
// (Content-Type without parameters), and the decoded JSON body when the
// response was JSON (nil otherwise).
type getResult struct {
	status      int
	contentType string
	body        map[string]string
}

// get issues a GET against the public base URL and returns the status code,
// media type, and decoded JSON body. The body is only decoded when the
// response Content-Type is application/json; the SPA fallback (HTML) and the
// plain-text asset 404 are left undecoded. It is the small client helper the
// black-box tests share.
func get(t *testing.T, path string) getResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL()+path, nil)
	if err != nil {
		t.Fatalf("build request for %s: %v", path, err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	res := getResult{status: resp.StatusCode}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		mediaType, _, err := mime.ParseMediaType(ct)
		if err != nil {
			t.Fatalf("parse %s Content-Type %q: %v", path, ct, err)
		}
		res.contentType = mediaType
	}
	if res.contentType == "application/json" {
		if err := json.NewDecoder(resp.Body).Decode(&res.body); err != nil {
			t.Fatalf("decode %s body: %v", path, err)
		}
	}
	return res
}

// TestPublicEndpoints drives the backend's public HTTP surface end-to-end with
// table-driven cases — the idiomatic Go testing style. The image sets
// PARTYLINE_WEB_DIR, so besides /healthz and the JSON API the backend serves the
// built SPA: unmatched /api paths get a JSON 404, missing assets get a 404, and
// any other unknown path falls back to index.html so client-side routes load.
func TestPublicEndpoints(t *testing.T) {
	requireServer(t)

	tests := []struct {
		name            string
		path            string
		wantStatus      int
		wantContentType string // expected media type, "" to skip the check
		wantStatusField string // expected value of the "status" JSON field, "" if none
		wantErrorField  bool   // expect a non-empty "error" JSON field
	}{
		{
			name:            "health returns ok",
			path:            "/healthz",
			wantStatus:      http.StatusOK,
			wantContentType: "application/json",
			wantStatusField: "ok",
		},
		{
			name:            "unknown api route returns JSON 404",
			path:            "/api/does-not-exist",
			wantStatus:      http.StatusNotFound,
			wantContentType: "application/json",
			wantErrorField:  true,
		},
		{
			name:            "unknown client route falls back to the SPA",
			path:            "/does-not-exist",
			wantStatus:      http.StatusOK,
			wantContentType: "text/html",
		},
		{
			name:       "missing asset returns 404",
			path:       "/assets/does-not-exist.js",
			wantStatus: http.StatusNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := get(t, tt.path)
			if res.status != tt.wantStatus {
				t.Fatalf("GET %s status = %d, want %d", tt.path, res.status, tt.wantStatus)
			}
			if tt.wantContentType != "" && res.contentType != tt.wantContentType {
				t.Fatalf("GET %s Content-Type = %q, want %q", tt.path, res.contentType, tt.wantContentType)
			}
			if tt.wantStatusField != "" && res.body["status"] != tt.wantStatusField {
				t.Fatalf("GET %s status field = %q, want %q", tt.path, res.body["status"], tt.wantStatusField)
			}
			if tt.wantErrorField && res.body["error"] == "" {
				t.Fatalf("GET %s body = %v, want a non-empty \"error\" field", tt.path, res.body)
			}
		})
	}
}
