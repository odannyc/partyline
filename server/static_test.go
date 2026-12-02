package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testIndexHTML = "<!doctype html><title>party line spa</title>"
	testAssetJS   = "console.log('party line asset');"
	testSecret    = "top-secret-outside-web-dir"
)

// newWebDirFixture lays out a minimal built frontend (index.html, a hashed
// asset, an unhashed public file) in a temp dir, plus a secret file in the
// PARENT directory that path traversal must never reach. It returns the web
// dir.
func newWebDirFixture(t *testing.T) string {
	t.Helper()
	parent := t.TempDir()
	web := filepath.Join(parent, "web")
	mustWrite := func(p, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(filepath.Join(web, "index.html"), testIndexHTML)
	mustWrite(filepath.Join(web, "assets", "index-abc123.js"), testAssetJS)
	mustWrite(filepath.Join(web, "vite.svg"), "<svg></svg>")
	mustWrite(filepath.Join(parent, "secret.txt"), testSecret)
	return web
}

func newStaticTestServer(webDir string) http.Handler {
	return New(Deps{
		Home:             &stubHome{},
		Presence:         newFakePresence(),
		Call:             fakeCall{},
		Auth:             &stubAuth{token: "valid"},
		AllowedWSOrigins: []string{"localhost"},
		WebDir:           webDir,
	}).Handler()
}

func doRequest(h http.Handler, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

// TestSPAServing covers static files, the SPA fallback, and cache headers when
// a web dir is configured.
func TestSPAServing(t *testing.T) {
	h := newStaticTestServer(newWebDirFixture(t))

	cases := []struct {
		name        string
		method      string
		target      string
		wantStatus  int
		wantBody    string
		wantCache   string
		wantCTMatch string
	}{
		{name: "root serves index", method: http.MethodGet, target: "/", wantStatus: 200, wantBody: testIndexHTML, wantCache: cacheNoCache, wantCTMatch: "text/html"},
		{name: "index.html direct", method: http.MethodGet, target: "/index.html", wantStatus: 200, wantBody: testIndexHTML, wantCache: cacheNoCache, wantCTMatch: "text/html"},
		{name: "hashed asset is immutable", method: http.MethodGet, target: "/assets/index-abc123.js", wantStatus: 200, wantBody: testAssetJS, wantCache: cacheImmutable, wantCTMatch: "javascript"},
		{name: "unhashed public file is no-cache", method: http.MethodGet, target: "/vite.svg", wantStatus: 200, wantBody: "<svg></svg>", wantCache: cacheNoCache, wantCTMatch: "image/svg"},
		{name: "client route falls back to index", method: http.MethodGet, target: "/home/123", wantStatus: 200, wantBody: testIndexHTML, wantCache: cacheNoCache, wantCTMatch: "text/html"},
		{name: "directory falls back to index", method: http.MethodGet, target: "/assets/", wantStatus: 200, wantBody: testIndexHTML, wantCache: cacheNoCache, wantCTMatch: "text/html"},
		{name: "HEAD on a client route", method: http.MethodHead, target: "/home/123", wantStatus: 200, wantBody: "", wantCache: cacheNoCache, wantCTMatch: "text/html"},
		{name: "missing asset is 404 not index", method: http.MethodGet, target: "/assets/missing-999.js", wantStatus: 404},
		{name: "missing file with extension is 404", method: http.MethodGet, target: "/favicon.ico", wantStatus: 404},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doRequest(h, tc.method, tc.target)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantStatus != 200 {
				if strings.Contains(rec.Body.String(), testIndexHTML) {
					t.Fatalf("404 must not return index.html")
				}
				return
			}
			if got := rec.Body.String(); got != tc.wantBody {
				t.Fatalf("body = %q, want %q", got, tc.wantBody)
			}
			if got := rec.Header().Get("Cache-Control"); got != tc.wantCache {
				t.Fatalf("Cache-Control = %q, want %q", got, tc.wantCache)
			}
			if got := rec.Header().Get("Content-Type"); !strings.Contains(got, tc.wantCTMatch) {
				t.Fatalf("Content-Type = %q, want it to contain %q", got, tc.wantCTMatch)
			}
		})
	}
}

// TestSPARoutePrecedence asserts API, health, and WebSocket routes win over
// the SPA catch-all, and unmatched /api/ paths stay JSON 404s.
func TestSPARoutePrecedence(t *testing.T) {
	h := newStaticTestServer(newWebDirFixture(t))

	t.Run("healthz", func(t *testing.T) {
		rec := doRequest(h, http.MethodGet, "/healthz")
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"ok"`) {
			t.Fatalf("healthz = %d %q", rec.Code, rec.Body.String())
		}
	})
	t.Run("protected API route still authenticates", func(t *testing.T) {
		rec := doRequest(h, http.MethodGet, "/api/session")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("GET /api/session = %d, want 401", rec.Code)
		}
	})
	for _, target := range []string{"/api/unknown", "/api", "/api/homes/1/nope"} {
		t.Run("unmatched "+target, func(t *testing.T) {
			rec := doRequest(h, http.MethodGet, target)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404", rec.Code)
			}
			if !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
				t.Fatalf("Content-Type = %q, want JSON", rec.Header().Get("Content-Type"))
			}
			if strings.Contains(rec.Body.String(), testIndexHTML) {
				t.Fatalf("unmatched API path returned index.html")
			}
		})
	}
	t.Run("ws is the hub, not the SPA", func(t *testing.T) {
		rec := doRequest(h, http.MethodGet, "/ws")
		if rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), testIndexHTML) {
			t.Fatalf("/ws reached the SPA: %d %q", rec.Code, rec.Body.String())
		}
	})
	t.Run("non-GET on a client route is 405", func(t *testing.T) {
		rec := doRequest(h, http.MethodPost, "/home/123")
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", rec.Code)
		}
		if got := rec.Header().Get("Allow"); got != "GET, HEAD" {
			t.Fatalf("Allow = %q", got)
		}
	})
}

// TestSPAPathTraversal asserts ".." can never read a file outside the web dir,
// whether it reaches the handler directly or through the mux.
func TestSPAPathTraversal(t *testing.T) {
	web := newWebDirFixture(t)

	direct := newSPAHandler(web)
	for _, p := range []string{"/../secret.txt", "../secret.txt", "/assets/../../secret.txt"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.URL.Path = p
		direct.ServeHTTP(rec, req)
		if strings.Contains(rec.Body.String(), testSecret) {
			t.Fatalf("direct %q leaked the secret", p)
		}
	}

	h := newStaticTestServer(web)
	for _, target := range []string{"/../secret.txt", "/%2e%2e/secret.txt", "/assets/..%2f..%2fsecret.txt"} {
		rec := doRequest(h, http.MethodGet, target)
		if strings.Contains(rec.Body.String(), testSecret) {
			t.Fatalf("mux %q leaked the secret (status %d)", target, rec.Code)
		}
	}
}

// TestNoWebDirServesNoSPA asserts an empty WebDir registers no catch-all, so
// the server behaves exactly as before PR-F2.
func TestNoWebDirServesNoSPA(t *testing.T) {
	h := newStaticTestServer("")
	for _, target := range []string{"/", "/index.html", "/home/123"} {
		rec := doRequest(h, http.MethodGet, target)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", target, rec.Code)
		}
	}
	if rec := doRequest(h, http.MethodGet, "/healthz"); rec.Code != 200 {
		t.Fatalf("healthz = %d", rec.Code)
	}
}
