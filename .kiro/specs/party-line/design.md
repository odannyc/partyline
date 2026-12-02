# Design Document: Party Line

## Overview

**Party Line** is a web app that resurrects the lost social texture of the household landline. Where a cell phone reaches a *person*, Party Line resurrects reaching a *place*: a call rings a whole house, anyone present can pick up, multiple housemates can share one call at once (a party line / listen-in), there is a hard busy signal (one line per house), and a household answering machine with a custom recorded greeting. It is built for the **Kiroween 2026 Resurrection** category — reviving the shared-line, place-based telephony of the landline era with a light-spooky, retro-faithful aesthetic.

The system is a Go backend organized with Domain-Driven Design, a Postgres database accessed through sqlc-generated queries, and a TypeScript + React frontend presenting a skeuomorphic retro handset. Real-time presence, ring signaling, and call-control messages flow over WebSockets. Audio is handled by **LiveKit**, whose primitives (room, participant, track) map 1:1 onto the household shared-line model — a call *is* a LiveKit room, every member who picks up *is* a participant, the remote caller *is* a participant, and the server mixes the audio. The answering machine captures messages through LiveKit egress (server-side recording). Everything runs under `docker compose up` locally, with Postgres swappable (e.g. SQLite) via configuration and media/storage kept on local Docker volumes.

The build is a solo effort over roughly five weeks, scoped so the full experience — create a home, see who's home, dial, ring, party line, busy, answering machine — can be demonstrated end-to-end in under three minutes. Public/PSTN deployment is deliberately deferred; the target is a faithful, self-contained local demo. The `/.kiro` directory is committed (never gitignored) as part of the submission.

## Architecture

```mermaid
graph TD
    subgraph Browser["Browser (TypeScript + React)"]
        UI[Retro Handset UI<br/>phonebook / who's home / who's on the line]
        WSC[WebSocket Client<br/>presence + signaling]
        LKC[LiveKit Client SDK<br/>mic + mixed audio]
        REC[MediaRecorder<br/>greeting capture]
    end

    subgraph Backend["Go Backend (onion architecture)"]
        HTTP[server: HTTP API<br/>auth / homes / phonebook / machine]
        WSS[server: WebSocket Hub<br/>presence + ring + call events]
        APP[partyline/services<br/>home, presence, call, machine]
        DOM[partyline/models + partyline/store<br/>Home, Member, Line/Call State Machine, Phonebook, Machine, store interfaces]
        LKS[LiveKit Service<br/>room + token + egress control]
    end

    subgraph Data["Persistence & Media (Docker volumes)"]
        PG[(Postgres via sqlc)]
        VOL[Storage Volume<br/>greetings + messages]
    end

    subgraph Media["LiveKit (Docker Compose)"]
        ROOM[LiveKit Server<br/>1 room per home line]
        EGR[Egress<br/>server-side recording]
    end

    UI --> WSC
    UI --> LKC
    REC --> HTTP
    WSC <--> WSS
    LKC <--> ROOM
    HTTP --> APP
    WSS --> APP
    APP --> DOM
    APP --> LKS
    APP --> PG
    LKS --> ROOM
    LKS --> EGR
    EGR --> VOL
    HTTP --> VOL
    ROOM -. webhooks .-> WSS
```

### Component Responsibilities

- **Retro Handset UI (React)** — Skeuomorphic handset, dial pad, mechanical bell on incoming calls, "who's home" and "who's on the line" panels, phonebook editor, answering-machine panel (record greeting, message-waiting light, playback/delete). Plays prerecorded pickup (handset-lift) and hangup (receiver-down clunk) sounds on the respective transitions.
- **WebSocket Client** — Maintains the live session (presence heartbeat), receives ring events and call-state updates, sends dial/pickup/hangup intents.
- **LiveKit Client SDK** — Publishes the local microphone track and subscribes to the server-mixed audio once a participant joins the home's room.
- **MediaRecorder** — Records the outgoing greeting in-browser, supports preview, and uploads the accepted take to the backend.
- **HTTP API (`server`)** — REST handlers (plus the domain<->http translation layer) for home creation/login, member identity, phonebook CRUD, greeting upload, message listing/playback/deletion, and LiveKit access-token minting; delegates to `partyline/services`.
- **WebSocket Hub (`server`)** — Connection registry per home; fans out ring events and call-state transitions; tracks presence via heartbeat/disconnect; receives LiveKit webhooks (participant joined/left, egress finished) and reconciles state through the services.
- **Application Services (`partyline/services`)** — Orchestrate domain operations: HomeService (registry + key + login), PresenceService, CallService (the state machine), MachineService (greeting + messages + egress). They depend only on the `partyline/store` interfaces.
- **Domain (`partyline/models` + `partyline/store`)** — Pure business logic and invariants: the `Home`, `Member`, `Phonebook`, `AnsweringMachine` models and the `Line` call-state machine, plus the `partyline/store` data-access interfaces. No framework, http, or I/O dependencies.
- **LiveKit Service** — Thin adapter (constructed in `cmd/server/main.go` and injected inward) that creates/destroys rooms, mints participant tokens, and starts/stops egress recordings.
- **Postgres (sqlc)** — Durable store for homes, members, phonebook contacts, greetings metadata, messages metadata, and persisted line/call state.
- **Storage Volume** — Holds greeting audio files and recorded answering-machine messages on a local Docker volume.
- **LiveKit Server + Egress** — Media mixing (one room per home line) and server-side recording for answering-machine messages.

## Sequence Diagrams

### Dial → Ring → Party-Line Pickup

```mermaid
sequenceDiagram
    participant Caller as Caller (House A member)
    participant WSS as WebSocket Hub
    participant Call as CallService
    participant LK as LiveKit
    participant B1 as House B member 1
    participant B2 as House B member 2

    Caller->>WSS: DIAL { targetHome: B }
    WSS->>Call: dial(fromHome=A, toHome=B)
    Call->>Call: A: Idle->Dialing, B: Idle->Ringing
    Call->>LK: ensureRoom(home=B)
    Call-->>Caller: CALL_STATE { state: Dialing }
    WSS-->>B1: RING { from: A }
    WSS-->>B2: RING { from: A }
    Note over B1,B2: Mechanical bell rings in both browsers
    B1->>WSS: PICKUP
    WSS->>Call: pickup(home=B, member=B1)
    Call->>Call: B: Ringing->Active
    Call->>LK: mint token(B1), token(caller)
    Call-->>Caller: CALL_STATE { state: Active }
    B1->>LK: join room(B), publish mic
    Caller->>LK: join room(B), publish mic
    Note over B1,Caller: Audio flows (server-mixed)
    B2->>WSS: PICKUP (joins existing call)
    WSS->>Call: join(home=B, member=B2)
    Call->>Call: B: Active->Active (party line)
    Call-->>Caller: ON_THE_LINE { members: [B1,B2] }
    B2->>LK: join room(B), publish mic
```

### Ring-Out → Answering Machine

```mermaid
sequenceDiagram
    participant Caller as Caller
    participant Call as CallService
    participant Mach as MachineService
    participant LK as LiveKit
    participant VOL as Storage Volume

    Caller->>Call: dial(toHome=B)
    Call->>Call: B: Idle->Ringing
    Note over Call: ring timer starts (no present member answers)
    Call->>Call: ring timeout fires
    Call->>Mach: routeToMachine(home=B, caller)
    Mach->>LK: play greeting + beep to caller
    Mach->>LK: startEgress(room=B, track=caller mic)
    Note over Caller: Caller leaves a message
    Caller->>Call: hangup
    Call->>Mach: stopEgress
    LK->>VOL: write message audio
    Mach->>Mach: create Message, set message-waiting
    Call->>Call: B: Ringing->Idle
```

### Busy Attempt

```mermaid
sequenceDiagram
    participant C2 as Caller (different call)
    participant Call as CallService

    Note over Call: Home B line already Active with another call
    C2->>Call: dial(toHome=B)
    Call->>Call: isBusy(B)? existing room is a DIFFERENT call -> true
    Call-->>C2: CALL_STATE { state: Busy }
    Note over C2: Busy tone + busy UI
    C2->>Call: hangup
    Call->>Call: C2: Busy->Idle
```

## Components and Interfaces

### CallService (Application)

**Purpose**: Owns the per-home line and drives the call-state machine, enforcing the single-line, party-line, and busy rules.

**Interface**:
```go
type CallService interface {
    Dial(ctx context.Context, from HomeNumber, member MemberID, to HomeNumber) (CallView, error)
    Pickup(ctx context.Context, home HomeNumber, member MemberID) (CallView, error)
    Hangup(ctx context.Context, home HomeNumber, member MemberID) (CallView, error)
    OnRingTimeout(ctx context.Context, home HomeNumber) error
    LineState(ctx context.Context, home HomeNumber) (LineState, error)
}
```

**Responsibilities**:
- Validate dial targets (self-dial, unknown number) and translate to transitions.
- Guarantee one active line per home; classify competing attempts as Busy.
- Allow present housemates to join an Active call (party line) rather than being treated as Busy.
- Start the ring timer and route to the answering machine on timeout with no answer.

### PresenceService (Application)

**Purpose**: Tracks which members are present in each home via live sessions.

**Interface**:
```go
type PresenceService interface {
    Join(ctx context.Context, home HomeNumber, member MemberID, conn ConnID) error
    Heartbeat(ctx context.Context, conn ConnID) error
    Leave(ctx context.Context, conn ConnID) error
    WhosHome(ctx context.Context, home HomeNumber) ([]Member, error)
}
```

**Responsibilities**:
- Mark a member present on WebSocket connect, absent on disconnect/timeout.
- Broadcast the live "who's home" list to all present members on change.

### HomeService (Application)

**Purpose**: Home registry (number allocation), key generation/verification with rate limiting, and member identity.

**Interface**:
```go
type HomeService interface {
    CreateHome(ctx context.Context) (CreatedHome, error) // returns plaintext key ONCE
    Login(ctx context.Context, home HomeNumber, key HouseKey, ip string) (Session, error)
    IdentifyMember(ctx context.Context, home HomeNumber, name string) (Member, error)
}
```

**Responsibilities**:
- Rely on a Postgres identity primary key (starting at 10000) for sequential, collision-safe home numbers — no custom allocation logic in the database.
- Generate an 8-digit integer key in Go, return it once, persist only its hash (grouping is a frontend display concern).
- Enforce per-home login rate limiting; never store or log the key in plaintext.
- Remember returning members per-home by name; accept freeform identity otherwise.

### AuthService (Application)

**Purpose**: Owns the authenticated home Session: it mints, validates, and revokes an opaque server-side session token after a successful login, so a browser stays authenticated to its Home across reloads and can explicitly leave the Home (log out). It sits alongside `HomeService`: `HomeService.Login` still verifies the House Key (with rate limiting); on success the server asks `AuthService` to issue a Session token for the authenticated Home.

**Interface**:
```go
type AuthService interface {
    // IssueSession mints a new opaque session token bound to home, persists
    // only its hash (with an absolute expiry) plus the remembered member name
    // (non-authenticating convenience data; "" when not yet known), and returns
    // the plaintext token exactly once (the caller sets it as an httpOnly
    // cookie). Each call mints an INDEPENDENT session, so two browsers on the
    // same home hold two separate sessions.
    IssueSession(ctx context.Context, home HomeNumber, memberName string) (SessionToken, error)
    // ResolveSession validates a presented token against the stored hash and
    // expiry, returning the authenticated home AND the name remembered on that
    // session (if any). An unknown, revoked, or expired token yields
    // ErrSessionInvalid.
    ResolveSession(ctx context.Context, token string) (AuthSession, error)
    // UpdateSessionName updates the remembered member name on the session for a
    // presented token, affecting that session ONLY (no re-authentication, no
    // effect on other sessions of the same home). An unknown/expired token
    // yields ErrSessionInvalid.
    UpdateSessionName(ctx context.Context, token string, memberName string) error
    // RevokeSession deletes the session for a presented token (Leave Home /
    // logout), affecting that one session only. Revoking an unknown token is a
    // no-op (idempotent).
    RevokeSession(ctx context.Context, token string) error
}

// SessionToken carries the plaintext token returned ONCE at issue; only its
// hash is stored. AuthSession is the resolved session: the authenticated home,
// the remembered (non-authenticating) member name, and the token's expiry.
type SessionToken struct { Plaintext string; ExpiresAt time.Time }
type AuthSession   struct { Home HomeNumber; MemberName string; ExpiresAt time.Time }
```

**Responsibilities**:
- Mint a cryptographically random, opaque token (not a JWT) at login; persist only a SHA-256 hash of it with an absolute expiry, mirroring the hash-only posture of the House Key.
- Resolve a presented token to its authenticated Home for both HTTP requests (via middleware) and the WebSocket upgrade, replacing the temporary `?home=&member=` trust seam.
- Revoke a token on Leave Home so the session cannot be reused; revocation is server-side (deleting the row) so it is effective immediately.
- Scope the Session to a Home, not a Member: the shared-house-key model authenticates a *place*. Member identity (the freeform name) remains non-authenticating and is remembered client-side as today.

### MachineService (Application)

**Purpose**: Household answering machine — greeting, message capture, inbox.

**Interface**:
```go
type MachineService interface {
    SaveGreeting(ctx context.Context, home HomeNumber, audio io.Reader) (Greeting, error) // replaces previous
    RouteToMachine(ctx context.Context, home HomeNumber, caller ParticipantRef) error
    ListMessages(ctx context.Context, home HomeNumber) ([]Message, error)
    PlayMessage(ctx context.Context, home HomeNumber, id MessageID) (io.ReadCloser, error)
    DeleteMessage(ctx context.Context, home HomeNumber, id MessageID) error
}
```

**Responsibilities**:
- Store one outgoing greeting per home (replacing the previous); never answer a busy line.
- On ring-out, play greeting + beep and capture the caller's message via LiveKit egress.
- Maintain the message-waiting indicator; allow any present member to play/delete messages.

### LiveKitService (Infrastructure Adapter)

**Purpose**: Encapsulate LiveKit room, token, and egress operations.

**Interface**:
```go
type LiveKitService interface {
    EnsureRoom(ctx context.Context, home HomeNumber) (RoomName, error)
    MintToken(ctx context.Context, home HomeNumber, identity string) (AccessToken, error)
    StartEgress(ctx context.Context, home HomeNumber, participant string) (EgressID, error)
    StopEgress(ctx context.Context, egress EgressID) (RecordingRef, error)
    CloseRoom(ctx context.Context, home HomeNumber) error
}
```

**Responsibilities**:
- Map each home line to exactly one LiveKit room.
- Mint scoped participant access tokens for pickups and the remote caller.
- Start/stop server-side recording for answering-machine messages.

## Data Models

```mermaid
erDiagram
    HOME ||--o{ MEMBER : "has"
    HOME ||--o{ PHONEBOOK_CONTACT : "saves"
    HOME ||--o| GREETING : "has one"
    HOME ||--o{ MESSAGE : "inbox"
    HOME ||--o| LINE : "one line"
    MEMBER ||--o{ SESSION : "opens"
    HOME ||--o{ AUTH_SESSION : "authenticated by"

    HOME {
        int home_number PK "identity, >=10000"
        bytea key_hash "hash of 8-digit int key"
        timestamptz created_at
    }
    MEMBER {
        uuid id PK
        int home_number FK
        text name
        timestamptz last_seen_at
    }
    PHONEBOOK_CONTACT {
        uuid id PK
        int home_number FK
        text name
        int number "5-digit target"
    }
    GREETING {
        uuid id PK
        int home_number FK
        text storage_path
        timestamptz created_at
    }
    MESSAGE {
        uuid id PK
        int home_number FK
        int from_home "nullable"
        text storage_path
        bool played
        timestamptz created_at
    }
    SESSION {
        uuid id PK
        uuid member_id FK
        text conn_id
        timestamptz connected_at
        timestamptz last_heartbeat_at
    }
    AUTH_SESSION {
        uuid id PK
        int home_number FK
        text member_name "remembered name, non-authenticating, nullable"
        bytea token_hash "SHA-256 of opaque token"
        timestamptz created_at
        timestamptz expires_at
    }
    LINE {
        int home_number PK
        text state "Idle|Ringing|Dialing|Active|Busy"
        int peer_home "the other end, nullable"
        text room_name "LiveKit room, nullable"
        timestamptz updated_at
    }
```

### Validation Rules

- **HOME.home_number** — Integer ≥ 10000, unique, produced by a standard Postgres auto-increment (identity) primary key starting at 10000; sequential and collision-safe with no custom database logic.
- **HOME.key_hash** — Always a password-hash (bcrypt or argon2) of the 8-digit integer key; the plaintext key is never persisted or logged, and the key is stored/compared as an `int` (grouped formatting is frontend-only).
- **MEMBER.name** — Non-empty freeform text; `(home_number, name)` is treated as the identity key for returning members.
- **PHONEBOOK_CONTACT.number** — Valid 5-digit home number; editable by any present member of the owning home; this is per-home, not a global directory.
- **GREETING** — At most one active greeting per home; saving a new one replaces the previous (old file eligible for cleanup).
- **MESSAGE** — `from_home` may be null (unknown/withheld); `played=false` contributes to the message-waiting indicator.
- **LINE.state** — Exactly one of the five states; `room_name` is non-null only when `state ∈ {Ringing, Dialing, Active}`; a home has exactly one LINE row (the single shared line).
- **AUTH_SESSION.token_hash** — SHA-256 hash of a cryptographically random opaque token; the plaintext token is returned exactly once at login (set as an httpOnly cookie) and never persisted or logged. A row is valid only while `now() < expires_at`; Leave Home deletes exactly that one row (immediate, per-browser server-side revocation that never affects another browser's row for the same home). `member_name` is remembered, non-authenticating convenience data stored on the row so a reload restores the name as well as the home; it is nullable ("" until the member identifies) and never gates access. The AUTH_SESSION (authentication to a Home) is distinct from the presence SESSION (a live WebSocket/heartbeat connection): each logged-in browser holds its OWN AUTH_SESSION (two people on the same home hold two rows) and may open/close many presence SESSIONs over its lifetime.

## Algorithmic Pseudocode

### Home Number Allocation (sequential, collision-safe)

Home numbers come straight from a standard Postgres auto-increment (identity) column — there is **no custom allocation logic, function, or stored procedure in the database**. The `homes` table declares its primary key as a `GENERATED ... AS IDENTITY` (equivalently `BIGSERIAL`) column whose sequence starts at `10000`. Postgres guarantees each `INSERT` receives a unique, monotonically increasing value even under concurrent inserts, which gives sequential, collision-safe allocation for free. The Go side simply inserts a row and reads back the generated number via `INSERT ... RETURNING home_number`.

```go
// No allocator function: the number is produced by the INSERT itself.
// sqlc-generated query (conceptually):
//   -- name: CreateHome :one
//   INSERT INTO homes (key_hash) VALUES ($1) RETURNING home_number;
```

**Schema note (migration, not runtime logic):**
```sql
CREATE TABLE homes (
    home_number BIGINT GENERATED ALWAYS AS IDENTITY (START WITH 10000) PRIMARY KEY,
    key_hash    BYTEA NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
```

**Preconditions:**
- The `homes` table exists with its identity primary key starting at 10000 (set once by a migration).

**Postconditions:**
- Each inserted Home receives a unique `home_number` ≥ 10000, strictly greater than every previously inserted number.
- No two concurrent inserts ever receive the same number (Postgres sequences are concurrency-safe), so no application-level locking or counter row is needed.

### House Key: Generate, Format, Hash, Verify, Rate-Limit

```go
func generateHouseKey() (plaintext int)                // an 8-digit number, generated in Go
func hashKey(plaintext int) (hash []byte, err error)
func verifyKey(plaintext int, hash []byte) bool
```

**Preconditions:**
- Login attempts carry a home number and an IP/identifier for rate-limiting scope.

**Postconditions:**
- `generateHouseKey` returns a single 8-digit integer (10000000–99999999) generated in Go.
- The key is stored and compared as a plain `int`; any grouping (e.g. `8291-5416`) is purely a frontend display concern and is never part of the stored or hashed value.
- Only `hashKey`'s output is persisted; plaintext is returned to the caller exactly once and never stored.
- `Login` succeeds only when `verifyKey` matches AND the per-home attempt budget is not exceeded.

**Algorithm:**
```pascal
ALGORITHM generateHouseKey()   // plain 8-digit generator in Go
BEGIN
  // rand.Intn over the 8-digit range; no external key format.
  RETURN 10000000 + rand(0 .. 89999999)     // e.g. 82915416
END

ALGORITHM createHome()
BEGIN
  plaintext <- generateHouseKey()          // e.g. 82915416 (int)
  hash      <- hashKey(plaintext)          // bcrypt or argon2
  // Postgres identity column produces home_number on insert; no allocator logic.
  home_number <- db.exec("INSERT INTO homes(key_hash) VALUES(hash) RETURNING home_number")
  RETURN { home_number: home_number, key: plaintext }   // key shown ONCE: "write this down"
END

ALGORITHM login(home, key, ip)
BEGIN
  // Rate limiting is a HARD requirement: the 8-digit space (~10^8) is only
  // acceptable for a demo with hash-only storage + per-home throttling.
  IF rateLimiter.exceeded(scope = home) THEN
    RETURN Error("Too many attempts, slow down")
  END IF
  rateLimiter.record(scope = home)

  hash <- db.lookupKeyHash(home)
  IF hash = NULL THEN
    RETURN Error("number not in service")
  END IF
  IF verifyKey(key, hash) THEN
    // Key verified: the server now issues an opaque Session token for the
    // authenticated HOME and sets it as an httpOnly cookie (see Session below).
    RETURN Session(home)   // the HTTP layer calls AuthService.IssueSession(home, memberName)
  ELSE
    RETURN Error("Invalid house key")
  END IF
END
```

### Session: Issue / Resolve / Revoke (persistence across reload, Leave Home)

**Preconditions:**
- `IssueSession` is called only after `login` has verified the House Key for `home`.
- A presented token arrives from an httpOnly cookie on HTTP requests, or on the WebSocket upgrade, and is opaque (carries no claims; the server resolves it against the store).

**Postconditions:**
- A fresh Session has a random opaque token whose SHA-256 hash is persisted with an absolute `expires_at`; the plaintext is returned exactly once and set as an httpOnly cookie.
- `resolveSession` returns the authenticated `home` iff the token hashes to a stored, unexpired, unrevoked row; otherwise it fails closed (`ErrSessionInvalid`) and the caller is treated as unauthenticated.
- `revokeSession` deletes the row so the token can never resolve again (immediate, server-side logout); revoking an unknown token is a no-op.

**Algorithm:**
```pascal
ALGORITHM issueSession(home, memberName)   // memberName is "" when not yet known
BEGIN
  raw   <- randomBytes(32)                 // cryptographically random, opaque
  token <- base64url(raw)                  // plaintext, returned ONCE
  hash  <- sha256(token)                   // only the hash is persisted
  expires <- now() + SESSION_TTL           // absolute expiry (e.g. 30 days)
  db.exec("INSERT INTO auth_sessions(home_number, member_name, token_hash, expires_at)
           VALUES(home, memberName, hash, expires)")
  RETURN { token: token, expiresAt: expires }   // caller sets httpOnly cookie
END

ALGORITHM resolveSession(token)
BEGIN
  IF token = NULL OR token = "" THEN RETURN ErrSessionInvalid END IF
  row <- db.lookupAuthSession(sha256(token))     // hash-only lookup
  IF row = NULL THEN RETURN ErrSessionInvalid END IF
  IF now() >= row.expires_at THEN
    db.deleteAuthSession(row.id)                 // opportunistic cleanup
    RETURN ErrSessionInvalid
  END IF
  RETURN AuthSession(home = row.home_number, memberName = row.member_name, expiresAt = row.expires_at)
END

ALGORITHM revokeSession(token)   // Leave Home / logout
BEGIN
  IF token = NULL OR token = "" THEN RETURN OK END IF   // idempotent no-op
  db.deleteAuthSession(sha256(token))
  // The HTTP layer also clears the cookie (Max-Age=0) on the response.
  RETURN OK
END
```

The HTTP layer wraps protected routes (and the WebSocket upgrade) in middleware that reads the cookie, calls `resolveSession`, and either attaches the authenticated `home` to the request context or rejects with 401. This replaces the temporary `?home=&member=` trust seam on the WebSocket: the upgrade authenticates the HOME from the Session cookie, while the freeform member name (non-authenticating) continues to identify *who* within that home.

### Presence: Heartbeat / Disconnect

**Preconditions:**
- Each WebSocket connection has a stable `ConnID` bound to a `(home, member)` on join.

**Postconditions:**
- A member is "present" iff at least one live connection exists and its heartbeat is recent.
- On disconnect or heartbeat timeout, the member is removed and "who's home" is rebroadcast.

**Algorithm:**
```pascal
ALGORITHM onConnect(home, member, conn)
BEGIN
  hub.register(conn, home, member)
  db.upsertSession(member, conn, now())
  broadcast(home, WHOS_HOME(presentMembers(home)))
END

ALGORITHM onHeartbeat(conn)
BEGIN
  db.touchSession(conn, lastHeartbeat = now())
END

ALGORITHM reaper()  // runs periodically
BEGIN
  FOR each session WHERE now() - lastHeartbeat > TIMEOUT DO
    hub.drop(session.conn)
    db.deleteSession(session.conn)
    broadcast(session.home, WHOS_HOME(presentMembers(session.home)))
  END FOR
END

ALGORITHM onDisconnect(conn)
BEGIN
  info <- hub.lookup(conn)
  hub.unregister(conn)
  db.deleteSession(conn)
  // If this member was on the line, treat as a hangup for that member.
  IF onTheLine(info.home, info.member) THEN
    CallService.Hangup(info.home, info.member)
  END IF
  broadcast(info.home, WHOS_HOME(presentMembers(info.home)))
END
```

### Call-State Machine (single-line / party-line / busy)

**States:** `Idle, Ringing, Dialing, Active, Busy`. A home's line is exactly ONE LiveKit room.

```mermaid
stateDiagram-v2
    [*] --> Idle
    Idle --> Ringing: inbound call to this home
    Idle --> Dialing: member dials another home
    Dialing --> Active: callee picks up
    Dialing --> Busy: callee line in use
    Ringing --> Active: any present member picks up
    Ringing --> Idle: caller hangs up / no answer\n(ring-out -> answering machine)
    Active --> Active: housemate joins or drops (party line)
    Active --> Idle: last participant hangs up
    Busy --> Idle: caller hangs up
```

**Preconditions:**
- Each home has exactly one `Line` whose state reflects the five-state machine.
- `isBusy(home)` is true iff a room already exists for `home` for a DIFFERENT call than the incoming attempt.

**Postconditions:**
- At most one active distinct call per home; housemates always join the existing room instead of being blocked.
- Ring-out with no present answerer routes to the answering machine (never when busy).

**Algorithm:**
```pascal
ALGORITHM dial(fromHome, member, toHome)
BEGIN
  IF toHome = fromHome THEN RETURN SelfDial END IF           // edge case
  IF NOT homeExists(toHome) THEN RETURN NumberNotInService END IF

  IF isBusy(toHome) THEN
    // A DIFFERENT call already owns toHome's line.
    setState(fromHome, Busy); RETURN BusyTone
  END IF

  setState(fromHome, Dialing)
  room <- LiveKit.EnsureRoom(toHome)
  setState(toHome, Ringing, peer = fromHome, room)
  startRingTimer(toHome)
  ringAllPresentMembers(toHome, from = fromHome)
  RETURN Dialing
END

ALGORITHM pickup(home, member)
BEGIN
  line <- lineOf(home)
  IF line.state = Ringing THEN
    setState(home, Active)                                   // Ringing -> Active
    cancelRingTimer(home)
    admit(home, member); admit(home, line.peerCaller)
    playSound(member, PICKUP)                                // handset lift
  ELSE IF line.state = Active THEN
    admit(home, member)                                      // party line join
    playSound(member, PICKUP)
    broadcast(peerOf(home), ON_THE_LINE(onTheLine(home)))
  END IF
END

ALGORITHM hangup(home, member)
BEGIN
  remove(home, member)
  playSound(member, HANGUP)                                  // receiver-down clunk
  IF onTheLine(home) is EMPTY THEN
    LiveKit.CloseRoom(home)
    setState(home, Idle)                                     // Active -> Idle (last out)
    IF peer still Dialing/Ringing THEN setState(peer, Idle) END IF
  ELSE
    broadcast(peerOf(home), ON_THE_LINE(onTheLine(home)))    // party-line drop
  END IF
END

ALGORITHM onRingTimeout(home)
BEGIN
  // Fired only from Ringing with no present member having answered.
  IF lineOf(home).state = Ringing THEN
    IF hasGreetingOrDefault(home) THEN
      MachineService.RouteToMachine(home, caller = peerCaller(home))
    END IF
    setState(home, Idle)                                     // Ringing -> Idle
  END IF
END
```

### LiveKit Room Lifecycle

**Preconditions:**
- One room name per home (e.g. `home-<number>`); tokens are minted per participant join.

**Postconditions:**
- First pickup (or dial) ensures the room; each pickup adds a participant; party-line joins reuse the same room; answering-machine capture uses egress; the room closes when the last participant leaves.

**Algorithm:**
```pascal
ALGORITHM admit(home, participant)
BEGIN
  room  <- LiveKit.EnsureRoom(home)                 // idempotent
  token <- LiveKit.MintToken(home, identity = participant)
  send(participant, JOIN_ROOM { room, token })      // client joins + publishes mic
END

ALGORITHM routeToMachine(home, caller)
BEGIN
  LiveKit.playTrack(home, greetingOf(home))         // outgoing greeting
  LiveKit.playTrack(home, BEEP)
  egress <- LiveKit.StartEgress(home, participant = caller)   // record caller
  // stopped by caller hangup (see hangup) -> writes file to storage volume
END
```

## Key Functions with Formal Specifications

### `CallService.Dial`

```go
func (s *callService) Dial(ctx context.Context, from HomeNumber, member MemberID, to HomeNumber) (CallView, error)
```

**Preconditions:** `from` is an authenticated present member's home; `to` is a 5-digit number.
**Postconditions:** Returns a `CallView` whose state is `Dialing` (callee free), `Busy` (callee's line owned by a different call), or an error for self-dial / not-in-service. On `Dialing`, the callee transitions to `Ringing` and all its present members are rung.
**Loop Invariants:** N/A.

### `CallService.Pickup`

```go
func (s *callService) Pickup(ctx context.Context, home HomeNumber, member MemberID) (CallView, error)
```

**Preconditions:** `member` is present in `home`; the line is `Ringing` or `Active`.
**Postconditions:** From `Ringing`, the line becomes `Active` and both the answering member and the remote caller are admitted to the room. From `Active`, the member joins the existing room (party line) and "who's on the line" is updated. A pickup sound plays for the joining member.
**Loop Invariants:** N/A.

### `MachineService.SaveGreeting`

```go
func (s *machineService) SaveGreeting(ctx context.Context, home HomeNumber, audio io.Reader) (Greeting, error)
```

**Preconditions:** `audio` is a browser-recorded clip for `home`.
**Postconditions:** Persists the clip to the storage volume and records exactly one active greeting per home, replacing any previous greeting.
**Loop Invariants:** N/A.

## Example Usage

### Backend: driving a party-line pickup

```go
// Caller in House 10001 dials House 10002.
view, err := call.Dial(ctx, HomeNumber(10001), caller, HomeNumber(10002))
// view.State == Dialing; House 10002's present members are now ringing.

// First member of 10002 picks up -> Active; caller + answerer admitted.
view, _ = call.Pickup(ctx, HomeNumber(10002), memberA)

// A housemate joins the same call (party line) -> still Active.
view, _ = call.Pickup(ctx, HomeNumber(10002), memberB)
// view.OnTheLine == [memberA, memberB]; the caller hears everyone.

// A housemate drops mid-call; others remain connected.
_, _ = call.Hangup(ctx, HomeNumber(10002), memberA)
```

### Frontend: WebSocket signaling (TypeScript)

```ts
// Outbound intents
type DialMsg    = { type: "DIAL"; targetHome: number };
type PickupMsg  = { type: "PICKUP" };
type HangupMsg  = { type: "HANGUP" };
type HeartbeatMsg = { type: "HEARTBEAT" };

// Inbound events
type RingMsg      = { type: "RING"; fromHome: number };
type CallStateMsg = { type: "CALL_STATE"; state: "Idle"|"Ringing"|"Dialing"|"Active"|"Busy" };
type WhosHomeMsg  = { type: "WHOS_HOME"; members: { id: string; name: string }[] };
type OnTheLineMsg = { type: "ON_THE_LINE"; members: { id: string; name: string }[] };
type JoinRoomMsg  = { type: "JOIN_ROOM"; room: string; token: string };
type MsgWaitingMsg = { type: "MESSAGE_WAITING"; count: number };

type ServerMsg = RingMsg | CallStateMsg | WhosHomeMsg | OnTheLineMsg | JoinRoomMsg | MsgWaitingMsg;

ws.onmessage = (e) => {
  const msg = JSON.parse(e.data) as ServerMsg;
  switch (msg.type) {
    case "RING":       ringMechanicalBell(msg.fromHome); break;
    case "JOIN_ROOM":  livekit.join(msg.room, msg.token); break;
    case "ON_THE_LINE": renderWhosOnTheLine(msg.members); break;
    // ...
  }
};
```

## Correctness Properties

### Property 1: One line per home

`∀ home: at most one DISTINCT active call owns home's line at a time`. Any inbound/outbound attempt for a different call while the line is owned ⟹ `Busy`.

**Validates: Requirements 11.1, 11.2, 11.3, 11.4, 8.1, 9.1**

### Property 2: Party line is not busy

`∀ present member m of home h with an Active line: pickup(h, m) ⟹ m joins the existing room (never classified Busy)`.

**Validates: Requirements 10.1, 10.2, 11.5**

### Property 3: Key confidentiality

`∀ home: the plaintext key is returned exactly once at creation and never persisted or logged; only its hash is stored`.

**Validates: Requirements 2.2, 2.3, 2.4**

### Property 4: Sequential, collision-safe allocation

`∀ two allocated numbers n1 (earlier) and n2 (later): n2 > n1 ≥ 10000, and no two homes share a number`.

**Validates: Requirements 1.1, 1.2, 1.3**

### Property 5: Presence equals live session

`member present(h) ⟺ ∃ live connection for that member with a recent heartbeat`.

**Validates: Requirements 5.1, 5.2, 5.3**

### Property 6: Machine never answers a busy line

`line busy ⟹ caller gets the busy signal, NOT the greeting`; the answering machine engages only on ring-out / no-answer.

**Validates: Requirements 14.6, 11.3**

### Property 7: Egress produces exactly one message

`routeToMachine ⟹ on caller hangup, exactly one Message is written to the home inbox and the message-waiting indicator is set`.

**Validates: Requirements 14.4, 14.5**

### Property 8: Session integrity and revocability

`∀ token t: resolveSession(t) succeeds ⟹ t hashes to a stored, unexpired, unrevoked AUTH_SESSION, and the resolved home is exactly the home that logged in`; and `revokeSession(t) ⟹ every later resolveSession(t) fails`. The plaintext token is returned exactly once at login and never persisted or logged (only its SHA-256 hash is stored). Sessions are independent per browser: `revokeSession(t₁)` leaves any other session `t₂` of the same home fully resolvable. The member name carried on a session is remembered, non-authenticating convenience data — resolving returns it alongside the home, but it never grants, widens, or gates access (authentication is Home-scoped via the House Key alone).

**Validates: Requirements 18.1, 18.2, 18.3, 18.5, 18.6, 18.8, 18.9, 18.10**

## Error Handling

### Self-Dial
**Condition:** A member dials their own home number.
**Response:** Reject the dial; show a gentle "you can't call yourself" cue; no state change.
**Recovery:** Line stays `Idle`; user can redial another number.

### Unknown Number ("number not in service")
**Condition:** Dialed number does not map to an existing home.
**Response:** Caller hears the retro "number not in service" tone; UI shows the message.
**Recovery:** Line returns to `Idle`.

### Caller Hangs Up During Ring
**Condition:** Caller abandons while callee is `Ringing`.
**Response:** Cancel ring timer, stop the mechanical bell on all callee browsers, release the (unused) room.
**Recovery:** Callee line `Ringing → Idle`; caller line `Dialing → Idle`.

### Busy Collision
**Condition:** A different call targets a home whose line already owns an active call.
**Response:** Busy tone + busy UI for the new attempt; the existing call is undisturbed.
**Recovery:** New caller line `Busy → Idle` on hangup.

### Login Abuse
**Condition:** Repeated failed key attempts for a home.
**Response:** Per-home rate limiter rejects with a throttle message before hashing comparison budget is exhausted.
**Recovery:** Attempts allowed again after the window elapses.

### Invalid / Expired / Revoked Session
**Condition:** A request or WebSocket upgrade presents no Session cookie, or a token that does not resolve (unknown, expired, or revoked via Leave Home).
**Response:** Protected HTTP routes return 401 and the frontend returns to the create/login screen; the WebSocket upgrade is refused before a presence SESSION is opened. Resolution fails closed — an unresolvable token is never treated as a partial/implicit login.
**Recovery:** The user logs in again, which issues a fresh Session; an expired token row is cleaned up opportunistically on the failed resolve.

### LiveKit / Egress Failure
**Condition:** Room creation, token mint, or egress start/stop fails.
**Response:** Surface a non-fatal error; abort the specific transition and revert the line to a safe state (`Idle`) so the demo stays stable.
**Recovery:** User retries; feature-flagged subsystems (e.g. stretch PSTN) never destabilize the core path.

## Testing Strategy

### Unit Testing Approach
**Every domain/service unit is covered by unit tests — we unit-test everything, not just a representative subset.** Each service in `partyline/services` (HomeService, PresenceService, CallService, MachineService) and every piece of pure domain logic in `partyline/models` has its own unit tests, with the `partyline/store` interfaces faked/mocked so tests run without I/O. Representative key cases include: every call-state transition and illegal-transition rejection, self-dial, unknown number, busy classification vs. party-line join, ring-timeout routing, presence reaper behavior, number allocation, and key format/verify hash round-trips — but coverage is exhaustive across units rather than limited to these examples. Go's standard `testing` package with table-driven tests.

### Invariant Coverage Approach
The system's key invariants are verified with explicit, table-driven cases enumerated across representative call-event sequences (dial/pickup/hangup/join/drop across multiple homes and members), asserting each invariant holds: one distinct call per line, party-line joins never classified Busy, presence ⇔ live session, and "last participant out ⇒ room closed, line Idle." These cases live alongside the relevant service's unit tests rather than in a separate property-based suite.

**Testing style:** standard, idiomatic table-driven tests — Go's `testing` package (`go test`) on the backend and Vitest `it.each` on the frontend. No property-based testing frameworks are used.

### Integration Testing Approach
`docker compose up` brings up backend, Postgres, and LiveKit. End-to-end scripts drive two or more simulated browsers through: create home (key shown once) → login (rate limit) → presence → dial → ring → party-line pickup/drop → busy → ring-out → answering-machine capture → playback/delete. This mirrors the under-3-minute demo path.

A dedicated, very-high-level integration test suite lives at the top-level `/integrationtests` directory. It calls the system's top-level **public** APIs — the HTTP/public service entry points — end-to-end, rather than reaching into internal packages (`partyline/services`, `partyline/store`, etc.). The suite is deliberately coarse/high-level: it exercises the public API surface (create home, login, identify, phonebook, dial/ring/pickup/hangup, answering machine) against a running stack under `docker compose`, treating the backend as a black box the way a real client would.

## Performance Considerations

Scope is a local demo, not public scale. Targets: ring fan-out and presence broadcasts feel instant for a handful of homes and a few members each. LiveKit handles mixing; the backend only signals and controls rooms. Heartbeat interval and reaper timeout are tuned so disconnect-driven "who's home" updates feel live (sub-second to a few seconds) without chatty traffic.

## Security Considerations

- **Hash-only key storage** with bcrypt or argon2; plaintext key never persisted or logged, shown exactly once.
- **Per-home login rate limiting** is a hard requirement — the ~10^8 key space is acceptable for a demo only in combination with hash-only storage and throttling.
- **Scoped LiveKit tokens** minted per participant/room so a token for one home's line cannot access another.
- **Shared house key model** is intentional (one key per place, no individual passwords); member identity is freeform and non-authenticating by design.
- Untrusted uploads (greeting audio) are validated for type/size before storage.
- **Opaque, hash-only session tokens** mint a cryptographically random token at login, store only its SHA-256 hash with an absolute expiry, and deliver it as an **httpOnly** cookie (not readable by JS, mitigating XSS token theft) scoped to the app origin. Sessions are **server-side revocable** — Leave Home deletes the row so the token is dead immediately — and authenticate a *Home*, not a member, consistent with the shared-house-key model. The token is not a JWT and carries no claims, so there is nothing to tamper with and revocation does not depend on short expiries.

## Dependencies

- **Go** backend with an onion-architecture layout (`server -> partyline/services -> partyline/store`); **sqlc** for type-safe Postgres queries; a WebSocket library (e.g. `nhooyr/websocket` or `gorilla/websocket`); `golang.org/x/crypto/bcrypt` or an argon2 implementation. Tests use Go's standard `testing` package with table-driven tests.
- **TypeScript + React** frontend; **LiveKit client SDK**; browser **MediaRecorder** API for greeting capture. Tests use Vitest with table-driven (`it.each`) cases.
- **LiveKit** server + egress, **Postgres** (swappable to SQLite via config), all orchestrated by **Docker + Docker Compose**; local Docker **volumes** for greetings and recorded messages.

## Project Layout & Persistence (Go)

The backend follows an **onion architecture**: dependencies point strictly inward
(`server -> domain/services -> store`), and no inner layer ever imports an outer one.

```
cmd/server/main.go        # main entry point; kept light. ALL dependency injection
                          #   happens here: concrete deps (sqlc store, LiveKit
                          #   adapter, WS hub) are constructed/new'd and passed into
                          #   the service and server constructors.
config/config.go          # application configuration; converts environment
                          #   variables into a config struct, initialized in main.go.
partyline/                # the DOMAIN layer: business logic only. MUST NOT care
                          #   about http / network / transport concerns.
  models/                 # basic domain structs/models
                          #   (Home, HomeNumber, HouseKey, Member, Line, Message, ...)
  services/               # business-logic implementation:
                          #   HomeService, PresenceService, CallService, MachineService
  store/                  # store INTERFACES for data operations; sqlc-backed
                          #   implementations are wired in cmd/server/main.go
server/                   # server layer: http handlers, middleware, and the
                          #   domain<->http translation layer
integrationtests/         # very-high-level integration test suite that exercises
                          #   the top-level public APIs end-to-end
```

**Onion / import rules (enforced by the layout):**
- `server` may import the domain (`partyline/models`, `partyline/services`).
- The domain `services` may import the `store` interfaces (`partyline/store`).
- The `store` MUST NOT import the `server` layer — the store never depends on outer layers.
- Dependencies point inward only: `server -> domain/services -> store`.
- Dependency injection is **centralized in `cmd/server/main.go`**, which constructs the
  concrete implementations (the sqlc-backed store, the LiveKit adapter, the WebSocket
  hub) and injects them into the services and the server. Inner layers depend on
  interfaces, never on concrete outer constructs.

```go
// Domain types (selected) — these models live under partyline/models.
type HomeNumber int        // >= 10000
type HouseKey   int         // an 8-digit integer; frontend may group for display
type MemberID   string      // uuid
type LineState  string      // Idle|Ringing|Dialing|Active|Busy

type Home struct {
    Number    HomeNumber
    KeyHash   []byte
    CreatedAt time.Time
}

type Member struct {
    ID       MemberID
    Home     HomeNumber
    Name     string
    LastSeen time.Time
}

type Line struct {
    Home     HomeNumber
    State    LineState
    PeerHome *HomeNumber
    Room     *string      // LiveKit room name
    OnTheLine []MemberID  // party-line participants
}

type Message struct {
    ID        MessageID
    Home      HomeNumber
    FromHome  *HomeNumber
    Path      string
    Played    bool
    CreatedAt time.Time
}
```

The domain types/models above live under `partyline/models`; the business logic that
operates on them (`HomeService`, `PresenceService`, `CallService`, `MachineService`)
lives under `partyline/services`; and the data-access contracts live under
`partyline/store` as interfaces.

Persistence is sqlc-backed: `homes`, `members`, `phonebook_contacts`, `greetings`, `messages`, `sessions`, `auth_sessions`, and `lines`. Home numbers come from the `homes` identity primary key (no counter table or custom allocation logic). The `partyline/store` layer is defined as interfaces (consumed by `partyline/services`), with the concrete sqlc-backed implementation wired in `cmd/server/main.go`, so Postgres can be swapped for SQLite via config without touching the domain or service layers.

## Kiroween Submission Notes

- **Resurrection framing:** Party Line revives the household landline's shared, place-based social texture — ringing a *house*, party lines, the hard busy signal, and the answering machine — rather than the modern person-to-person cell model.
- **Stretch goals (out of MVP, noted for direction):** PSTN showpiece via a LiveKit SIP trunk (a real phone as just another participant, feature-flagged so a trunk hiccup never destabilizes the core demo); phone theme selector (Western Electric 2554, desk phone 554, AT&T Slimline — swap skin + sound set); away/answering-machine "epitaph" messages, a hidden operator / wrong-number easter egg, and multiple phones per home with per-room extensions.
- **Submission hygiene:** The `/.kiro` directory MUST remain committed (never gitignored). Ship an open-source `LICENSE` and a `README`, and seed demo homes so the full flow runs under `docker compose up`.

## Pending Revisions — Part A manual-QA feedback (not yet implemented)

These design changes pair with the "Pending Revisions — Part A" criteria in requirements.md (PR-1..PR-8). They are recorded for a follow-up implementation task; the sections above describe the CURRENTLY BUILT design.

### D-PR-1: Create-home issues a Session (auto-login)
- `createHome()` becomes a two-step composition at the server layer: after `HomeService.CreateHome` returns `{home_number, key}`, the HTTP handler calls `AuthService.IssueSession(home, "")` and sets the session cookie on the 201 response (same cookie path as login). The create response still returns the plaintext key exactly once.
- Frontend: the create flow transitions directly into the logged-in Home view and renders the one-time key there; the key is no longer shown on a standalone pre-login card.

### D-PR-2: Random Home Number allocation (replaces the identity column)
- DROP the `home_number BIGINT GENERATED ALWAYS AS IDENTITY (START WITH 10000)` design. The `homes` table becomes `home_number INTEGER PRIMARY KEY` (application-supplied), relying on the PK's UNIQUE constraint for collision safety.
- `CreateHome` generates a random number in `[10000, 99999]` (crypto/rand or math/rand/v2) and inserts it; on a unique-violation it regenerates and retries (bounded retry loop). The sqlc query changes from `INSERT INTO homes (key_hash) ... RETURNING home_number` to `INSERT INTO homes (home_number, key_hash) VALUES ($1,$2)`.
- Migration: a new migration alters `homes` to drop the identity and make `home_number` a plain unique PK. Note this invalidates the current demo-seed approach (which used `OVERRIDING SYSTEM VALUE` + `setval` on the identity sequence) — seeding now just inserts explicit random-or-fixed numbers (the two demo homes can keep fixed numbers 10000/10001 inserted directly, which stays compatible with random allocation since those are just two taken values the retry loop avoids).
- Validation rule update: "HOME.home_number — Integer in [10000, 99999], unique, RANDOMLY allocated in the application layer (not a sequence); non-guessable." The Home Number Allocation section's monotonic/sequential postconditions are removed.
- Test impact: task 1.3's monotonic-allocation assertion is replaced by "each allocation is in range, unique, and collision-safe under concurrency via the unique constraint + retry."

### D-PR-3: Alphanumeric HouseKey (string, not int)
- `HouseKey` changes from `int` to a string domain type. `generateHouseKey()` returns an 8-char alphanumeric string (e.g. uppercase hex `[0-9A-F]{8}`, or a broader alphabet if we want more entropy — pick one and pin it); `hashKey(string)`/`verifyKey(string, hash)` operate on the canonical string. `key_hash` still stores a bcrypt/argon2 hash; the ERD note changes from "hash of 8-digit int key" to "hash of 8-char alphanumeric key".
- Pseudocode `generateHouseKey` / `createHome` / `login` signatures change from `int` to the string key. The `Login` interface becomes `Login(ctx, home HomeNumber, key HouseKey(string), ip string)`.
- Frontend `formatHouseKey` groups the 8 chars as `XXXX-XXXX`; the login field strips the hyphen and uppercases before sending.

### D-PR-4: Login does not distinguish unknown home from bad key
- In `login(home, key, ip)` pseudocode, when `db.lookupKeyHash(home)` returns NULL, return the SAME `Error("Invalid house key")` as a verification failure (optionally run a dummy hash compare to equalize timing). Remove the distinct "number not in service" branch on the login path. (The dial path keeps its number-not-in-service tone.)
- Server/test impact: the login handler no longer maps `ErrNumberNotInService` to 404 on `/api/login` (it returns 401 invalid-key for both). The integration suite's "unknown number on login" expectation updates accordingly.

### D-PR-5: Per-IP rate limiting
- The rate limiter scope changes from `scope = home` to `scope = clientIP`. `login(home, key, ip)` already receives `ip`; the limiter keys on it. Update the pseudocode comment and the Responsibilities bullet ("Enforce per-IP login rate limiting"). The limiter window/budget semantics are otherwise unchanged.

### D-PR-6: Remembered-name cache survives logout
- Logout (Leave Home) revokes the server Session and clears the ACTIVE in-memory identity, but the per-Home remembered-name store (today `lib/rememberedName.ts`, localStorage keyed by home) is NOT cleared. Re-login reads it to pre-fill the identity. This refines the AuthService Responsibilities note "remembered client-side" to explicitly persist across logout.

### D-PR-7: Name validation bounds
- `IdentifyMember` (and `NormalizeMemberName`/`ValidMemberName` in models) enforce 1..100 chars after trimming. Add a `MaxMemberNameLen = 100` constant; `ValidMemberName` returns false for empty or >100. The server maps the violation to 400 (same as the existing empty-name path).

## Pending Revisions — Part B manual-QA feedback (calling bug + dialing UX, not yet implemented)

Pairs with requirements.md "Pending Revisions — Part B" (PR-B1..PR-B6).

### D-PR-B1: Fix the WS presence identity (the calling bug)
- In `server/hub.go`, `ServeWS` currently sets the connection's member via `resolveWSMember(session, r)`, which PREFERS `session.MemberName` (a display name) and falls back to `?member=`. That name is then passed to `PresenceService.Join` → `store.UpsertSession` → `parseUUID`, which fails for a non-UUID name, closing the socket ("join failed"). Fix: use the `?member=<id>` query value (the canonical Member id the frontend already sends from `member.id`) as the presence identity; do NOT substitute the session's remembered name. Keep resolving the HOME from the session cookie (unchanged). If `?member=` is absent/empty, reject the upgrade (the client must send its member id). Update/relax the `resolveWSMember` doc + the task-9.2 note.
- Add/adjust a server test so the regression is caught: a WS upgrade whose session carries a remembered NAME (not a UUID) must still Join using the `?member=` id, and DIAL must reach the call service. The existing hub tests use fake presence that accepts any identity; add a check (e.g. with a presence fake that rejects non-UUID identities, or assert the identity passed to Join equals the `?member=` id) to pin PR-B1.

### D-PR-B2: Remove the sound caption
- Delete the `soundCaption` state + the `.sound-caption` live region from `HomeScreen.tsx` and `AnsweringMachinePanel.tsx` and the `playCue`/`captionCue` caption plumbing (keep the actual sound playback). `lib/soundCaption.ts` + its test may be removed if nothing else uses it. Remove the `.sound-caption*` CSS. Update the a11y tests (a11ySmoke.test.tsx, HomeScreen.test.tsx) that assert the caption strip.

### D-PR-B3: Audio end-to-end + mic requested on entering the home
- Request the mic EARLY: when the home screen mounts (member logged in + identified), prime microphone permission so the track is warm before a call connects. Implementation: call `navigator.mediaDevices.getUserMedia({audio:true})` (or the LiveKit room's mic-enable in a pre-warm step) once on home-screen mount, behind a small helper so it's injectable/testable and a no-op under jsdom (no `navigator.mediaDevices`). Denial must be non-fatal: swallow the rejection, keep signaling working, and let the later JOIN_ROOM publish succeed once/if permission is granted. Do NOT prompt on the create/login screen or before the user is in the home.
- The LiveKit join path (`lib/liveKitRoom.ts`, driven from `usePresence` on JOIN_ROOM) already connects, publishes the mic (`setMicrophoneEnabled(true)`), and plays remote tracks. With the mic pre-permitted, JOIN_ROOM's publish is instant and prompt-free. Once PR-B1 lets a call reach Active, verify two-way audio against the stack.
- Confirm `liveKitServerUrl()` resolves correctly behind the compose/nginx setup (LiveKit is published on :7880) and that JOIN_ROOM is delivered to the real connection. Note the existing caller-side JOIN_ROOM caveat in call_room_test.go — the ANSWERER gets JOIN_ROOM for sure; verify the caller side also joins so both ends have audio, and fix if the caller's JOIN_ROOM isn't delivered to its live connection.
- Testability: the mic pre-warm helper is injected into the home screen (default: the real getUserMedia) so a Vitest test asserts it is invoked on mount and that a rejection is handled gracefully without breaking render.

### D-PR-B4/B5/B6: Dial pad = old-school
- `DialPad.tsx`: remove the Call and Clear buttons. Digits accumulate ONLY while off-hook (the pad takes a `disabled`/hook signal from the handset, which it already receives as `disabled`). After a complete Home Number, start an inter-digit timer (~3s, injectable for tests) that auto-dials; any further digit resets it. The `#` key dials immediately; `*` stays inert (or reserved). Backspace still erases (keyboard). The pad calls `onDial(number)` on timeout or `#`.
- `Handset.tsx`: remove the "On hook"/"Off hook" `<p className="handset__hook-status">` line (keep `aria-pressed` on the lift/hang-up button). 
- DTMF: add press-and-hold tone generation. Extend the sound engine (`lib/transitionSounds.ts`) with a sustained-tone primitive: a `startDtmf(key) -> stop()` (or a held-tone handle) that plays a steady per-key pitch until stopped. Wire the dial-pad buttons to start the tone on pointer/key DOWN and stop on UP/leave/blur, and on keyboard keydown/keyup. A simple single-oscillator per-key pitch is acceptable (true dual-tone DTMF is a nice-to-have); each key must have a distinct pitch. Guard for jsdom/no-WebAudio as the rest of the engine does. Respect that holding should be continuous (not a one-shot blip).

## Pending Revisions — Part C manual-QA feedback (call teardown bug + dialing UX + echo test, not yet implemented)

Pairs with requirements.md "Pending Revisions — Part C" (PR-C1..PR-C6).

### D-PR-C1: Fix 2-party hangup teardown
- Investigate in `partyline/services/call_service.go` `Hangup` (StateActive branch) + `removeParticipant`/`addParticipant`/the `onTheLine` per-home sets. On a 2-party call only the ANSWERER is added to its home's on-the-line set at pickup; the remote CALLER is never tracked on its own home's set. So caller-hangup's `removeParticipant(callerHome, member)` operates on an empty set and the last-participant-out logic + `returnPeerToIdle` may not fire correctly for both ends. Make hangup from EITHER end, when that end has no other participant on the line, close the room and transition BOTH ends to Idle (and StopRing/cleanup as needed). Options: track the caller as a participant on its own home when the call goes Active (so both homes have a symmetric on-the-line set), or special-case the caller end in Hangup to drive the peer teardown. Either way the single validated `transition` write path + `returnPeerToIdle` must leave both lines Idle and the room closed.
- Reproduce first with a FAILING unit test in `call_service_test.go` (2 homes, Dial→Pickup→Active, then CALLER Hangup → assert both lines Idle + CloseRoom called once), then fix. Add the symmetric answerer-hangup case and preserve the existing party-line "one of several members drops, call stays Active" test.
- Also verify the frontend reflects it: both homes should leave Active (CALL_STATE Idle) and `usePresence` should leave the LiveKit room on the Active→not-Active edge (it already does) — no frontend change expected if the backend broadcasts Idle to both.

### D-PR-C2 / D-PR-C3 / D-PR-C4: dial pad — on-hook dialing, Call button back, persistent display
- `Handset.tsx`: the dial pad `disabled` gate reverts to NOT requiring off-hook — digits may be entered on-hook or off-hook (so `disabled` is driven by `canDial(callState)` only, dropping the `offHook &&` from PR-B4). (On-hook + Idle → enabled.)
- `DialPad.tsx`: re-add a "Call" button (PR-C3) that invokes `dial()`. Keep `#`-sends and the inter-digit auto-dial as additional triggers (PR-B4) — they can coexist with the button. Do NOT need to re-add "Clear" (Backspace still erases). Placing a call via the button must lift the receiver / go off-hook as part of connecting (HomeScreen.handleDial already does setHook("off-hook")).
- Persistent display (PR-C4): after `dial()` places the call, STOP clearing `entry` to "". Keep the dialed number shown in the display until the line returns to Idle (hangup) or the member starts a new number. Implementation note: the DialPad currently `setEntry("")` on dial and on the auto-dial timeout — change so the committed number stays in the display; clear it when `disabled` transitions appropriately or when a fresh digit begins a new entry after a completed call, OR lift the "entry" ownership so HomeScreen can clear it on hangup. Pick a clean approach and keep the display in sync with the staged/dialed number. Ensure re-dialing works (starting a new number after a call clears the old one).

### D-PR-C5: Continuous dial tone (sustained, not looped blip)
- In `HomeScreen.tsx`, the dial tone is played via `playSound("DIAL_TONE")` → `browserSoundPlayer`, which re-renders a decaying 1.1s SoundSpec every ~1s (audible "ding … ding"). Replace the dial tone with a SUSTAINED held tone using the DTMF-style sustained primitive from `lib/transitionSounds.ts` (the `createDtmfPlayer`/held-oscillator mechanism added in 16.5), OR add a general `createHeldTonePlayer()` that plays a flat, gapless tone at given frequencies until stopped and use it for DIAL_TONE. The classic dial tone is 350+440 Hz continuous — a flat dual-sine held until the member dials or hangs up. Keep the engine's no-WebAudio guard. The dial tone still starts on off-hook-with-nothing-dialed and stops when a number is staged / the line leaves Idle / hangup (the existing stopDialTone wiring), just as a sustained tone now.
- Busy tone: the classic busy signal IS an on/off cadence, so leaving BUSY as a looped cue is correct — only the DIAL TONE needs to become continuous. (Don't change the busy cadence.)

### D-PR-C6: `*55` echo/loopback test number
- Intercept the dial of `*55` (or home-number sentinel) BEFORE the normal home lookup: in `CallService.Dial` (or a thin layer above it) recognize the echo test target and route to an ECHO path instead of a peer home. Since the dial pad enters 5-digit home numbers, decide the trigger: easiest is a reserved input the dial pad/handset recognizes (e.g. the member types `*55` and presses Call, or `*` then `55`). The `*` key is currently inert — repurpose a `*55` sequence as the echo trigger at the dial layer, or add a small "Test call (*55)" affordance. Document the chosen trigger.
- Audio: a true loopback needs the caller's published track echoed back. In LiveKit this normally requires a server-side agent/participant that subscribes to the caller and republishes (an agent worker), which the dev stack does NOT run (same class of limitation as egress for the answering machine). Design the echo so:
  - PREFERRED: a lightweight server-side echo participant/agent that joins the caller's room and loops the caller's audio back. If the local stack can't run it, feature-flag it.
  - FALLBACK (works with no extra worker): the FRONTEND, when the target is the echo test, plays the LOCAL mic back to the user locally (monitor the local track through an audio element) and shows a "Echo test — you should hear yourself" UI, so a single tester confirms mic capture + playback end to end in one browser without a second participant or a server agent. This is a client-side loopback, clearly labeled as a test.
  - Whichever is implemented, it must be clearly a TEST endpoint, require no second human, and never be mistaken for a real home. Document which approach shipped and why.
- Tests: unit-test the `*55` recognition (pure: a dial-target classifier that returns "echo" vs a home number) and the echo routing/branch; frontend test the local-loopback affordance if that's the chosen path.

## Pending Revisions — Part D manual-QA feedback (presence/line-state scoping, phonebook live push, cross-host WebSocket)

Pairs with requirements.md "Pending Revisions — Part D" (PR-D1..PR-D5).

### D-PR-D1: Shared-line lockout + whole-house line state
- The home's Line state is already the durable source of truth (`models.Line.State`) and `transition()` already `BroadcastCallState(home, state)` to all of the home's members, so Person B in Home A SHOULD already receive Person A's Dialing. VERIFY this end to end first; if B doesn't update, the bug is in the client (e.g. `usePresence` resets state per identity, or the socket isn't open — see D-PR-D5) and is fixed there.
- Housemate dial lockout (UI): the dial controls are driven by `canDial(callState)` today (Idle/Dialing enable). Change the gate so the dial pad + "Call" button are DISABLED whenever the home's line is non-Idle AND this browser is not the one driving the call. Simplest correct rule given the current signals: disable dialing whenever `callState !== "Idle"` (any non-Idle state means the shared line is in use). The member who is actively dialing is the one who moved it off Idle; housemates see the same non-Idle state and get the disabled controls + a note ("Someone at home is on the line"). Keep pickup/answer available (that path is separate from the dial pad). This also naturally supersedes PR-C2's "dial while on-hook on an Idle line" only for the non-Idle case — on Idle the pad still accepts digits.
- Backend belt-and-suspenders: `CallService.Dial` already rejects a competing dial to a BUSY callee, but a second OUTBOUND dial from a home whose OWN line is non-Idle should also be refused. Add a guard at the top of `Dial` (after the echo/self-dial checks): if the CALLER's own line is non-Idle, reject with a sentinel (e.g. reuse/extend `ErrLineBusy` or add `ErrLineInUse`) and leave state untouched, so even if the UI lock is bypassed the shared-line invariant holds. Unit-test this.

### D-PR-D2: Remove the "Dialing XXXXX" indicator
- In `HomeScreen.tsx`, delete the `dialing-status` paragraph (`Dialing {dialing}…`) and stop surfacing the `dialing` target in the UI. The `dialing` state may still be used internally if needed for the dial flow, but it is no longer rendered as a persistent indicator. The `call-state` line ("Line: {callState}") remains the single source of call progress. (If `dialing` becomes entirely unused after removal, drop the state too.)

### D-PR-D3: Scope Who's_On_The_Line to the same home; populate the dialing member immediately
- Cross-home leak fix: in `call_service.go` `broadcastOnTheLine(home)`, STOP sending `home`'s roster to `*line.PeerHome`. Each home must broadcast its OWN participant set. Replace the single-roster-to-both-homes logic with: compute and broadcast EACH home's own `onTheLineMembers` to that home. Concretely, where a participant set changes, broadcast the changed home's own roster to the changed home; and when the peer's roster also needs a refresh (e.g. on connect/teardown), compute the PEER's own `onTheLineMembers(peer)` and broadcast THAT to the peer — never one home's list to the other.
- Dialing-member population: today participants are added to `onTheLine` only on pickup/connect. Add the dialing member to the CALLER home's `onTheLine` set at Dial time (Idle→Dialing), and broadcast the caller home's own roster then, so the dialing member appears on their own home's Who's_On_The_Line immediately with Line=Dialing. (The `dialingMembers` map already remembers who dialed for the symmetric-set teardown from PR-C1; reuse it — but now ALSO reflect that member in `onTheLine[callerHome]` from the dial, not only on answer.) Ensure Hangup/abandon/Busy paths remove the dialing member from `onTheLine[callerHome]` and re-broadcast, so an abandoned dial doesn't strand the member on the roster.
- Tests: during a connected 2-home call, assert `BroadcastOnTheLine` is called with Home A's members for Home A and Home B's members for Home B (never crossed); and assert the dialing member is on `onTheLine[caller]` after Dial and gone after Hangup.

### D-PR-D4: Phonebook live push over the presence socket
- Add a new SERVER→CLIENT message type `PHONEBOOK_CHANGED` (no payload, or just the home number) to the WS message set (`server` hub + frontend `wsMessages.ts` / `parseServerMessage`). It is a lightweight signal; clients re-fetch via the existing `listContacts` REST endpoint on receipt (per the chosen approach — signal + re-fetch, not pushing the full list over the socket).
- Backend: the hub needs a `BroadcastPhonebookChanged(home)` fan-out (scoped to the home's connections, exactly like the other per-home broadcasts). The contact write handlers (`addContact`/`updateContact`/`deleteContact` in the server's phonebook handlers) call it AFTER a successful mutation, passing the owning home from the path. Keep it strictly per-home (never cross-home). Define a narrow broadcaster port if the phonebook handlers don't already hold a hub reference, following the `CallBroadcaster` pattern (consumer-side interface, wired at the composition root).
- Frontend: in `usePresence`, handle `PHONEBOOK_CHANGED` by invoking a callback (a new optional signal handler, e.g. `onPhonebookChanged`) so `HomeScreen`/`Phonebook` can re-run `refresh()`/`listContacts`. The `Phonebook` component already has a `refresh()` that re-fetches; wire the signal to call it. Scope the handler to the member's own home (the socket is already per-home, so any `PHONEBOOK_CHANGED` on this socket is for this home).
- Tests: a contact mutation triggers `BroadcastPhonebookChanged(home)` to the home's connections only; the frontend re-fetches on the signal; cross-home isolation holds.

### D-PR-D5: Cross-host WebSocket — widen default origin allowlist to private-LAN + client resilience
- Server origin allowlist: the `OriginPatterns` glob (`path.Match`) cannot express numeric IP ranges, so private-LAN matching is done with an explicit origin check, not a glob. Replace/augment the `websocket.Accept` origin gate with an `InsecureSkipVerify: true` + a custom origin check function (coder/websocket supports supplying your own check via skipping the built-in and validating in-handler), OR keep `OriginPatterns` for the explicit configured entries AND add a pre-Accept check that allows an `Origin` whose host is a loopback or RFC1918 private address (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`) on the app ports. Parse the `Origin` header with `net/url` + `net.ParseIP`, classify with `ip.IsLoopback()` and `ip.IsPrivate()` (Go 1.17+ covers all three RFC1918 ranges and unique-local v6), and allow when private/loopback; otherwise fall through to the configured allowlist. Genuine public origins remain rejected (CSRF protection preserved). Do NOT set a blanket `InsecureSkipVerify` without the private/allowlist check.
- Config/docs: keep `PARTYLINE_ALLOWED_WS_ORIGINS` as the explicit override; document that private-LAN origins are allowed by default. The default allowlist constant stays for explicit hostnames; the private-LAN allowance is code in the origin check, not a glob entry (since it can't be expressed as one). Optionally surface `PARTYLINE_ALLOWED_WS_ORIGINS` in `docker-compose.yml` as a commented example.
- Client resilience (`presenceClient.ts`): guard every `send()` on `socket.readyState === WebSocket.OPEN` (expose the readyState on the `WebSocketLike` seam so tests can drive it) so a heartbeat/intent on a CONNECTING/CLOSING/CLOSED socket is dropped silently instead of throwing "already in closing or closed state". Add transparent RECONNECT with capped exponential backoff: on `onclose`/`onerror` (when not intentionally closed via `close()`), schedule a reconnect that rebuilds the socket and re-registers handlers, resuming heartbeats on reopen; cap the backoff (e.g. 1s→2s→…→max ~15s) and reset it on a successful open. Keep the injectable timer/socket seams so the reconnect logic is unit-testable without real sockets or wall-clock. `close()` must cancel any pending reconnect. `usePresence`'s effect cleanup must still fully tear down (no reconnect after unmount).
- Tests: a `send()` on a non-OPEN socket does not throw and is dropped; an unexpected `onclose` schedules a reconnect (fake timers) that reopens and resumes heartbeats; an intentional `close()` does NOT reconnect; backoff caps and resets. Origin check: loopback and the three RFC1918 ranges upgrade; a public origin is rejected; the configured allowlist still works.

## Pending Revisions — Part E manual-QA feedback (call audio path; call state on refresh / dead clients)

Pairs with requirements.md "Pending Revisions — Part E" (PR-E1..PR-E7).

### D-PR-E1: LiveKit node IP
- `docker-compose.yml` livekit service: `command: --dev --bind 0.0.0.0 --node-ip ${PARTYLINE_LAN_IP:-127.0.0.1}`. With Docker Desktop the published ports (7880/tcp, 7881/tcp, 7882/udp) are reachable on the host's loopback and LAN interfaces, so advertising `127.0.0.1` works for a browser on the host and the LAN IP works for every machine on the network.
- README: a "Calling between two computers" section — run `PARTYLINE_LAN_IP=<host LAN IP> docker compose up --build`, open `http://<host LAN IP>:5173` on the other machine, and apply the PR-E3 Chrome flag there. Verify via the LiveKit startup log line (`"nodeIP": "<host LAN IP>"`).
- Keep the backend's server-to-server `PARTYLINE_LIVEKIT_URL: ws://livekit:7880` unchanged (that is container-to-container and unaffected).

### D-PR-E2: Remote audio playback + autoplay
- `frontend/src/lib/liveKitRoom.ts`: change the `AudioSink` seam to receive the track object (or a narrow `AttachableTrack` interface with `sid`, `attach(): HTMLMediaElement`, `detach(): HTMLMediaElement[]`) instead of a bare id string. The browser sink calls `track.attach()` (which returns an autoplaying `<audio>` with the media bound), appends it (hidden) to the document, and on unsubscribe/leave calls `track.detach()` and removes the elements. Keep a fake-able seam so tests assert attach/detach without WebRTC.
- On leave/teardown, detach every still-attached track so no element leaks.
- Autoplay: subscribe to `RoomEvent.AudioPlaybackStatusChanged`; when `room.canPlaybackAudio` is false, surface a state the UI renders as a "Click to enable call audio" button that calls `room.startAudio()`. Expose this through the room client (e.g. an `onAudioBlocked` callback / `startAudio()` method) and thread it via `usePresence` to `HomeScreen`.

### D-PR-E3: Insecure-origin mic warning + documented flag
- Add a pure helper (e.g. `lib/mediaSupport.ts` → `micAvailability(): "ok" | "insecure-origin" | "unsupported"`) using `window.isSecureContext` and `navigator.mediaDevices?.getUserMedia`. HomeScreen renders a visible warning when not "ok", naming the origin and pointing to the Chrome flag workaround.
- README documents `chrome://flags/#unsafely-treat-insecure-origin-as-secure` with the exact origin to add and the relaunch step. HTTPS is explicitly deferred.

### D-PR-E4: Surface audio join/publish errors
- `usePresence` currently does `void room.join(...)`. Catch the rejection and expose an `audioError` state (e.g. `"connect" | "microphone" | null`) to HomeScreen. Distinguish connect failure from mic publish failure inside `liveKitRoom.join` (connect then `setMicrophoneEnabled(true)`); a mic failure should still leave the participant connected (they can hear even if they can't be heard). Clear the error on leave / a successful later join. HomeScreen shows a short `role="alert"` notice.

### D-PR-E5: Per-member caller identity
- In `call_service.go` `admitPickup`, admit the remote caller under the DIALING MEMBER's id (read via the remembered `dialingMembers[callerHome]` — peek, don't take; `markPeerActive` still takes it) and deliver the JOIN_ROOM with `Admit(callerHome, string(callerMember), room, token)`, which the hub routes point-to-point by member id. Fall back to the synthetic `CallerParticipantIdentity` + home fan-out only if no dialing member is recorded (defensive).
- Keep `IsCallerParticipantIdentity` handling in the hub for the fallback; update tests that assert the synthetic caller identity so they now expect the member id (and that only that member's connection receives the caller JOIN_ROOM).

### D-PR-E6: Disconnect = hangup (on-the-line members only) + state snapshot on connect
- Add `CallService.MemberDisconnected(ctx, home, member) error`. It acts only when `member` is in `onTheLine[home]` (Active participant, or — since PR-D3 — the dialing caller): it then runs the same path as `Hangup(ctx, home, member)`. A member not on the line (e.g. present in a Ringing callee home) is a no-op, so an incoming ring is never cancelled by someone closing a tab. Busy lines are left to the PR-E7 sweep (a busy caller is not on the roster).
- Wire it in `cmd/server/main.go`: `services.NewPresenceService(db, services.WithHangupHook(func(ctx, home, member) { _ = call.MemberDisconnected(ctx, home, member) }))`. The call service is constructed after presence today; resolve the ordering with a late-bound hook (e.g. a `SetHangupHook` on the presence service, matching the existing `SetBroadcaster` / `SetCallBroadcaster` late-binding pattern) rather than reordering construction.
- Reaper: `presenceService.Reap` must invoke the hangup hook for every reaped session (today only `Leave` does), so a timed-out session is a disconnect too.
- Snapshot on connect: after `presence.Join` succeeds in `Hub.ServeWS`, write the home's current CALL_STATE and ON_THE_LINE roster to THAT connection only (not a home fan-out). Source them from the call service (`LineState(home)` plus a roster accessor, or a `CallView` getter). Order: the snapshot is sent before the read loop starts, so the client never sits on a stale Idle.
- Refresh race: the old socket's close and the new socket's open race. Because the hangup broadcasts CALL_STATE / ON_THE_LINE to every live connection of the home (including the new one once registered), the new page converges to Idle either way; the snapshot covers the case where the new socket registers after the hangup already ran.

### D-PR-E7: Call liveness sweep
- Add a periodic sweep in the call service (e.g. `SweepDeadCalls(ctx)`, driven by a `Run(ctx)` ticker started from `main.go`, interval ≈ the presence reaper interval). Liveness source: the presence lookup (`WhosHome`), which only returns members with a live (non-timed-out) session.
- For each non-Idle line (needs a store query listing non-Idle lines, e.g. `LineStore.ListNonIdleLines`; add the sqlc query + postgres implementation + fake):
  - Active/Dialing: if none of `onTheLine[home]` is in `WhosHome(home)` (or the set is empty), end the call from that end — the PR-C1 teardown (close the room owner's room, both ends to Idle, broadcast). 
  - Ringing: the callee side has no participants by design; check the caller end (`PeerHome`). If the caller end has no live participant, stop the ring, cancel the ring timer, and return both ends to Idle.
  - Busy: if the home has no live member at all, return the line to Idle.
- Restart recovery falls out of the same rule: after a backend restart `onTheLine` is empty, so once the old sessions time out (and no new participant is tracked) the stale Active lines are reset.
- Make it testable: inject the clock/ticker; unit-test each state's dead and live cases (a live participant keeps the call; a dead one ends it; Ringing is judged by the caller end).

## Pending Revisions — Part F: production deployment on Render

Pairs with requirements.md "Pending Revisions — Part F" (PR-F1..PR-F8).

### Target topology
- Render web service (Docker, paid plan, single instance): the Go backend, which also serves the built SPA. Persistent disk mounted at `/var/data`; `PARTYLINE_STORAGE_DIR=/var/data/partyline`.
- Render Postgres: `PARTYLINE_DATABASE_URL` from the database's internal connection string (Blueprint `fromDatabase`).
- LiveKit Cloud: `PARTYLINE_LIVEKIT_URL` and `PARTYLINE_LIVEKIT_PUBLIC_URL` both `wss://<project>.livekit.cloud`; API key/secret as Render secrets (`sync: false`).
- Local: docker compose runs postgres, livekit, and the same app image. Local LiveKit is reached by the backend as `ws://livekit:7880` and by browsers as `ws://${PARTYLINE_LAN_IP:-127.0.0.1}:7880`.

### D-PR-F1: Render Blueprint
- `render.yaml` at the repo root: a `web` service (`runtime: docker`, root Dockerfile, a paid plan such as `starter`, `healthCheckPath: /healthz`, `disk: {name: partyline-data, mountPath: /var/data, sizeGB: 1}`), and a `databases` entry for Postgres. Env vars: non-secret values inline; `PARTYLINE_DATABASE_URL` via `fromDatabase.connectionString`; `PARTYLINE_LIVEKIT_API_KEY` / `PARTYLINE_LIVEKIT_API_SECRET` / `PARTYLINE_LIVEKIT_URL` / `PARTYLINE_LIVEKIT_PUBLIC_URL` as `sync: false`; `PARTYLINE_COOKIE_SECURE=true`; `PARTYLINE_SEED_DEMO=false`.
- Validate the file against Render's Blueprint schema (render CLI `render blueprints validate` if available; otherwise check field names against Render's Blueprint reference) and note how it was validated.
- Migrations keep running at startup (existing behavior); the disk is only available at runtime, which is where storage is used.

### D-PR-F2: Single image serving the SPA
- Root `Dockerfile` becomes multi-stage: (1) node stage runs `npm ci && npm run build` in `frontend/`; (2) Go stage builds `/out/party-line`; (3) runtime stage copies the binary and `frontend/dist` (e.g. to `/app/web`).
- Backend: `PARTYLINE_WEB_DIR` (default empty = do not serve the SPA, so unit tests and `go run` are unaffected; the image sets it to `/app/web`). When set, the server serves static files from it and falls back to `index.html` for non-API, non-`/ws`, non-`/healthz` GET paths. API and WebSocket routes keep precedence. Set sensible cache headers (hashed assets long-lived, `index.html` no-cache).
- Remove `frontend/nginx.conf`, `frontend/Dockerfile`, and the `frontend` compose service; compose maps the app on `5173:<PORT>` (or `8080`) so the existing local URL keeps working, documented in README. Keep `vite.config.ts` dev proxy for hot-reload work.

### D-PR-F3: Configuration loading
- `config.Load`: `PORT` (if set) → listen address `:$PORT`, else `PARTYLINE_HTTP_ADDR`, else `:8080` (a port default is not environment-specific).
- Required with no code default: `PARTYLINE_DATABASE_URL` (when the postgres driver is selected), `PARTYLINE_LIVEKIT_URL`, `PARTYLINE_LIVEKIT_PUBLIC_URL`, `PARTYLINE_LIVEKIT_API_KEY`, `PARTYLINE_LIVEKIT_API_SECRET`. Collect all missing names and return one error; `main` logs it and exits non-zero.
- New: `PARTYLINE_PUBLIC_URL` (falls back to `RENDER_EXTERNAL_URL`), `PARTYLINE_COOKIE_SECURE` (bool, default false), `PARTYLINE_WS_ALLOW_PRIVATE_LAN` (bool, default false), `PARTYLINE_WEB_DIR`.
- Changed default: `PARTYLINE_SEED_DEMO` false.
- Keep existing `config_test.go` style; table-test required-variable errors, PORT precedence, and the public-URL fallback.
- `docker-compose.yml` sets every local value explicitly (database URL, LiveKit URLs, devkey/devsecret, seed on, private-LAN on, storage dir).

### D-PR-F4: LiveKit URL over JOIN_ROOM
- Add `url` to the JOIN_ROOM wire message (server `joinRoomMessage`, frontend `JoinRoomMsg` + parser requiring a non-empty url). The hub (or the call service's Admit call) attaches `PARTYLINE_LIVEKIT_PUBLIC_URL`, injected from config at the composition root (do not read env in the hub).
- Frontend: `liveKitRoom.join(room, token, url)`; the room client no longer takes a fixed `serverUrl`. Delete `liveKitServerUrl()` and `VITE_LIVEKIT_URL` handling; update tests.

### D-PR-F5: Defaults and flags
- `setSessionCookie` / clear-cookie take a `secure bool` from server deps (config), not a hardcoded false; update the comment that explains why Secure was off.
- Origin check: the private-LAN allowance in `originAllowed` runs only when the flag is on; the explicit allowlist always includes the host of `PARTYLINE_PUBLIC_URL` when set. Update hub tests to cover flag on/off.
- Pass `cfg.PresenceTimeout` to `NewPresenceService` via `WithPresenceTimeout`.
- Seeding: unchanged logic, default flipped.

### D-PR-F6: Browser-recorded voicemail
- Backend flow on ring timeout (`OnRingTimeout`): the callee line returns to Idle as today and the caller stays Dialing (machine active). Instead of `RouteToMachine` starting egress, the machine service mints a voicemail token: random, high-entropy, stored server-side (in memory is acceptable given the single instance, or a small table if simpler to reason about across restarts; pick one and justify), bound to (callee home, caller home, caller member), expiring after max message length plus a margin, single use. The hub sends the caller's connection a new `MACHINE_ANSWERED` message `{ token, maxSeconds, hasGreeting }` (point-to-point to the dialing member, like JOIN_ROOM).
- New endpoints, authenticated by the voicemail token (not the session cookie, since the caller belongs to a different home): `GET /api/voicemail/{token}/greeting` streams the callee's greeting (404 when none); `POST /api/voicemail/{token}/message` accepts the recorded clip (Content-Type audio/*), validates size (e.g. ≤ 5 MB) and declared length (≤ maxSeconds + margin), writes it under the storage dir via the existing storage seam, creates exactly one Message for the callee home with `FromHome` = caller home, marks the token used, refreshes message-waiting. Replay, expired, or unknown tokens → 404/410 with no write.
- Hangup while the machine is active: the caller's hangup still ends the caller's line (no egress to stop). The message only exists if the upload arrives; a token that expires unused simply disappears. The PR-E7 sweep must still treat a live caller in this state as alive and must not depend on egress.
- Frontend: on `MACHINE_ANSWERED`, HomeScreen shows a "Leaving a message for <home> — Ns left" panel; plays the greeting (via the token URL) or a default spoken/beep prompt, then the beep cue, then records with MediaRecorder (reuse GreetingRecorder's recording seams). Recording stops at maxSeconds or when the caller hangs up; the clip uploads immediately. Show success/failure briefly. Hangup during greeting playback sends nothing.
- Remove: `StartEgress` / `StopEgress` / `PlayGreeting` from the LiveKit adapter and the `EgressController` / `GreetingPlayer` ports, egress capture bookkeeping in the machine service, and `StopMachineCapture`'s egress path (replace with the upload path). Update or delete tests accordingly; the integration test that skipped ring-out for lack of an egress worker should now be able to exercise ring-out through the upload endpoint.

### D-PR-F7: Local LAN script
- `scripts/dev-up.sh` (POSIX sh or bash, executable): detect the LAN IP (`ipconfig getifaddr en0`, then `en1`, else `hostname -I` on Linux, else 127.0.0.1), export `PARTYLINE_LAN_IP` and `PARTYLINE_LIVEKIT_PUBLIC_URL=ws://$IP:7880`, run `docker compose up --build -d "$@"`, and print the app URL for the other computer plus the Chrome-flag reminder for non-localhost origins.
- `docker-compose.yml`: `PARTYLINE_LIVEKIT_PUBLIC_URL: "${PARTYLINE_LIVEKIT_PUBLIC_URL:-ws://localhost:7880}"`; LiveKit `--node-ip ${PARTYLINE_LAN_IP:-127.0.0.1}` (unchanged).

### D-PR-F8: Documentation
- README: environment variable reference table; "Local development" (plain compose for one machine, `scripts/dev-up.sh` for two); "Deploy to Render" (LiveKit Cloud project, Blueprint deploy, secrets, verification, known limits). Remove stale references to nginx, `VITE_LIVEKIT_URL`, and egress.

## Pending Revisions — Part G: UI/UX revamp, home creation, call sounds

Pairs with requirements.md "Pending Revisions — Part G" (PR-G1..PR-G7).

### D-PR-G1: Western Electric 2554 phone
- Rebuild `Handset.tsx` (and its CSS) as a wall phone: a tall rounded rectangular body (cream or harvest-gold by default), the 4×3 square-key keypad set into the upper face, the number readout as a small window above the keypad, and the handset as an inline-SVG receiver hanging vertically on a hook along the side, joined to the body by an SVG coiled cord. Off-hook moves the receiver away from the hook (CSS transform + transition, disabled under `prefers-reduced-motion`).
- The mechanical bell stays a visual element of the phone (a small bell motif or the body shaking on ring).
- Keep the existing component boundaries (`Handset` owns the body and hook, `DialPad` owns keys, readout, Call and Clear) and existing accessible names, so behavior tests keep working. Replace snapshot-style or class-name assertions only where the markup legitimately changes.

### D-PR-G2: Remove `*55`
- Frontend: delete `lib/echoLoopback.ts`, `lib/dialTarget.ts`, their tests, the Test call button in `DialPad`/`Handset`, `onEchoTest`, the echo panel/meter state and effects in `HomeScreen`, and the related CSS.
- Backend: delete `services/dial_target.go` and its tests, the echo branch and `dialEcho` in `CallService.Dial`, `ErrEchoAgentDisabled`, `WithEchoAgent`, the `echoAgentEnabled` field, the hub's echo sentinel exception and log line in `handleDial`, `Config.EchoAgentEnabled` / `PARTYLINE_ECHO_AGENT`, and the main.go wiring. Update README (feature flow, env table) and remove echo tests.

### D-PR-G3: Dial pad
- Remove the help paragraph; keep `aria-describedby` only if a short visually-hidden hint remains useful for screen readers.
- Add a "Clear" button beside "Call" that empties the entry (and the committed flag); disabled when the pad is disabled or the entry is empty.
- Mouse DTMF bug: reproduce in a test first (pointer down on a digit key must call `dtmf.start(key)` and audibly start the oscillator). Likely suspects: a `click` handler or re-render tearing down the held tone right after `pointerdown`, `onBlur` firing on press, focus moving to the pad root, or the AudioContext being created outside a user gesture and never resumed for the pointer path. Fix the real cause; keep the keyboard path unchanged.
- Lift with a complete number: `HomeScreen.handleLift` on an Idle line checks the dial pad's current complete entry (lift the entry state, or expose it via a callback/ref from DialPad) and dials it instead of starting the dial tone.
- Hang up clears the entry: `handleHangUp` resets the dial pad readout even when the line never left Idle (e.g. a reset token or an imperative clear on the DialPad).

### D-PR-G4: Ringback and bell
- Ringback: `transitionSounds.ts` gains a ringback cue (440+480 Hz, 2s on / 4s off) played through the held-tone primitive with a cadence timer, or a looped spec with a flat envelope. HomeScreen starts it when this browser placed the call and the line is Dialing with the callee ringing (the caller line is Dialing between DIAL and pickup), and stops it on Active, Busy, Idle, MACHINE_ANSWERED, hangup, or unmount. The voicemail greeting must not overlap the ringback.
- Bell: replace the RING spec with a synthesized electromechanical bell: a train of short clapper strikes at ~20 Hz for 2s, each strike exciting a few inharmonic partials (e.g. ratios around 1, 2.76, 5.4 relative to ~800-1000 Hz, slight detune between two gongs) with fast attack and ~150–300 ms exponential decay, mixed with a short filtered-noise click per strike; then 4s silence. `MechanicalBell` drives the cadence. Tune by ear-sensible defaults and keep it under a sensible gain.

### D-PR-G5: Answering machine device
- New `AnsweringMachine` component wrapping the existing `AnsweringMachinePanel` behavior (list/play/delete, message-waiting from `MESSAGE_WAITING`) and `GreetingRecorder` (record/preview/save), restyled as a 1960s–70s machine: wood-grain or brown-plastic cabinet (CSS), a cassette window with spinning reels while playing or recording (reduced-motion aware), a red message lamp that blinks while unplayed messages exist, a two-digit counter, and chunky buttons (Play, Next/Prev or a message list, Delete, Record greeting). Rendered on the home screen next to the phone. Keep the existing API calls and tests' behavioral assertions; update markup-specific tests.

### D-PR-G6: Home screen layout
- Header: home name (when set) and number, "Signed in as <member>", and the Leave Home button styled as a proper secondary button aligned right.
- Main: phone and answering machine side by side (stacked on narrow screens).
- Side or below: Who's Home, Who's On The Line, Phonebook.
- A single status area under the header renders, in priority order: mic warning, audio error, autoplay "enable audio" button, busy, voicemail progress, shared-line note, line state. Remove `HouseKeyBanner` from `App.tsx` and delete the component and its tests.

### D-PR-G7: Login and home creation
- Frontend: `CreateLoginScreen` becomes a login-only screen with a "Create a home" button that switches to a new `CreateHomeScreen` (a client-side view state, no router needed; browser back is not required). `CreateHomeScreen` has the explanation, a name field, a key field with "Generate key" (uses `crypto.getRandomValues`, uppercase hex, shown grouped), a copy button, a "Write this down, it won't be shown again" notice, a "Back to login" link, and "Create home". On success it shows the new Home Number and a "Continue" button into the identity step.
- API: `POST /api/homes` accepts an optional JSON body `{ "name": string, "key": string }`. Name: trimmed, 1–50 characters, required when a body is sent by the UI (the API may still accept a missing name for the seed and older clients; decide and test). Key: optional; if present must normalize to 8 hex characters (strip one hyphen, uppercase), else 400; if absent, generate as today. The response keeps `{ homeNumber, key }` for compatibility; the UI ignores the echoed key when it supplied its own.
- Model and store: migration `0010_home_name` adds a nullable `name text` column to `homes`; `models.Home.Name`; `CreateHome(ctx, name, key)` in the service; sqlc queries updated; whoami/session or a home endpoint returns the name so the header can show it; RING carries `fromName` (optional) so caller ID can show it.
- Validation shares the existing house-key normalization (`housekey.go`).

## Pending Revisions — Part H: answering-machine greeting, presence strip, phone book, home settings

Pairs with requirements.md "Pending Revisions — Part H" (PR-H1..PR-H4).

### D-PR-H1: Greeting load, play, and reset
- Root cause: `GreetingRecorder` only records and uploads (`PUT /api/homes/{home}/greeting`); nothing reads the stored greeting back, so the UI has no state after a refresh.
- API (session-protected, home-matched like the other `/api/homes/{home}` routes):
  - `GET /api/homes/{home}/greeting` streams the stored audio with its Content-Type and `Last-Modified`; 404 when the home uses the default greeting. `Cache-Control: no-store`.
  - `DELETE /api/homes/{home}/greeting` removes the custom greeting (row and file) so callers get the default prompt; 204, idempotent.
  - Reuse the machine service and the greeting store; add the missing service and store methods with tests.
- Frontend: a `useGreeting(homeNumber)` hook loads the current greeting on mount (custom with recorded time, or default) and after save or reset. The greeting section shows the kind, the time or the default prompt text, Play, Record (opens the existing record, preview, save flow), and "Use default" when custom. Play uses `playBrowserClip` for custom audio and `speakBrowserPrompt(DEFAULT_VOICEMAIL_PROMPT)` for the default, so the member hears what a caller hears; the machine reels spin while it plays.

### D-PR-H2: Presence strip
- New `PresenceStrip` component rendered between the status area and the main area, containing the two existing sections (keep `WhosHomePanel` and `WhosOnTheLinePanel` as the sections, with their headings and roles, restyled as chip rows). Remove them from the bottom panel grid, which now holds only the phone book.
- Chips: name plus a small dot. Who's Home dots are green; Who's On The Line uses an amber "on air" lamp that glows while the call is Active. The current member's chip appends "(you)" by member id. Empty states stay as short status text ("Nobody's home right now.", "Line's quiet.").
- Narrow screens: the two groups stack; chips wrap.

### D-PR-H3: Phone book
- Restyle `Phonebook` as a spiral-bound address book: cover color and binding in CSS, lined cream page, A–Z thumb tabs down the right edge as real buttons. Contacts are sorted by name (locale compare, case-insensitive) and grouped under letter headings; non-letters go under "#". A tab scrolls to its group; tabs for empty letters are disabled and dimmed.
- Each entry reads like a handwritten line: name, dotted leader, number, with Dial, Edit, Delete actions. The add and edit form sits on a page at the top or bottom. Keep accessible names and the existing API calls; update markup-specific tests only.

### D-PR-H4: Home settings
- Frontend: a "Configure home" button in the header opens a `HomeSettings` view (an in-app view replacing the main area, with a Back button; no router). Two sections:
  - Home name: prefilled, Save; validation shared with `CreateHomeScreen`.
  - House key: current key field, new key field with Generate and copy (shared helpers from `lib/format.ts`; extract the create-home key field into a shared component), the write-it-down notice, and a confirm step ("Change the key? Everyone else in this home will be logged out.").
- API:
  - `PATCH /api/homes/{home}` with `{ "name": string }` returns `{ homeNumber, homeName }`; 400 on a bad name.
  - `POST /api/homes/{home}/rekey` with `{ "currentKey": string, "newKey": string }` returns 204; 400 on a bad new key, 401 on a wrong current key, 429 when throttled (reuse the login limiter, keyed by client IP).
  - Both session-protected and home-matched.
- Service and store: `HomeService.RenameHome` and `HomeService.RekeyHome`; store methods to update `homes.name` and `homes.key_hash`, and `AuthSessionStore.DeleteAuthSessionsForHomeExcept(home, keepTokenHash)`. Rekey verifies the current key, hashes the new one, updates the hash, and revokes the other sessions; do the key update and the session revoke in one transaction.
- Live effects through the hub:
  - Rename broadcasts `HOME_UPDATED { homeName }` to the home's connections; HomeScreen updates the header. Later RINGs carry the new name automatically.
  - Rekey sends `SESSION_REVOKED { reason: "rekeyed" }` to every connection of the home that is not on the kept session, then closes them. The hub needs the auth session behind each connection: record the session token hash at WebSocket upgrade. The frontend handles `SESSION_REVOKED` by dropping local identity and showing the login screen with "The house key was changed. Log in with the new key."
  - Kicked members on an active call leave it through the existing disconnect path.

### D-PR-H5: Tabbed device layout
- New `DeviceTabs` piece in `HomeScreen` with one state value for the right-column device (`"machine" | "phonebook"`) and one for the narrow-screen view (`"phone" | "machine" | "phonebook"`). A `useMediaQuery("(min-width: 48rem)")` hook (guarded for jsdom, injectable for tests) picks the layout; CSS alone handles sizing.
- Wide: grid with the phone column and the right column. The right column has a tablist of two folder tabs above the device panels. Narrow: a fixed bottom tablist of three tabs; the phone is one of the panels.
- Panels: every device is rendered once and stays mounted; the inactive ones get the `hidden` attribute (the same approach as the settings view). Each panel is `role="tabpanel"` with `aria-labelledby` its tab.
- Tabs: `role="tab"`, `aria-selected`, `aria-controls`, roving `tabIndex`; Left/Right (and Home/End) move and activate. Badge text is part of the tab's accessible name ("Answering machine, 2 new").
- Unplayed count: lift the count from the inbox (the panel already computes it) through an `onUnplayedCountChange` callback, falling back to the MESSAGE_WAITING flag (badge without a number) before the inbox loads.
- Initial and remembered choice: read `localStorage["partyline.deviceTab"]` once (guarded); write it on each user choice. Unplayed messages on first load override it to the answering machine.
- Auto-switch on narrow screens: the RING handler and the phone book dial path set the narrow view to `"phone"`. On wide screens these do nothing because the phone is always shown.
- Styling: folder tabs in the cream/harvest-gold palette sitting on the device; the bottom bar in the dark presence-strip style; respect reduced motion; keep the 2554 phone, machine, and phone book visuals unchanged.
