package server

import (
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// Cache-Control values for the built frontend (PR-F2 / D-PR-F2). Vite emits
// content-hashed file names under /assets/, so a given URL never changes and
// can be cached for a year. index.html (and the other unhashed files) must be
// revalidated on every load so a deploy is picked up immediately.
const (
	cacheImmutable = "public, max-age=31536000, immutable"
	cacheNoCache   = "no-cache"
)

// spaHandler serves the built single-page app from webDir. It is mounted as
// the mux's "/" catch-all, so every more specific route (GET /healthz, the
// /api/... routes, /ws) keeps precedence; only requests no other route
// matched reach it.
//
// Rules, in order:
//   - /api and /api/... never fall back to the SPA: an unmatched API path is a
//     JSON 404, so API clients see an API error rather than HTML.
//   - Only GET and HEAD are served; anything else is a 405.
//   - An existing regular file is served as-is (hashed /assets/ files with a
//     long-lived immutable cache, everything else no-cache).
//   - A missing path that looks like a file (has an extension, or sits under
//     /assets/) is a 404, so a stale asset URL never returns HTML.
//   - Any other path (a client-side route such as /home/123, or a directory)
//     returns index.html with no-cache.
//
// Path traversal is prevented by http.Dir, which cleans the rooted name before
// joining it to webDir, so ".." can never climb out of the directory.
type spaHandler struct {
	root http.FileSystem
}

func newSPAHandler(webDir string) *spaHandler {
	return &spaHandler{root: http.Dir(webDir)}
}

func (h *spaHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := path.Clean("/" + r.URL.Path)
	if name == "/api" || strings.HasPrefix(name, "/api/") {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if name != "/" && h.serveFile(w, r, name) {
		return
	}
	if strings.HasPrefix(name, "/assets/") || path.Ext(name) != "" {
		http.NotFound(w, r)
		return
	}
	if !h.serveFile(w, r, "/index.html") {
		writeError(w, http.StatusNotFound, "not found")
	}
}

// serveFile serves name from the web root when it is an existing regular
// file, reporting whether it did. Directories and missing files report false
// so the caller can apply the SPA fallback.
func (h *spaHandler) serveFile(w http.ResponseWriter, r *http.Request, name string) bool {
	f, err := h.root.Open(name)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			// Permission or I/O problems are not a client route; surface them
			// as a 404 rather than leaking details, but do not fall back.
			http.NotFound(w, r)
			return true
		}
		return false
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		return false
	}
	if strings.HasPrefix(name, "/assets/") {
		w.Header().Set("Cache-Control", cacheImmutable)
	} else {
		w.Header().Set("Cache-Control", cacheNoCache)
	}
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
	return true
}
