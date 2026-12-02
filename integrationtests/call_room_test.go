//go:build docker

// This black-box integration test drives a real one-caller / one-answerer call
// end-to-end against the full stack brought up by `docker compose` (backend +
// Postgres + LiveKit). It covers task 5.3 (Requirements 9.1, 9.2, 9.3, 9.5):
//
//   - 9.1 room created on pickup: the answerer receives a JOIN_ROOM naming the
//     callee's single room "home-<number>".
//   - 9.3 participant admitted with a scoped per-participant token for that room.
//   - 9.2 both the answerer and the remote caller join that one room: each end
//     receives a JOIN_ROOM naming the callee's single room, with distinct
//     per-participant tokens. The answerer's JOIN_ROOM is delivered to its
//     member connection; the remote caller's is delivered to the dialing
//     member's connection (PR-B3 wired the caller-side delivery; PR-E5 made it
//     point-to-point by member id), so BOTH ends actually join the LiveKit
//     room and audio is bidirectional.
//   - 9.5 room torn down on hangup: the line returns to Idle on both ends when
//     the last participant hangs up.
//
// It is gated behind the `docker` build tag (and still skips if no backend is
// reachable) so the regular `go test ./...` suite stays green on a machine
// without the stack running. See the package doc for how to run it:
//
//	# bring the stack up, then:
//	go test -tags docker ./integrationtests/...
//
// Like the rest of this package it drives the PUBLIC surface only — the HTTP
// API and the WebSocket hub reachable over the network — and never imports any
// internal package (partyline/*, server/*). The call itself is driven entirely
// over the WebSocket the same way a browser does: DIAL / PICKUP / HANGUP in,
// RING / CALL_STATE / JOIN_ROOM out.
//
// Shared helpers (createHome, the per-home authenticated client with its own
// cookie jar, login, and the wsClient WebSocket helper) live in helpers_test.go
// and are reused here and by the full-flow journey in full_flow_test.go. Since
// task 9.2 the WebSocket authenticates the HOME from the session cookie (not
// the old ?home=&member= query params); the member id on the upgrade's
// ?member= query is the presence identity (PR-B1). This test logs each home in,
// identifies to get its member id, and dials the socket through that home's
// cookie-carrying client.
package integrationtests

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestOneCallerOneAnswererRoomLifecycle drives a complete call through the
// public surface under `docker compose` and asserts the LiveKit room lifecycle:
// a room is created on pickup and the answering member is admitted to that one
// room with a scoped per-participant token; the remote caller is ALSO admitted
// to the SAME room with a DISTINCT token — its JOIN_ROOM is delivered to the
// dialing member's connection (PR-B3, PR-E5), so this black-box test observes the
// caller-side admission directly rather than inferring it from the Active
// transition; both ends reach Active; and the room is torn down (both lines
// return to Idle) on hangup.
//
// Covers Requirements 9.1, 9.2, 9.3, 9.5.
func TestOneCallerOneAnswererRoomLifecycle(t *testing.T) {
	requireServer(t)

	// Two independent homes: the caller and the callee. Each logs in and
	// identifies to get its canonical member id, which the WebSocket upgrade
	// uses as the presence identity via ?member= (PR-B1), and each carries its
	// own cookie jar so the two sessions never cross.
	callerHome := createHome(t)
	calleeHome := createHome(t)
	callerClient := loginHome(t, callerHome, "caller")
	calleeClient := loginHome(t, calleeHome, "answerer")

	callerWS := callerClient.dialWS("caller")
	defer callerWS.close()
	calleeWS := calleeClient.dialWS("callee")
	defer calleeWS.close()

	// The callee's single room is deterministic: "home-<calleeHome>". Every
	// participant admitted to this call is admitted to exactly this one room
	// (Requirement 9.1: one room per home line).
	wantRoom := "home-" + strconv.Itoa(calleeHome.HomeNumber)

	// --- dial: caller -> callee -------------------------------------------
	callerWS.send(map[string]any{
		"type":       "DIAL",
		"targetHome": calleeHome.HomeNumber,
	})

	// The callee's browser rings (mechanical bell). This confirms the dial fan
	// out reached the present member before anyone picks up.
	calleeWS.waitFor("RING", nil, 5*time.Second)

	// --- pickup: callee answers -------------------------------------------
	calleeWS.send(map[string]any{"type": "PICKUP"})

	// Requirement 9.1 + 9.3: on pickup the room is created and the answering
	// member is admitted to it. The answerer receives a JOIN_ROOM naming the
	// callee's one room ("home-<number>"), carrying a scoped per-participant
	// access token minted for exactly that room.
	//
	// Note on the remote caller (Requirement 9.2): the call service admits the
	// caller too — it mints a second, distinct scoped token under the DIALING
	// MEMBER's id (PR-E5) and emits an Admit for that member in the caller
	// home. The hub delivers that JOIN_ROOM point-to-point to the dialing
	// member's connection. So the caller's browser receives its own JOIN_ROOM
	// for the SAME (callee's) room, with a token distinct from the answerer's,
	// and actually joins the LiveKit room — giving both ends audio. We assert
	// that caller-side JOIN_ROOM directly below rather than inferring the
	// caller's participation from its Active transition alone.
	var answererJoin joinRoom
	calleeWS.waitFor("JOIN_ROOM", &answererJoin, 5*time.Second)

	if answererJoin.Room != wantRoom {
		t.Fatalf("answerer JOIN_ROOM room = %q, want %q (one room per home line)", answererJoin.Room, wantRoom)
	}
	if answererJoin.Token == "" {
		t.Fatalf("answerer admitted with an empty token; want a scoped per-participant token")
	}
	// The token is a scoped JWT (header.payload.signature). We assert its shape
	// over the wire; signing/scoping is unit-tested in the adapter.
	if n := strings.Count(answererJoin.Token, "."); n != 2 {
		t.Fatalf("answerer token is not a JWT (got %d dots): %q", n, answererJoin.Token)
	}

	// PR-B3 / Requirement 9.2: the remote CALLER also receives a JOIN_ROOM on
	// its own connection, naming the SAME callee room, carrying a NON-EMPTY
	// token that is DISTINCT from the answerer's (scoped per participant). This
	// is the caller-side delivery the earlier wiring stage could not observe;
	// its presence here is what makes the call two-way audible.
	var callerJoin joinRoom
	callerWS.waitFor("JOIN_ROOM", &callerJoin, 5*time.Second)

	if callerJoin.Room != wantRoom {
		t.Fatalf("caller JOIN_ROOM room = %q, want %q (same one room as answerer)", callerJoin.Room, wantRoom)
	}
	if callerJoin.Token == "" {
		t.Fatalf("caller admitted with an empty token; want a scoped per-participant token")
	}
	if n := strings.Count(callerJoin.Token, "."); n != 2 {
		t.Fatalf("caller token is not a JWT (got %d dots): %q", n, callerJoin.Token)
	}
	if callerJoin.Token == answererJoin.Token {
		t.Fatalf("caller and answerer received the same token %q, want distinct per-participant tokens", callerJoin.Token)
	}
	// PR-F4: each JOIN_ROOM tells the browser which LiveKit URL to connect to.
	if answererJoin.URL == "" || callerJoin.URL == "" {
		t.Fatalf("JOIN_ROOM missing the LiveKit url (answerer %q, caller %q)", answererJoin.URL, callerJoin.URL)
	}

	// Requirement 9.2: both ends agree the call is up, i.e. the caller and the
	// answerer are both participants on the callee's one room. The caller
	// transitions Dialing -> Active only because it was admitted to that room.
	calleeWS.waitForCallState("Active", 5*time.Second)
	callerWS.waitForCallState("Active", 5*time.Second)

	// --- hangup: last participant out -> room teardown --------------------
	// Requirement 9.3 / 9.5: when the last participant hangs up the room is
	// closed and both ends return to Idle. We observe teardown through the
	// public surface as both lines going Idle.
	calleeWS.send(map[string]any{"type": "HANGUP"})

	calleeWS.waitForCallState("Idle", 5*time.Second)
	callerWS.waitForCallState("Idle", 5*time.Second)
}
