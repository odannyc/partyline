package server

import (
	"log"
	"net/http"
	"time"
)

// withRecovery converts a panic in any handler into a 500 so one bad request
// cannot take the whole server down — important for a stable live demo.
func withRecovery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("panic recovered: %v", rec)
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// withRequestLogging emits a one-line summary per request.
func withRequestLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		// redactPath keeps bearer tokens carried in the path (voicemail) out
		// of the log.
		log.Printf("%s %s %s", r.Method, redactPath(r.URL.Path), time.Since(start))
	})
}
