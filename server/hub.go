package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/services"
)

// Hub is the WebSocket connection registry. It owns every live connection,
// grouped per home so events (today: WHOS_HOME) fan out to exactly the members
// of one home and never leak across homes. The Hub drives the PresenceService
// on connect / heartbeat / disconnect and, in turn, implements
// services.PresenceBroadcaster so the service can push "who's home" updates
// back out to the connections this Hub holds.
//
// Onion rule: the Hub lives in the outer server layer and depends inward on
// services; the service depends on the Hub only through the
// PresenceBroadcaster interface it owns, so nothing points outward.
type Hub struct {
	presence services.PresenceService
	call     services.CallService
	// auth resolves the Home Session cookie presented on the upgrade handshake.
	// It replaces the temporary ?home=&member= trust seam: the authenticated
	// HOME comes from the resolved session, never from an attacker-controllable
	// query param.
	auth services.AuthService

	// origins is the WebSocket origin policy consulted by originAllowed in
	// ServeWS. It is injected from the composition root; the hub never reads
	// config itself.
	origins OriginPolicy

	// liveKitPublicURL is the browser-facing LiveKit URL attached to every
	// JOIN_ROOM (PR-F4). It is injected from config at the composition root;
	// the call service never sees it, since it is an infrastructure detail of
	// how browsers reach the media server.
	liveKitPublicURL string

	mu sync.RWMutex
	// conns maps a home to the set of its live connections, keyed by ConnID.
	conns map[models.HomeNumber]map[services.ConnID]*wsConn

	// nextID backs monotonic ConnID allocation; a connection's identity is
	// internal to this process (it keys the per-connection session row).
	nextID atomic.Uint64
}

// wsConn is a single live WebSocket connection tracked by the Hub.
type wsConn struct {
	id     services.ConnID
	home   models.HomeNumber
	member models.MemberID
	conn   *websocket.Conn
	// sessionHash is the stored hash of the login session token presented on
	// the upgrade (never the plaintext). A rekey keeps the connections of the
	// session that made the change and revokes the rest (PR-H4).
	sessionHash []byte

	// writeMu serializes writes: a connection may be written to by a broadcast
	// goroutine and the read loop concurrently, and the websocket library
	// forbids concurrent writers.
	writeMu sync.Mutex
}

// OriginPolicy decides which browser origins may open a WebSocket (CSRF
// protection on the upgrade handshake).
type OriginPolicy struct {
	// Allowed is the explicit allowlist of origin host[:port] patterns
	// (coder/websocket OriginPatterns semantics, path.Match). It includes the
	// service's own public host when configured.
	Allowed []string
	// AllowPrivateLAN additionally allows any loopback or RFC1918-private IP
	// origin on any port. It is code rather than an Allowed entry because
	// path.Match cannot express numeric IP ranges, and it is OFF unless the
	// environment turns it on (local compose does, for two-computer LAN use).
	AllowPrivateLAN bool
}

// NewHub constructs a Hub over the presence and call services. The caller is
// responsible for wiring the Hub back into the presence service as its
// broadcaster and into the call service as its call broadcaster (both have a
// mutual dependency with the hub); server.New does this. liveKitPublicURL is
// the browser-facing LiveKit URL sent with every JOIN_ROOM.
func NewHub(presence services.PresenceService, call services.CallService, auth services.AuthService, origins OriginPolicy, liveKitPublicURL string) *Hub {
	return &Hub{
		presence:         presence,
		call:             call,
		auth:             auth,
		origins:          origins,
		liveKitPublicURL: liveKitPublicURL,
		conns:            make(map[models.HomeNumber]map[services.ConnID]*wsConn),
	}
}

// BroadcastWhosHome implements services.PresenceBroadcaster. It sends a
// WHOS_HOME message to every live connection of the given home. Delivery is
// strictly scoped to the one home's connection set, so presence never leaks
// across homes. A failed write is logged and the connection left for the read
// loop / reaper to clean up; one dead connection never blocks the rest.
func (h *Hub) BroadcastWhosHome(home models.HomeNumber, members []models.Member) {
	msg := newWhosHomeMessage(members)

	// Snapshot the target home's connections under the lock, then write without
	// holding it so a slow client can't stall other broadcasts.
	h.mu.RLock()
	set := h.conns[home]
	targets := make([]*wsConn, 0, len(set))
	for _, c := range set {
		targets = append(targets, c)
	}
	h.mu.RUnlock()

	for _, c := range targets {
		if err := c.write(context.Background(), msg); err != nil {
			log.Printf("ws: broadcast WHOS_HOME to %s (home %d): %v", c.id, home, err)
		}
	}
}

// fanout writes msg to every live connection of home. It snapshots the target
// home's connections under the read lock, then writes without holding it so one
// slow client never stalls the rest. Delivery is strictly scoped to the one
// home so call signaling never leaks across homes.
func (h *Hub) fanout(home models.HomeNumber, label string, msg any) {
	h.mu.RLock()
	set := h.conns[home]
	targets := make([]*wsConn, 0, len(set))
	for _, c := range set {
		targets = append(targets, c)
	}
	h.mu.RUnlock()

	for _, c := range targets {
		if err := c.write(context.Background(), msg); err != nil {
			log.Printf("ws: broadcast %s to %s (home %d): %v", label, c.id, home, err)
		}
	}
}

// BroadcastRing implements services.CallBroadcaster. It rings the mechanical
// bell in every present member's browser for the dialed home, carrying the
// caller's home and (when set) its name for caller ID.
func (h *Hub) BroadcastRing(home models.HomeNumber, fromHome models.HomeNumber, fromName string) {
	h.fanout(home, msgTypeRing, newRingMessage(fromHome, fromName))
}

// StopRing implements services.CallBroadcaster. It silences the mechanical bell
// in the home's browsers (the call was answered or the caller hung up during
// ring).
func (h *Hub) StopRing(home models.HomeNumber) {
	h.fanout(home, msgTypeStopRing, newStopRingMessage())
}

// BroadcastCallState implements services.CallBroadcaster. It pushes the home's
// current line state to its members so their UI reflects the transition.
func (h *Hub) BroadcastCallState(home models.HomeNumber, state models.LineState) {
	h.fanout(home, msgTypeCallState, newCallStateMessage(state))
}

// BroadcastOnTheLine implements services.CallBroadcaster. It pushes the current
// "who's on the line" roster to the home's members.
func (h *Hub) BroadcastOnTheLine(home models.HomeNumber, members []models.Member) {
	h.fanout(home, msgTypeOnTheLine, newOnTheLineMessage(members))
}

// Admit implements services.CallBroadcaster. It delivers a JOIN_ROOM carrying
// the LiveKit room, a scoped per-participant token, and the hub's configured
// browser-facing LiveKit URL to the connection(s) that should join on behalf
// of identity in home. The token is scoped to a single participant, so
// delivery is targeted — never a blanket home fan-out of one
// participant's token.
//
// There are two kinds of admission, distinguished by the identity:
//
//   - A MEMBER is named by its member id. This covers the answering /
//     party-line-joining member and, normally, the REMOTE CALLER too: the
//     caller is admitted under the id of the member who dialed (PR-E5 /
//     D-PR-E5), with home here being the caller's home. The JOIN_ROOM goes
//     point-to-point to the ONE connection in home whose member id matches, so
//     only that member's browser joins the room (and only it holds that
//     token). Other tabs/browsers in the same home receive nothing, so two
//     connections never join LiveKit under one identity.
//   - FALLBACK: when the call service has no remembered dialing member, the
//     remote caller is named by a synthetic per-home identity
//     ("caller-<callerHome>", see services.CallerParticipantIdentity). No
//     connection registers under that id, so matching by member id would
//     deliver to nobody. Instead the JOIN_ROOM is fanned to every live
//     connection of the caller's home. The token is still scoped to the one
//     (callee's) room, so it grants nothing beyond that single line.
//
// A member admission with no matching live connection is a safe no-op.
func (h *Hub) Admit(home models.HomeNumber, identity string, room string, token string) {
	msg := newJoinRoomMessage(room, token, h.liveKitPublicURL)

	// A synthetic (fallback) remote-caller admission has no member-id
	// connection to match; fan the JOIN_ROOM to the caller home's live
	// connections. A member admission (including the normal caller admission
	// by dialing member id) targets the one matching connection.
	fanToHome := services.IsCallerParticipantIdentity(identity)

	h.mu.RLock()
	set := h.conns[home]
	targets := make([]*wsConn, 0, len(set))
	for _, c := range set {
		if fanToHome || string(c.member) == identity {
			targets = append(targets, c)
		}
	}
	h.mu.RUnlock()

	for _, c := range targets {
		if err := c.write(context.Background(), msg); err != nil {
			log.Printf("ws: admit %s (home %d, identity %s): %v", c.id, home, identity, err)
		}
	}
}

// MachineAnswered implements services.CallBroadcaster. It delivers
// MACHINE_ANSWERED (the voicemail token, callee home, max length, and whether a
// greeting exists) to the dialing member's connection in callerHome only, so
// the token never reaches a housemate's browser. With no known dialing member
// ("") it falls back to every connection of callerHome, mirroring the
// synthetic-caller Admit fallback. A member with no live connection is a safe
// no-op (the token then just expires). The token is never logged.
func (h *Hub) MachineAnswered(callerHome models.HomeNumber, callerMember models.MemberID, offer services.VoicemailOffer) {
	msg := newMachineAnsweredMessage(offer)

	h.mu.RLock()
	set := h.conns[callerHome]
	targets := make([]*wsConn, 0, len(set))
	for _, c := range set {
		if callerMember == "" || c.member == callerMember {
			targets = append(targets, c)
		}
	}
	h.mu.RUnlock()

	for _, c := range targets {
		if err := c.write(context.Background(), msg); err != nil {
			log.Printf("ws: machine answered %s (home %d, member %s): %v", c.id, callerHome, callerMember, err)
		}
	}
}

// BroadcastMessageWaiting implements services.MachineBroadcaster. It pushes the
// answering-machine message-waiting indicator to every live connection of the
// home so the blinking message light reflects the inbox state. Delivery is
// scoped to the one home.
func (h *Hub) BroadcastMessageWaiting(home models.HomeNumber, waiting bool) {
	h.fanout(home, msgTypeMessageWaiting, newMessageWaitingMessage(waiting))
}

// BroadcastPhonebookChanged pushes a payload-free PHONEBOOK_CHANGED signal to
// every live connection of the home whose phonebook just changed (a contact
// added, edited, or deleted). Delivery is strictly scoped to the one home via
// fanout, so a phonebook change never leaks across homes (phonebooks are
// per-home, Req 6.5 / PR-D4). Each client re-fetches that home's contacts over
// the existing REST endpoint on receipt — the socket carries only the signal.
func (h *Hub) BroadcastPhonebookChanged(home models.HomeNumber) {
	h.fanout(home, msgTypePhonebookChanged, newPhonebookChangedMessage())
}

// BroadcastHomeUpdated pushes the home's new display name to every live
// connection of the home (PR-H4) so each header updates right away.
func (h *Hub) BroadcastHomeUpdated(home models.HomeNumber, homeName string) {
	h.fanout(home, msgTypeHomeUpdated, newHomeUpdatedMessage(homeName))
}

// RevokeSessions sends SESSION_REVOKED to every live connection of home that
// was NOT opened with the kept session (keepSessionHash), then closes it
// (PR-H4 rekey). Closing goes through cleanup, so presence.Leave runs and a
// member on an active call leaves it through the normal disconnect path.
// Connections of the kept session (the browser that made the change, in any
// tab) are untouched. The close handshake runs in the background so the
// rekey response is not held up by slow clients.
func (h *Hub) RevokeSessions(home models.HomeNumber, keepSessionHash []byte, reason string) {
	h.mu.RLock()
	set := h.conns[home]
	targets := make([]*wsConn, 0, len(set))
	for _, c := range set {
		if !bytes.Equal(c.sessionHash, keepSessionHash) {
			targets = append(targets, c)
		}
	}
	h.mu.RUnlock()

	msg := newSessionRevokedMessage(reason)
	for _, c := range targets {
		go func(c *wsConn) {
			ctx := context.Background()
			if err := c.write(ctx, msg); err != nil {
				log.Printf("ws: send %s to %s (home %d): %v", msgTypeSessionRevoked, c.id, home, err)
			}
			h.cleanup(ctx, c, websocket.StatusPolicyViolation, "session revoked")
		}(c)
	}
}

// ServeWS upgrades an HTTP request to a WebSocket, registers the connection for
// its (home, member), and runs the presence lifecycle for its lifetime.
//
// The authenticated HOME is resolved from the Home Session cookie — not a query
// param — so an unauthenticated or forged upgrade is refused (401) before any
// presence session is opened (Req 18.5). WHO within the home is the canonical
// Member id the client sends as ?member=<id> (the UUID from the identify step);
// that id — not the session's remembered display name — is the presence
// identity, because the presence store keys its session row on the member id
// and a non-UUID name makes the join fail (PR-B1). A missing/empty ?member= is
// refused (400): the client must send its member id. The id is
// non-authenticating (the home was already authenticated from the cookie). The
// handler blocks until the connection closes, at which point the member is
// marked absent.
func (h *Hub) ServeWS(w http.ResponseWriter, r *http.Request) {
	token := sessionTokenFromRequest(r)
	session, err := h.auth.ResolveSession(r.Context(), token)
	if err != nil {
		// Fail closed: an absent/unknown/expired/revoked cookie refuses the
		// upgrade. A 401 (not 400) signals the client to return to login.
		http.Error(w, "not logged in", http.StatusUnauthorized)
		return
	}
	home := session.Home
	member := resolveWSMember(session, r)
	if member == "" {
		// A member id is required to open a presence session; the client must
		// send it as ?member=<id> (the canonical UUID from the identify step).
		http.Error(w, "missing member identity", http.StatusBadRequest)
		return
	}

	// Origin gate (CSRF protection on the upgrade handshake). We can't express
	// the private-LAN allowance as a coder/websocket OriginPattern because its
	// matcher is path.Match, which has no notion of numeric IP ranges. So we
	// run our OWN origin check here, BEFORE Accept, and only then call Accept
	// with InsecureSkipVerify (we have already validated the origin). The check
	// allows:
	//   - an absent Origin (same-origin / non-browser clients), and
	//   - when the private-LAN flag is on, a loopback or RFC1918-private LAN
	//     host on any port (so the app works from another computer on a
	//     home/office network), and
	//   - any host[:port] that matches the configured explicit allowlist.
	// Any other origin is rejected (403) before any handler runs, preserving
	// CSRF protection.
	if !originAllowed(r.Header.Get("Origin"), h.origins) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		// The origin was already validated by originAllowed above, so the
		// library's own (path.Match-only) origin check is skipped. This is NOT
		// a blanket skip: nothing reaches Accept unless originAllowed passed.
		InsecureSkipVerify: true,
	})
	if err != nil {
		// Accept already wrote a response on failure.
		return
	}

	c := &wsConn{
		id:          h.allocID(),
		home:        home,
		member:      member,
		conn:        conn,
		sessionHash: services.SessionTokenHash(token),
	}

	h.register(c)
	// Mark present (upsert session + broadcast WHOS_HOME). If the join fails
	// (e.g. the member/home is unknown) there is nothing to be present for, so
	// close out cleanly.
	ctx := r.Context()
	if err := h.presence.Join(ctx, home, member, c.id); err != nil {
		log.Printf("ws: join %s (home %d, member %s): %v", c.id, home, member, err)
		h.cleanup(ctx, c, websocket.StatusInternalError, "join failed")
		return
	}

	// Send this connection the home's current call state before reading, so a
	// refreshed or reconnected page reflects the backend's real line instead
	// of assuming Idle (PR-E6).
	h.sendSnapshot(ctx, c)

	h.readLoop(ctx, c)
}

// sendSnapshot writes the home's current CALL_STATE and ON_THE_LINE roster to
// one connection only (not a home fan-out). A snapshot failure is logged and
// the connection kept: later broadcasts still bring the page up to date.
func (h *Hub) sendSnapshot(ctx context.Context, c *wsConn) {
	view, err := h.call.Snapshot(ctx, c.home)
	if err != nil {
		log.Printf("ws: snapshot %s (home %d): %v", c.id, c.home, err)
		return
	}
	state := view.State
	if state == "" {
		state = models.StateIdle
	}
	if err := c.write(ctx, newCallStateMessage(state)); err != nil {
		log.Printf("ws: snapshot CALL_STATE to %s (home %d): %v", c.id, c.home, err)
		return
	}
	if err := c.write(ctx, newOnTheLineMessage(view.OnTheLine)); err != nil {
		log.Printf("ws: snapshot ON_THE_LINE to %s (home %d): %v", c.id, c.home, err)
	}
}

// readLoop consumes inbound frames for a connection until it closes or errors,
// dispatching each by message type. HEARTBEAT touches the session so presence
// stays live; unknown/not-yet-implemented types are ignored so the codec is
// forward-compatible. On exit the connection is unregistered and the member is
// marked absent.
func (h *Hub) readLoop(ctx context.Context, c *wsConn) {
	defer h.cleanup(ctx, c, websocket.StatusNormalClosure, "")

	for {
		_, data, err := c.conn.Read(ctx)
		if err != nil {
			// Normal close or client/network drop; stop reading and let the
			// deferred cleanup mark the member absent.
			return
		}

		var env inboundEnvelope
		if err := json.Unmarshal(data, &env); err != nil {
			log.Printf("ws: %s bad message: %v", c.id, err)
			continue
		}

		switch env.Type {
		case msgTypeHeartbeat:
			if err := h.presence.Heartbeat(ctx, c.id); err != nil {
				// A missing session means we were reaped; nothing more to do
				// here, the read will soon fail or the client will reconnect.
				log.Printf("ws: heartbeat %s: %v", c.id, err)
			}
		case msgTypeDial:
			h.handleDial(ctx, c, data)
		case msgTypePickup:
			h.handlePickup(ctx, c)
		case msgTypeHangup:
			h.handleHangup(ctx, c)
		default:
			// Unknown/not-yet-handled types are ignored rather than erroring so
			// older/newer clients coexist.
		}
	}
}

// handleDial drives a DIAL intent from the connection's member: it parses the
// target home from the message body and asks the call service to dial. The
// service fans out RING / CALL_STATE through this hub, so the handler only
// needs to log a failure (a busy line is reported to the caller via the Busy
// CALL_STATE the service broadcasts). The call runs on a context detached from
// the request so a transition that outlives the read tick still completes.
func (h *Hub) handleDial(ctx context.Context, c *wsConn, data []byte) {
	var body dialBody
	if err := json.Unmarshal(data, &body); err != nil {
		log.Printf("ws: dial %s: bad body: %v", c.id, err)
		return
	}
	to := models.HomeNumber(body.TargetHome)
	if !to.Valid() {
		log.Printf("ws: dial %s: invalid target home %d", c.id, body.TargetHome)
		return
	}
	if _, err := h.call.Dial(context.WithoutCancel(ctx), c.home, c.member, to); err != nil {
		// Busy / not-in-service are normal outcomes already surfaced to the
		// caller via the broadcast CALL_STATE; log for visibility.
		log.Printf("ws: dial %s (home %d -> %d): %v", c.id, c.home, to, err)
	}
}

// handlePickup drives a PICKUP intent: the member answers (or joins) the call
// ringing/active on their own home. The service broadcasts the resulting
// CALL_STATE / ON_THE_LINE through this hub.
func (h *Hub) handlePickup(ctx context.Context, c *wsConn) {
	if _, err := h.call.Pickup(context.WithoutCancel(ctx), c.home, c.member); err != nil {
		log.Printf("ws: pickup %s (home %d): %v", c.id, c.home, err)
	}
}

// handleHangup drives a HANGUP intent: the member leaves the call on their own
// home. The service tears down the room / returns the line to Idle when the
// last participant drops and broadcasts the resulting state.
func (h *Hub) handleHangup(ctx context.Context, c *wsConn) {
	if _, err := h.call.Hangup(context.WithoutCancel(ctx), c.home, c.member); err != nil {
		log.Printf("ws: hangup %s (home %d): %v", c.id, c.home, err)
	}
}

// cleanup unregisters a connection, marks the member absent (Leave), and closes
// the socket. It is idempotent via the registry: a second call finds nothing to
// remove. Leave handles the WHOS_HOME rebroadcast and the disconnect-is-hangup
// seam.
func (h *Hub) cleanup(ctx context.Context, c *wsConn, code websocket.StatusCode, reason string) {
	if !h.unregister(c) {
		return
	}
	// Use a context detached from the request so Leave still runs its store
	// writes + broadcast even though the request context is already cancelled
	// by the closing connection.
	if err := h.presence.Leave(context.WithoutCancel(ctx), c.id); err != nil {
		log.Printf("ws: leave %s (home %d): %v", c.id, c.home, err)
	}
	_ = c.conn.Close(code, reason)
}

// register adds a connection to its home's set.
func (h *Hub) register(c *wsConn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	set := h.conns[c.home]
	if set == nil {
		set = make(map[services.ConnID]*wsConn)
		h.conns[c.home] = set
	}
	set[c.id] = c
}

// unregister removes a connection from its home's set, returning false if it
// was already gone (so cleanup runs exactly once).
func (h *Hub) unregister(c *wsConn) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	set := h.conns[c.home]
	if set == nil {
		return false
	}
	if _, ok := set[c.id]; !ok {
		return false
	}
	delete(set, c.id)
	if len(set) == 0 {
		delete(h.conns, c.home)
	}
	return true
}

// allocID mints a process-unique ConnID for a new connection.
func (h *Hub) allocID() services.ConnID {
	return services.ConnID("conn-" + itoa(h.nextID.Add(1)))
}

// write serializes a single JSON message to the connection. The websocket
// library forbids concurrent writers, so broadcasts and any read-loop replies
// are mutually excluded per connection.
func (c *wsConn) write(ctx context.Context, v any) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return wsjson.Write(ctx, c.conn, v)
}

// resolveWSMember decides WHO within the authenticated home a connection
// identifies: the canonical Member id the client sends as the ?member=<id>
// query value (the UUID resolved at the identify step). This id — not the
// session's remembered display name — is the PRESENCE identity passed to
// PresenceService.Join, because the presence store keys its session row on the
// member id (a UUID) and a non-UUID display name makes the join fail (PR-B1).
// The remembered display name stays convenience data for restore/UI only;
// WHOS_HOME / ON_THE_LINE still show names because they project the member's
// name from the store by id, so rosters are unaffected.
//
// The id is non-authenticating — the home was already authenticated from the
// cookie — so this only labels the presence session; it never grants access.
// It returns "" when no ?member= id is supplied, in which case ServeWS refuses
// the upgrade (the client must send its member id).
func resolveWSMember(_ models.AuthSession, r *http.Request) models.MemberID {
	if member := r.URL.Query().Get("member"); member != "" {
		return models.MemberID(member)
	}
	return ""
}

// originAllowed decides whether a WebSocket upgrade from the given Origin
// header is authorized. It is the explicit origin check that replaces
// coder/websocket's OriginPatterns gate, because path.Match (what the library
// uses) cannot express numeric IP ranges and so cannot allow the private-LAN
// hosts this app is used from.
//
// The rules, in order:
//
//   - An EMPTY origin is allowed: same-origin browser requests and non-browser
//     clients (e.g. the Go test dialer when it sends no Origin) carry no Origin
//     header, and these are not cross-site.
//   - Only when policy.AllowPrivateLAN is on (PARTYLINE_WS_ALLOW_PRIVATE_LAN),
//     a PRIVATE-LAN origin is allowed on ANY port: if the origin's host parses
//     as an IP that is loopback or RFC1918-private (10/8, 172.16/12,
//     192.168/16, plus IPv6 loopback and unique-local), the app is being opened
//     from another computer on a home/office network. Local compose turns this
//     on so a second computer works at the host's LAN address; production
//     leaves it off.
//   - Otherwise the origin must match the configured explicit allowlist
//     (host[:port] patterns, coder/websocket OriginPatterns semantics via
//     path.Match, case-insensitive on the host). The allowlist carries the
//     service's own public host plus any PARTYLINE_ALLOWED_WS_ORIGINS entries.
//
// Any other origin (e.g. http://evil.example.com, or a LAN IP with the flag
// off) is REJECTED, preserving CSRF protection on the upgrade.
func originAllowed(origin string, policy OriginPolicy) bool {
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if policy.AllowPrivateLAN && hostIsPrivateOrLoopback(u.Hostname()) {
		return true
	}
	return originMatchesAllowlist(u.Host, policy.Allowed)
}

// hostIsPrivateOrLoopback reports whether host (a hostname with no port) is a
// numeric IP that is loopback or RFC1918/ULA private. A non-IP hostname (e.g.
// "localhost") returns false here and is handled by the explicit allowlist
// instead, since this allowance is specifically the private-LAN IP case.
func hostIsPrivateOrLoopback(host string) bool {
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	// IsPrivate covers all three RFC1918 ranges (10/8, 172.16/12, 192.168/16)
	// and the IPv6 unique-local range (fc00::/7); IsLoopback covers 127/8 and
	// ::1.
	return ip.IsLoopback() || ip.IsPrivate()
}

// originMatchesAllowlist reports whether the origin host[:port] matches any
// configured allowlist pattern, following coder/websocket's OriginPatterns
// semantics: path.Match against the host, case-insensitive. A pattern with no
// port matches the host regardless of its port; a pattern with a port must
// match host and port.
func originMatchesAllowlist(originHost string, allowed []string) bool {
	originHost = strings.ToLower(originHost)
	originHostNoPort := originHost
	if h, _, err := net.SplitHostPort(originHost); err == nil {
		originHostNoPort = h
	}
	for _, pattern := range allowed {
		p := strings.ToLower(strings.TrimSpace(pattern))
		if p == "" {
			continue
		}
		candidate := originHost
		// A pattern without a port is matched against the host alone so an
		// entry like "localhost" allows any port, mirroring the intent of the
		// existing bare-host defaults.
		if !strings.Contains(p, ":") {
			candidate = originHostNoPort
		}
		if ok, err := path.Match(p, candidate); err == nil && ok {
			return true
		}
	}
	return false
}

// itoa is a tiny wrapper kept local so the hub's intent reads cleanly; it
// avoids pulling strconv noise into the ConnID allocation.
func itoa(u uint64) string {
	if u == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for u > 0 {
		i--
		buf[i] = byte('0' + u%10)
		u /= 10
	}
	return string(buf[i:])
}
