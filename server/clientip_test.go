package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestClientIP pins how the rate-limit key is derived (task 25.2, PR-5). Only
// the configured header is trusted, and only a value that parses as an IP;
// everything else falls back to the connection IP without its port, so a
// spoofed header or a new TCP connection never buys a fresh budget.
func TestClientIP(t *testing.T) {
	tests := []struct {
		name       string
		header     string // configured trusted header ("" = none)
		set        map[string]string
		remoteAddr string
		want       string
	}{
		{name: "configured header with one IP", header: "True-Client-IP", set: map[string]string{"True-Client-IP": "203.0.113.7"}, remoteAddr: "10.0.0.1:5555", want: "203.0.113.7"},
		{name: "configured header with a list uses the first IP", header: "X-Forwarded-For", set: map[string]string{"X-Forwarded-For": " 203.0.113.7 , 10.0.0.2"}, remoteAddr: "10.0.0.1:5555", want: "203.0.113.7"},
		{name: "garbage entries are skipped", header: "X-Forwarded-For", set: map[string]string{"X-Forwarded-For": "not-an-ip, , 2001:db8::1"}, remoteAddr: "10.0.0.1:5555", want: "2001:db8::1"},
		{name: "configured header with no valid IP falls back", header: "True-Client-IP", set: map[string]string{"True-Client-IP": "nope"}, remoteAddr: "10.0.0.1:5555", want: "10.0.0.1"},
		{name: "missing configured header falls back to RemoteAddr host", header: "True-Client-IP", remoteAddr: "10.0.0.1:5555", want: "10.0.0.1"},
		{name: "unconfigured header ignores X-Forwarded-For and True-Client-IP", set: map[string]string{"X-Forwarded-For": "203.0.113.7", "True-Client-IP": "203.0.113.8"}, remoteAddr: "10.0.0.1:5555", want: "10.0.0.1"},
		{name: "a different header than configured is ignored", header: "True-Client-IP", set: map[string]string{"X-Forwarded-For": "203.0.113.7"}, remoteAddr: "10.0.0.1:5555", want: "10.0.0.1"},
		{name: "IPv6 RemoteAddr port stripped", remoteAddr: "[2001:db8::2]:443", want: "2001:db8::2"},
		{name: "RemoteAddr without a port is used as is", remoteAddr: "10.0.0.1", want: "10.0.0.1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/api/login", nil)
			r.RemoteAddr = tt.remoteAddr
			for k, v := range tt.set {
				r.Header.Set(k, v)
			}
			if got := clientIP(r, tt.header); got != tt.want {
				t.Fatalf("clientIP = %q, want %q", got, tt.want)
			}
		})
	}

	t.Run("two ports on one IP are one key", func(t *testing.T) {
		a := httptest.NewRequest(http.MethodPost, "/api/login", nil)
		a.RemoteAddr = "198.51.100.9:40001"
		b := httptest.NewRequest(http.MethodPost, "/api/login", nil)
		b.RemoteAddr = "198.51.100.9:40002"
		if clientIP(a, "") != clientIP(b, "") {
			t.Fatalf("keys differ: %q vs %q", clientIP(a, ""), clientIP(b, ""))
		}
	})
}
