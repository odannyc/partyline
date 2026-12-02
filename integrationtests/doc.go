// Package integrationtests holds the high-level, black-box integration suite
// for Party Line. It drives the system's PUBLIC surface only — the HTTP API and
// WebSocket hub reachable over the network — and must NEVER import internal
// packages (partyline/*, server/*). This keeps the suite honest: it exercises
// the system exactly as a real client would.
//
// The suite targets a running backend at PARTYLINE_BASE_URL (default
// http://localhost:8080), which is how it runs under `docker compose`. When no
// server is reachable, individual tests skip rather than fail, so a plain
// `go test ./...` on a developer machine without the stack up stays green.
//
// The always-on surface is the /healthz + 404 table test (health_test.go),
// which also owns the shared baseURL / requireServer / get helpers. The
// LIVE-stack journeys cover the full public surface end-to-end: create-home ->
// login (with rate limiting) -> identify -> phonebook CRUD (+ cross-home
// scoping) -> dial/ring/pickup/hangup -> party line join/drop -> busy ->
// ring-out -> answering machine capture/playback/delete. The cookie-aware
// shared helpers live in helpers_test.go; the one-caller/one-answerer room
// lifecycle is call_room_test.go; the broader journeys are full_flow_test.go.
//
// # Running
//
// The always-on tests (e.g. the /healthz surface) run under a plain
// `go test ./...` and skip when no backend is reachable:
//
//	go test ./integrationtests/...
//
// Tests that need the LIVE stack — a real backend + Postgres + LiveKit — are
// gated behind the `docker` build tag so they never run (or fail) under a plain
// `go test ./...`. To run them, bring the stack up and pass the tag:
//
//	make up                                   # docker compose up + migrate
//	go test -tags docker ./integrationtests/...
//
// Point the suite at a non-default backend with PARTYLINE_BASE_URL, e.g.
//
//	PARTYLINE_BASE_URL=http://localhost:8080 go test -tags docker ./integrationtests/...
//
// Environment note for the ring-out journey (see full_flow_test.go):
// PARTYLINE_RING_TIMEOUT (on the backend) shortens the ring-out wait; the
// default 20s works but is slow. Set e.g. PARTYLINE_RING_TIMEOUT=3s. The
// journey leaves its message through the token-authenticated voicemail upload
// endpoint (PR-F6), so it needs no extra LiveKit services.
package integrationtests
