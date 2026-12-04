# Implementation Plan: Party Line

## Overview

This plan builds Party Line as 10 incremental, demoable MVP slices (steps 1–12), plus a follow-on step 14 that adds session persistence and Leave Home (logout) — the authenticated Home Session that survives a browser reload — as a post-MVP hardening slice (Requirement 18). Each step is a working vertical slice that builds on the prior one and ends wired together — no orphaned code. The whole system runs under `docker compose up` (Go onion-architecture backend, React/TS frontend, Postgres via sqlc, LiveKit). The backend follows an onion architecture: `cmd/server/main.go` is a light entry point that constructs every dependency and injects it inward (DI centralized here), `config/config.go` maps env vars to a config struct initialized in `main.go`, the `partyline/` domain layer holds models (`partyline/models`), business-logic services (`partyline/services`), and store interfaces (`partyline/store`), and the `server/` package holds HTTP handlers, middleware, and domain<->http translation. The import rule is `server -> partyline/services -> partyline/store`; `store` must never import `server`, and all dependencies point inward. All tests use standard, table-driven Go tests (`go test`) on the backend and Vitest (`it.each` table-driven) on the frontend — the idiomatic approach for each ecosystem; no property-based testing frameworks are used. Every service and domain unit MUST have unit tests. The only optional work is the stretch goals (step 13), marked `*`. Stretch tasks (step 13) map to Requirement 17 and are explicitly out of MVP scope.

## Tasks

- [x] 1. Docker Compose scaffold and home registry via a Postgres identity primary key
  - [x] 1.1 Scaffold the monorepo, Docker Compose, and tooling
    - Create the Go onion-architecture layout with a runnable entry point: `cmd/server/main.go` (light entry point where all dependencies are constructed and injected into constructors — DI is centralized here), `config/config.go` (env vars → config struct, initialized in `main.go`), the `partyline/` domain layer with subpackages `partyline/models` (domain structs/models), `partyline/services` (business-logic implementations: HomeService, PresenceService, CallService, MachineService), and `partyline/store` (store INTERFACES; sqlc-backed implementations are constructed in `main.go`), the `server/` package (HTTP handlers, middleware, domain<->http translation), and the top-level `integrationtests/` directory (high-level integration suite hitting public APIs)
    - Enforce the onion import rule (`server -> partyline/services -> partyline/store`; `store` must NOT import `server`; dependencies point inward; DI centralized in `cmd/server/main.go`)
    - Scaffold the React/TypeScript frontend (Vite) with a placeholder app shell
    - Write `docker-compose.yml` bringing up backend + frontend + Postgres, with a stubbed LiveKit service entry (to be fleshed out in step 5)
    - Add Go (`go test`) and TS (`vitest`) test runners, Go linting (`golangci-lint`) and TS linting (ESLint/Prettier); all tests are standard table-driven tests (no property-based testing frameworks)
    - Add the `partyline/store` interface boundary so Postgres is swappable for SQLite via config
    - _Requirements: 16.1, 16.2_
  - [x] 1.2 Implement the Home domain and the identity-column home number
    - Add domain types `HomeNumber`, `Home` in `partyline/models` (number ≥ 10000)
    - Define the `homes` table via a migration with a Postgres IDENTITY primary key (`GENERATED ALWAYS AS IDENTITY (START WITH 10000)`) — no custom logic, functions, or stored procedures — and add a sqlc `INSERT ... RETURNING home_number` query behind a `partyline/store` interface
    - Wire `HomeService.CreateHome` (in `partyline/services`) to insert a row and read back the generated Home Number via `RETURNING` (number only; key added in step 2), persisting the Home Number
    - _Requirements: 1.1, 1.2, 1.3, 1.4, 1.5_
  - [x] 1.3 Write unit tests for the Home domain and identity-column inserts
    - Table-driven unit tests covering the `partyline/models` Home type and the `HomeService.CreateHome` store interaction, asserting the identity column starts at 10000 and produces monotonic, unique Home Numbers on insert (no counter row)
    - Include sequential and concurrent insert cases asserting collision-safe allocation: each home gets a unique number ≥ 10000, strictly greater than the previous, with no duplicates (covers Requirements 1.1, 1.2, 1.3)
    - _Requirements: 1.1, 1.2, 1.3, 1.5_

- [x] 2. Create a home with a house key, and login with rate limiting
  - [x] 2.1 Implement house key generation, hashing, and storage
    - Add `HouseKey` type and `generateHouseKey` (an 8-digit integer generated in Go, range 10000000..99999999), `hashKey` (bcrypt or argon2), and `verifyKey` in `partyline/models`/`partyline/services`; store and compare the key as an `int` (any grouping like `8291-5416` is a frontend-only display concern)
    - Extend `HomeService.CreateHome` to generate the key, persist only its hash in `homes.key_hash`, and return the plaintext key exactly once with "write this down" guidance
    - Ensure the plaintext key is never persisted or logged anywhere
    - _Requirements: 2.1, 2.2, 2.3, 2.4, 2.5_
  - [x] 2.2 Implement login with per-home rate limiting
    - Implement `HomeService.Login(home, key, ip)` in `partyline/services`: reject unknown number with "number not in service", reject bad key with invalid-key error
    - Add a per-home rate limiter that rejects with a throttling error BEFORE key verification when the attempt budget is exceeded, and permits attempts again after the window elapses
    - Add HTTP endpoints for create-home and login in the `server` package; wire a minimal frontend create/login screen that shows the key once
    - _Requirements: 3.1, 3.2, 3.3, 3.4, 3.5_
  - [x] 2.3 Write unit tests for login, rate limiting, and key confidentiality
    - Table-driven unit tests for the `HomeService.Login` service: unknown number, bad key, successful verify, rate-limit blocks after N attempts in window, and reset after window elapses
    - Add key-confidentiality cases: the plaintext key never appears in persisted/logged state, only its hash is stored, and the hash verifies / plaintext round-trips through verify (covers Requirements 2.2, 2.3, 2.4)
    - _Requirements: 2.2, 2.3, 2.4, 3.1, 3.2, 3.3, 3.4, 3.5_

- [x] 3. Member identity and automatic presence over WebSocket
  - [x] 3.1 Implement member identity
    - Add `Member`/`MemberID` types in `partyline/models` and `HomeService.IdentifyMember(home, name)` in `partyline/services`
    - Treat `(home_number, name)` as the identity key for returning members; accept freeform names for new members; reject empty names requesting a non-empty name
    - Add the "Who are you?" identity step to the frontend after login, remembering the name per home
    - _Requirements: 4.1, 4.2, 4.3, 4.4, 4.5_
  - [x] 3.2 Implement the WebSocket hub and presence lifecycle
    - Build the WebSocket hub in the `server` package with a per-home connection registry and JSON message codecs
    - Implement `PresenceService` (in `partyline/services`): mark present on connect (`onConnect` upserts a session), handle heartbeat (`onHeartbeat` touches last-heartbeat), mark absent on disconnect (`onDisconnect`), and run a periodic reaper that drops timed-out sessions
    - Broadcast `WHOS_HOME` to all present members whenever the present set changes; scope everything per home
    - Wire a frontend WebSocket client that sends heartbeats and renders the Who's_Home panel
    - _Requirements: 5.1, 5.2, 5.3, 5.4_
  - [x] 3.3 Write unit tests for the reaper and per-home scoping
    - Unit tests for `PresenceService`: heartbeat-timeout reaping, disconnect handling, and that presence/broadcasts never leak across homes
    - Add table-driven connect/heartbeat/disconnect/timeout sequences asserting a member is present iff a live connection with a recent heartbeat exists (covers Requirements 5.1, 5.2, 5.3)
    - _Requirements: 5.1, 5.2, 5.3, 5.4_

- [x] 4. Retro phone UI, phonebook, and ring signaling (no real audio yet)
  - [x] 4.1 Build the skeuomorphic retro handset UI
    - Implement the handset, dial pad for entering Home Numbers, on/off-hook interactions, and a mechanical bell component
    - Render distinct Who's_Home and Who's_On_The_Line panels (the latter populated in later steps)
    - _Requirements: 7.1, 7.2, 7.5_
  - [x] 4.2 Implement the per-home phonebook
    - Add `Phonebook`/`Contact` types in `partyline/models` and `phonebook_contacts` persistence behind a `partyline/store` interface
    - Implement HomeService phonebook CRUD (in `partyline/services`) scoped to the owning home; validate contact numbers are valid 5-digit home numbers and reject invalid ones; never expose contacts globally
    - Add a frontend phonebook editor (view/edit) with dial-from-phonebook
    - _Requirements: 6.1, 6.2, 6.3, 6.4, 6.5, 6.6_
  - [x] 4.3 Implement ring signaling against a stubbed Active state
    - Add the `Line`/`LineState` types in `partyline/models` and the call-state machine skeleton (Idle, Ringing, Dialing, Active, Busy) in `partyline/services` with the signaling transitions
    - Implement `CallService.Dial` → transitions caller to Dialing and callee to Ringing, ringing every present member of the target home (fan-out `RING` over WebSocket)
    - Implement `Pickup`/`Hangup` signaling transitions against a stubbed Active (no LiveKit yet): Ringing→Active on pickup, Active→Idle on hangup
    - Wire dial-from-dialpad and dial-from-phonebook to the backend; ring the mechanical bell on `RING`
    - _Requirements: 6.4, 8.1, 8.2, 8.3, 8.4_
  - [x] 4.4 Write unit tests for phonebook validation, ring signaling, and the frontend call-state reducer
    - Table-driven unit tests for the phonebook service (number validation and home scoping) and `CallService` state-machine tests for Dial→Ringing fan-out and pickup/hangup signaling transitions
    - Add table-driven (`it.each`) Vitest tests for the frontend call-state reducer: for each signaling event sequence the reducer only ever holds one of the five valid states and transitions match the machine (covers Requirements 8.1, 8.4)
    - _Requirements: 6.1, 6.6, 8.1, 8.2, 8.4_

- [x] 5. Real audio via LiveKit with pickup/hangup sounds
  - [x] 5.1 Implement the LiveKitService adapter and room lifecycle
    - Flesh out the LiveKit service in docker-compose and implement `LiveKitService` (`EnsureRoom`, `MintToken`, `CloseRoom`) as an adapter constructed in `cmd/server/main.go` and injected into `partyline/services`, mapping each home line to exactly one room (`home-<number>`)
    - On pickup, admit both answerer and remote caller with scoped per-participant tokens; on last-participant hangup, close the room
    - Add graceful failure handling: on room/token failure revert the line to Idle and surface a non-fatal error
    - _Requirements: 9.1, 9.2, 9.3, 9.5_
  - [x] 5.2 Wire the frontend LiveKit client and transition sounds
    - Join the room and publish the mic on `JOIN_ROOM`; subscribe to the server-mixed audio while Active
    - Play the prerecorded handset-lift sound on pickup and receiver-down sound on hangup; animate handset lift/receiver-down
    - _Requirements: 7.3, 7.4, 9.4_
  - [x] 5.3 Write unit/integration tests for room join and teardown
    - Under `docker compose`, drive a one-caller/one-answerer call and assert room creation on pickup, both participants admitted, and room teardown on hangup
    - _Requirements: 9.1, 9.2, 9.3, 9.5_

- [x] 6. Party line — whole house on one call
  - [x] 6.1 Implement party-line join and drop in the call-state machine
    - Extend `Pickup` (in `partyline/services`) so a present member of an Active home joins the existing room without leaving Active; maintain the `OnTheLine` participant set
    - Extend `Hangup` so dropping a member on a multi-party call removes only that member and keeps the call Active; last-participant-out closes the room and sets the line Idle
    - Broadcast `ON_THE_LINE` updates whenever the participant set changes; deliver every participant's audio to the caller
    - _Requirements: 10.1, 10.2, 10.3, 10.4, 10.5_
  - [x] 6.2 Render the live Who's_On_The_Line panel
    - Update the frontend to render Who's_On_The_Line distinct from Who's_Home, updating live on `ON_THE_LINE`
    - _Requirements: 10.6_
  - [x] 6.3 Write unit tests for party-line join and room teardown
    - Table-driven `CallService` unit tests: present-member pickups against an Active line each join the existing room and are never classified Busy (covers Requirements 10.1, 10.2, 11.5)
    - Join/drop sequences assert that when the on-the-line set empties, the room is closed and the line returns to Idle (covers Requirement 10.4)
    - _Requirements: 10.1, 10.2, 10.4, 11.5_

- [x] 7. One line per house, busy signal, and edge cases
  - [x] 7.1 Enforce the single-line rule and busy classification
    - Implement `isBusy(home)` (a DIFFERENT call already owns the line) in the `partyline/services` state machine; a competing dial transitions the caller to Busy and returns busy tone + busy UI, leaving the existing call undisturbed
    - Ensure housemates still join the existing Active call rather than being blocked; Busy→Idle on the busy caller's hangup
    - Render the busy tone and busy UI on the frontend
    - _Requirements: 11.1, 11.2, 11.3, 11.4, 11.5, 11.6_
  - [x] 7.2 Handle dial edge cases
    - Reject self-dial (keep line Idle), return "number not in service" for unknown numbers (keep line Idle)
    - Handle caller-hangs-up-during-ring: cancel ring timer, stop the mechanical bell on all callee browsers, release the unused room, callee Ringing→Idle and caller Dialing→Idle
    - Surface the corresponding UI cues on the frontend
    - _Requirements: 12.1, 12.2, 12.3, 12.4_
  - [x] 7.4 Write unit tests for the single-line rule and edge cases
    - Table-driven unit tests for the `CallService`: self-dial rejection, unknown-number, and caller-hangup-during-ring transitions
    - Add dial/pickup/hangup sequences across multiple homes asserting at most one distinct active call owns each line and competing calls are classified Busy (covers Requirements 11.1, 11.2, 11.3, 11.4, 8.1, 9.1)
    - _Requirements: 8.1, 9.1, 11.1, 11.2, 11.3, 11.4, 12.1, 12.2, 12.3, 12.4_

- [x] 8. Household answering machine
  - [x] 8.1 Implement greeting record, preview, and replace
    - Add `AnsweringMachine`/`Greeting` types in `partyline/models` and greeting persistence on the storage volume behind a `partyline/store` interface (one active greeting per home, replacing the previous)
    - Implement `MachineService.SaveGreeting` (in `partyline/services`) with type/size validation rejecting invalid uploads
    - Add the frontend greeting recorder (MediaRecorder → preview → save)
    - _Requirements: 13.1, 13.2, 13.3, 13.4_
  - [x] 8.2 Implement ring-out routing and egress message capture
    - Start the ring timer on Ringing; on timeout with no present answerer, `CallService.OnRingTimeout` routes the call to `MachineService.RouteToMachine`
    - Play greeting + beep to the caller, start LiveKit egress on the caller's track; on caller hangup stop egress, write exactly one Message into the inbox, set the message-waiting indicator, and set the line Idle
    - Ensure the machine NEVER engages on a Busy line
    - Add `StartEgress`/`StopEgress` to the LiveKitService adapter (constructed in `cmd/server/main.go`)
    - _Requirements: 14.1, 14.2, 14.3, 14.4, 14.5, 14.6_
  - [x] 8.3 Implement the inbox (list/play/delete) and message-waiting indicator
    - Add `Message` persistence (behind a `partyline/store` interface) and `MachineService.ListMessages`/`PlayMessage`/`DeleteMessage`, allowing any present member to manage the inbox
    - Keep the message-waiting indicator set while at least one unplayed message exists and clear it when none remain
    - Add the frontend answering-machine panel (message-waiting light, list, play, delete)
    - _Requirements: 15.1, 15.2, 15.3, 15.4, 15.5_
  - [x] 8.4 Write unit tests for greeting validation, egress capture, and busy-line protection
    - Table-driven unit tests for the `MachineService`: greeting replace/validation and message-waiting set/clear transitions
    - Route-to-machine + caller-hangup sequences assert exactly one Message is written and the message-waiting indicator is set (covers Requirements 14.4, 14.5)
    - Dials against busy lines assert the caller gets the busy signal and never the greeting (covers Requirements 14.6, 11.3)
    - _Requirements: 11.3, 13.2, 13.3, 13.4, 14.4, 14.5, 14.6, 15.4, 15.5_

- [x] 9. Session persistence and Leave Home (logout)
  - [x] 9.1 Implement the AuthService and session store
    - Add `SessionToken`/`AuthSession` types in `partyline/models` and an `AuthService` in `partyline/services` with `IssueSession(home, memberName)`, `ResolveSession`, `UpdateSessionName`, and `RevokeSession`. `AuthSession` carries `Home`, the remembered `MemberName` (non-authenticating convenience data, may be `""`), and `ExpiresAt`
    - Mint a cryptographically random opaque token at issue, persist ONLY its SHA-256 hash with an absolute expiry (plus the remembered member name), and return the plaintext exactly once; never persist or log the plaintext token
    - Define the `auth_sessions` table via a migration (`id`, `home_number` FK, `member_name` nullable, `token_hash`, `created_at`, `expires_at`) with sqlc queries behind a `partyline/store` interface (insert, lookup-by-hash, update-name-by-hash, delete-by-hash); resolve returns the home AND the remembered name, fails closed on unknown/expired/revoked tokens, and cleans up an expired row opportunistically
    - Scope the session's AUTHENTICATION to a Home (not a Member) per the shared-house-key model, while storing the member name on the session as remembered, non-authenticating convenience data so a reload restores the name without retyping; `IssueSession` mints an INDEPENDENT session per browser so two browsers on one home hold two separate rows (revoking/expiring one never affects the other)
    - _Requirements: 18.1, 18.2, 18.3, 18.6, 18.8, 18.9, 18.10_
  - [x] 9.2 Issue the session cookie on login and add auth middleware (HTTP + WebSocket)
    - On successful `HomeService.Login`, call `AuthService.IssueSession(home, memberName)` (member name may be empty if not yet provided) and set the token as an httpOnly, SameSite, path-scoped cookie on the login response
    - Add `server` middleware that resolves the session cookie to the authenticated home (and remembered name), attaches it to the request context, and returns 401 for protected Home operations when the cookie is missing or does not resolve
    - Add a `GET /api/session` (whoami) endpoint that returns the authenticated home AND the remembered member name for a valid cookie (used by the frontend to restore state) and 401 otherwise; add an endpoint/path for `UpdateSessionName` so the member can set/change the remembered name on their own session without re-authenticating
    - Replace the temporary `?home=&member=` trust seam on the WebSocket upgrade: authenticate the home from the session cookie and refuse the upgrade when it does not resolve; the member name identifying who within the home comes from the session's remembered name (the freeform name is still non-authenticating)
    - _Requirements: 18.1, 18.3, 18.4, 18.5, 18.10_
  - [x] 9.3 Add Leave Home (logout) and frontend session restore
    - Add a `POST /api/logout` endpoint that calls `AuthService.RevokeSession` for the presented token (revoking ONLY that browser's session, leaving other sessions of the same home untouched) and clears the session cookie (Max-Age=0)
    - On app load, call the whoami endpoint to restore the logged-in home AND the remembered member name without prompting for the Home Number, House Key, or name; when the member sets/changes their name, persist it to their session via `UpdateSessionName` (the client-held copy stays as a fast cache)
    - Add a "Leave Home" button to the Retro_Handset_UI that calls logout, returns to the create/login screen, and clears the locally held member identity for that browser only
    - _Requirements: 18.3, 18.4, 18.6, 18.7, 18.9_
  - [x] 9.4 Write unit tests for session issue/resolve/revoke and auth gating
    - Table-driven unit tests for `AuthService`: issue returns plaintext once and stores only the hash; issue records the remembered member name and resolve returns it alongside the home; resolve succeeds for a valid token and fails closed for unknown/expired/revoked tokens; revoke makes every later resolve fail; the resolved home equals the home that logged in (covers Requirements 18.1, 18.2, 18.3, 18.5, 18.6 and design Property 8)
    - Add a per-browser independence case: two sessions issued for the SAME home resolve independently, and revoking/expiring one leaves the other fully resolvable (covers Requirements 18.9); and an `UpdateSessionName` case: changing the name on one session updates only that session and never re-authenticates or touches another (covers Requirement 18.10)
    - Add `server` middleware tests: a valid cookie resolves and reaches the handler; a missing/invalid cookie yields 401 on protected routes and refuses the WebSocket upgrade
    - Add table-driven (`it.each`) Vitest tests for the frontend session-restore logic: a valid whoami restores the home AND the remembered name without prompting, an unauthenticated whoami shows the login screen, and Leave Home clears local identity and returns to login for that browser only
    - _Requirements: 18.2, 18.3, 18.5, 18.6, 18.7, 18.9, 18.10_

- [x] 10. Checkpoint — ensure all tests pass
  - Ensure all tests pass, ask the user if questions arise.

- [x] 11. Light-spooky polish, hero aesthetic, and accessibility
  - [x] 11.1 Apply retro + light-spooky presentation and full sound design
    - Add dim-street hero framing, Halloween dressing, retro type/textures, and smooth call transitions
    - Complete the sound design: eerie-tinged mechanical bell, dial tone, off-hook, connect, busy, and hang-up sounds
    - Dress the answering machine: blinking message light, tape-click sounds, greeting/beep audio
    - _Requirements: 7.1, 7.2, 7.3, 7.4_
  - [x] 11.2 Accessibility pass
    - Add keyboard dialing, visible focus states, captions for audio cues, and reduced-motion support
    - _Requirements: 7.1, 7.5_
  - [x] 11.3 Write smoke and accessibility tests
    - Frontend smoke test for the handset/panels rendering and a basic a11y check (keyboard dialing, focus, reduced-motion)
    - _Requirements: 7.1, 7.5_

- [x] 12. Verify full flow under Docker Compose and submission hygiene
  - [x] 12.1 Wire fresh-checkout boot and demo seeding
    - Ensure `docker compose up` on a fresh checkout brings up backend, frontend, Postgres, and LiveKit together, with greetings/messages on a local Docker volume
    - Seed demo homes on startup so the full flow is demonstrable end-to-end
    - _Requirements: 16.1, 16.3, 16.6_
  - [x] 12.2 Add submission artifacts
    - Add an open-source LICENSE file and a README; ensure `/.kiro` is committed and NOT gitignored (verify `.gitignore` does not exclude it)
    - _Requirements: 16.4, 16.5_
  - [x] 12.3 Build the high-level public-API integration suite in `integrationtests/`
    - Build a very-high-level, coarse/black-box integration suite in the top-level `integrationtests/` directory that drives the system's top-level PUBLIC APIs end-to-end (the HTTP / public service entry points) under `docker compose` — call public APIs ONLY, do NOT import internal packages (`partyline/*`, `server/*`)
    - Exercise the full flow through the public surface: create home (key shown once) → login (with rate limiting) → identify member → phonebook CRUD → dial / ring / pickup / hangup → party-line join/drop → busy → ring-out → answering-machine capture → playback/delete
    - This folds in and replaces the former two-browser end-to-end smoke test (keeping its requirement references) to avoid duplication
    - _Requirements: 1.1, 1.2, 1.3, 1.4, 1.5, 2.1, 2.2, 2.3, 2.4, 2.5, 3.1, 3.2, 3.3, 3.4, 3.5, 4.1, 4.2, 4.3, 4.4, 4.5, 5.1, 5.2, 5.3, 5.4, 6.1, 6.2, 6.3, 6.4, 6.5, 6.6, 7.1, 7.2, 7.3, 7.4, 7.5, 8.1, 8.2, 8.3, 8.4, 9.1, 9.2, 9.3, 9.4, 9.5, 10.1, 10.2, 10.3, 10.4, 10.5, 10.6, 11.1, 11.2, 11.3, 11.4, 11.5, 11.6, 12.1, 12.2, 12.3, 12.4, 13.1, 13.2, 13.3, 13.4, 14.1, 14.2, 14.3, 14.4, 14.5, 14.6, 15.1, 15.2, 15.3, 15.4, 15.5, 16.1, 16.6_

- [x] 13. Final checkpoint — ensure all tests pass
  - Ensure all tests pass, ask the user if questions arise.

- [x] 15. Part A revisions — create/login/identity hardening (manual-QA feedback)
  - Implements the "Pending Revisions — Part A" items (PR-1..PR-8) in requirements.md / design.md. Each subtask carries its unit tests; the integration suite and demo-seed/credentials are updated to match. See the design D-PR notes for the concrete data-model/pseudocode changes.
  - [x] 15.1 Random, non-guessable Home Numbers (PR-2 / D-PR-2)
    - Replace the `homes` identity/auto-increment primary key with an application-allocated random 5-digit `home_number` (10000..99999) + unique PK constraint; add a migration altering `homes`; change the sqlc insert to supply `home_number`; implement bounded collision-retry in `HomeService.CreateHome`
    - Update the demo seeder (drop the `OVERRIDING SYSTEM VALUE`/`setval` identity approach; insert the two fixed demo homes directly) and replace task 1.3's monotonic-allocation unit test with range + uniqueness + concurrency-safety (unique-violation retry) cases
    - _Requirements: 1.1, 1.3, 1.4, 1.5 (revised per PR-2)_
  - [x] 15.2 Alphanumeric House Key (PR-3 / D-PR-3)
    - Change `HouseKey` from `int` to an 8-char alphanumeric string domain type; update `generateHouseKey`/`hashKey`/`verifyKey`, the `Login` signature, the login/create wire shapes, and `config` demo-key constants; keep bcrypt/argon2 hashing over the canonical string
    - Update the frontend `formatHouseKey` grouping (`XXXX-XXXX`), the login input (strip hyphen, uppercase), and the placeholder copy (PR-8: `13A4-B82F`); update all affected unit tests + the integration suite's key handling + the seeded demo credentials
    - _Requirements: 2.1, 2.2, 2.3, 2.4, 2.5 (revised per PR-3), 7.x (placeholder)_
  - [x] 15.3 Create-home auto-login + key shown inside the home (PR-1 / D-PR-1)
    - On `POST /api/homes`, issue a Session (AuthService.IssueSession) and set the session cookie on the 201 response; frontend transitions straight into the logged-in Home view and renders the one-time key there (not on a standalone pre-login card)
    - Add server + frontend tests for the auto-login-on-create path
    - _Requirements: 1.x flow, 2.5 (revised per PR-1), 18.1_
  - [x] 15.4 Login hardening: no home-existence leak + per-IP rate limiting (PR-4, PR-5 / D-PR-4, D-PR-5)
    - On the LOGIN path, return the same invalid-key error for an unknown Home Number as for a bad key (no "number not in service" on login; keep it on the dial path); stop mapping `ErrNumberNotInService` to 404 on `/api/login`
    - Change the login rate limiter scope from per-Home to per-IP (keyed on the request client IP, honoring X-Forwarded-For first hop)
    - Update unit tests (login + limiter) and the integration suite's unknown-number-on-login expectation
    - _Requirements: 3.2, 3.3, 3.4, 3.5 (revised per PR-4, PR-5)_
  - [x] 15.5 Name: validation (1..100) + remembered across logout (PR-6, PR-7 / D-PR-6, D-PR-7)
    - Add `MaxMemberNameLen = 100`; enforce 1..100 (after trim) in `ValidMemberName`/`IdentifyMember`; server maps a violation to 400
    - Keep the per-Home remembered-name cache (localStorage) across Leave Home so re-login pre-fills the name; refine the logout flow so it clears the active session identity but NOT the remembered name
    - Table-driven unit tests for the name bounds (empty, 1, 100, 101, whitespace-only) and a frontend test that re-login pre-fills the remembered name after logout
    - _Requirements: 4.1, 4.2, 4.5 (revised per PR-7), 18.7 (refined per PR-6)_
  - [x] 15.6 Update tests and docs end to end
    - Re-run and fix the full backend + frontend suites and the docker-tagged integration suite for all of 15.1–15.5; update the README/demo-credentials if the key format or demo homes changed; ensure a fresh `docker compose up` still auto-migrates + seeds and the Part A manual-QA steps pass
    - _Requirements: 16.1, 16.6_

## Optional Stretch Tasks (NOT required for MVP — Requirement 17)

These are explicitly out of MVP acceptance scope and recorded as future direction. They are feature-flagged where applicable so a failure never destabilizes the core demo.

- [ ]* 14.1 PSTN showpiece via LiveKit SIP trunk
  - Feature-flagged integration adding a real phone as another LiveKit participant via a SIP trunk; isolated so a trunk hiccup never destabilizes the core path
  - _Requirements: 17.1_
- [ ]* 14.2 Phone theme selector
  - Swappable skins and sound sets (Western Electric 2554 / desk 554 / AT&T Slimline) selectable per home
  - _Requirements: 17.2_
- [ ]* 14.3 Epitaph messages, hidden operator, and wrong-number easter egg
  - Away "epitaph" greetings, a hidden operator, and a wrong-number easter egg
  - _Requirements: 17.3_
- [ ]* 14.4 Multiple phones per home with per-room extensions
  - Support multiple handsets per home addressable by per-room extensions
  - _Requirements: 17.4_

## Notes

- The backend uses an onion architecture: `cmd/server/main.go` (light entry point + centralized dependency injection), `config/config.go` (env → config), `partyline/models` (domain models), `partyline/services` (business logic), `partyline/store` (store interfaces, sqlc-backed impls injected from `main.go`), `server/` (HTTP handlers, middleware, domain<->http translation), and `integrationtests/` (black-box public-API suite). Imports point inward: `server -> partyline/services -> partyline/store`, and `store` never imports `server`.
- Unit tests are REQUIRED, not optional: every service and domain unit must have unit tests, and each implementation task's unit tests cover that task's code. All tests are standard, table-driven Go tests (`go test`) on the backend and Vitest `it.each` table-driven tests on the frontend — the idiomatic approach for each ecosystem. No property-based testing frameworks are used; the `*` marker applies only to the stretch goals (step 13).
- Each task references specific requirement sub-criteria for traceability and aligns with the design's components, call-state machine, and LiveKit room lifecycle.
- Checkpoints (tasks 9 and 12) ensure incremental validation; each of steps 1–8 is a working, demoable slice that ends wired together.
- The design's seven correctness invariants are each covered by table-driven cases folded into the relevant required unit-test task (e.g. collision-safe allocation in 1.3, one-line-per-home in 7.4, egress-produces-one-message and machine-never-answers-busy in 8.4); unit and integration tests cover examples, edge cases, and wiring.
- The high-level integration suite (task 11.3) lives in the top-level `integrationtests/` directory and is black-box: it drives public APIs only and must not import internal packages.
- The only optional work is the stretch tasks (step 13), which map to Requirement 17 and are not part of MVP acceptance.

## Task Dependency Graph

```json
{
  "waves": [
    { "id": 0, "tasks": ["1.1"] },
    { "id": 1, "tasks": ["1.2"] },
    { "id": 2, "tasks": ["1.3", "2.1"] },
    { "id": 3, "tasks": ["2.2"] },
    { "id": 4, "tasks": ["2.3", "3.1"] },
    { "id": 5, "tasks": ["3.2"] },
    { "id": 6, "tasks": ["3.3", "4.1", "4.2"] },
    { "id": 7, "tasks": ["4.3"] },
    { "id": 8, "tasks": ["4.4", "5.1"] },
    { "id": 9, "tasks": ["5.2"] },
    { "id": 10, "tasks": ["5.3", "6.1"] },
    { "id": 11, "tasks": ["6.2", "6.3", "7.1"] },
    { "id": 12, "tasks": ["7.2"] },
    { "id": 13, "tasks": ["7.4", "8.1"] },
    { "id": 14, "tasks": ["8.2"] },
    { "id": 15, "tasks": ["8.3"] },
    { "id": 16, "tasks": ["8.4", "10.1"] },
    { "id": 17, "tasks": ["10.2", "10.3", "11.1"] },
    { "id": 18, "tasks": ["11.2", "11.3"] },
    { "id": 19, "tasks": ["14.1"] },
    { "id": 20, "tasks": ["14.2"] },
    { "id": 21, "tasks": ["14.3"] },
    { "id": 22, "tasks": ["14.4"] },
    { "id": 23, "tasks": ["13.1", "13.2", "13.3", "13.4"] }
  ]
}
```
- [x] 16. Part B revisions — fix calling, old-school dialing, DTMF (manual-QA feedback)
  - Implements the "Pending Revisions — Part B" items (PR-B1..PR-B6) in requirements.md / design.md (D-PR-B1..D-PR-B6). PR-B1 is a BUG FIX that unbreaks calling end-to-end and must land first; the rest are dialing/audio UX.
  - [x] 16.1 Fix the WebSocket presence-identity bug so calling works (PR-B1 / D-PR-B1)
    - In `server/hub.go` ServeWS, use the `?member=<id>` canonical Member id (not the session's remembered display name) as the presence identity passed to PresenceService.Join; keep resolving the HOME from the session cookie; reject the upgrade when no member id is supplied
    - Add a server regression test: a session carrying a remembered NAME still Joins by the `?member=` id, and DIAL reaches the call service (e.g. a presence fake that rejects non-UUID identities, or assert the identity passed to Join)
    - Verify against the live stack that dialing the other browser now RINGS (the WebSocket stays open; RING/CALL_STATE frames flow)
    - _Requirements: PR-B1; Req 5.x, 8.1, 8.2_
  - [x] 16.2 Request mic on entering the home; verify + fix end-to-end audio (PR-B3 / D-PR-B3)
    - Request microphone permission when the home screen mounts (member logged in + identified) via an injectable pre-warm helper (default real getUserMedia; no-op under jsdom), so the mic is ready before a call connects; a denial is non-fatal and never breaks the UI or signaling
    - With calling fixed (16.1), verify pickup → JOIN_ROOM → two-way audio against the stack; confirm `liveKitServerUrl()` resolves behind compose/nginx; ensure BOTH ends (caller and answerer) receive JOIN_ROOM and join the room so audio is bidirectional — fix the caller-side JOIN_ROOM delivery if it isn't reaching the caller's live connection
    - Vitest test: the pre-warm helper is invoked on home-screen mount and a rejection is handled gracefully
    - _Requirements: PR-B3; Req 9.1, 9.2, 9.3, 9.4_
  - [x] 16.3 Old-school dialing: lift-first, inter-digit auto-dial, `#` sends, remove Call/Clear (PR-B4 / D-PR-B4)
    - `DialPad.tsx`: remove Call/Clear buttons; accept digits only while off-hook; auto-dial after a short injectable inter-digit timeout once a full Home Number is entered; `#` places the call immediately; Backspace still erases
    - Update DialPad/Handset/HomeScreen tests for the new interaction (no Call/Clear buttons; timeout + `#` dialing)
    - _Requirements: PR-B4 (supersedes Req 7.1 dial interaction)_
  - [x] 16.4 Remove the on-hook/off-hook label and the Sound caption (PR-B5, PR-B2 / D-PR-B5, D-PR-B2)
    - `Handset.tsx`: remove the textual On hook/Off hook status line (keep aria-pressed)
    - Remove the `soundCaption` live region + caption plumbing from `HomeScreen.tsx` and `AnsweringMachinePanel.tsx`, the `.sound-caption*` CSS, and (if unused) `lib/soundCaption.ts`; update the a11y/HomeScreen tests that asserted the caption
    - _Requirements: PR-B2, PR-B5 (refine Req 7.1, 7.5)_
  - [x] 16.5 DTMF tone on key press, sustained while held (PR-B6 / D-PR-B6)
    - Extend `lib/transitionSounds.ts` with a sustained press-and-hold tone primitive (start per-key pitch → stop), guarded for no-WebAudio; wire dial-pad keys to start the tone on pointer/key DOWN and stop on UP/leave/blur so holding a key gives a continuous beep at that key's pitch
    - Table-driven tests for the per-key pitch mapping (pure) and the hold/release wiring (injected player)
    - _Requirements: PR-B6 (refine Req 7.2)_
  - [x] 16.6 Re-run suites + manual-QA recheck
    - Backend + frontend test/lint/typecheck green; `go vet -tags docker` compiles; fresh `docker compose up` and confirm a call between two browsers rings, connects, and has two-way audio; the dial pad is old-school (lift→dial→timeout/`#`), no Call/Clear, no hook label, no Sound caption, and keys beep while held
    - _Requirements: PR-B1..PR-B6_

- [x] 17. Part C revisions — call teardown bug, dialing UX, echo test (manual-QA feedback)
  - Implements requirements.md "Pending Revisions — Part C" (PR-C1..PR-C6) / design.md D-PR-C1..D-PR-C6. PR-C1 is a BUG FIX (2-party hangup doesn't tear down) and should land first.
  - [x] 17.1 Fix 2-party hangup teardown so hanging up ends the call for both homes (PR-C1 / D-PR-C1)
    - Reproduce with a FAILING unit test first (Dial→Pickup→Active, CALLER hangs up → assert BOTH lines Idle + room closed), then fix so a hangup from EITHER end with no other participant on that side closes the room and returns both ends to Idle; preserve the party-line "others remain → stays Active" behavior
    - Likely fix: track the caller on its own home's on-the-line set when the call goes Active (symmetric sets), or special-case the caller end in Hangup to drive peer teardown
    - _Requirements: PR-C1; Req 10.4, 9.3, 9.5_
  - [x] 17.2 Dial pad: allow on-hook dialing + bring back the Call button (PR-C2, PR-C3 / D-PR-C2, D-PR-C3)
    - Handset: dial pad enabled by `canDial(callState)` ALONE (drop the off-hook requirement from PR-B4) so digits can be entered on-hook
    - DialPad: re-add a "Call" button that places the call; keep `#`-sends + inter-digit auto-dial as additional triggers; do not re-add "Clear"
    - _Requirements: PR-C2, PR-C3 (supersede PR-B4)_
  - [x] 17.3 Keep the dialed number visible after placing the call (PR-C4 / D-PR-C4)
    - Stop resetting the display to "-----" on dial; keep the dialed number shown until the line returns to Idle (hangup) or a new number is started; ensure re-dial clears the old number
    - _Requirements: PR-C4_
  - [x] 17.4 Continuous dial tone (PR-C5 / D-PR-C5)
    - Replace the looped-blip DIAL_TONE with a sustained, flat, gapless held tone (350+440 Hz) using/extending the sustained-tone primitive from 16.5; starts on off-hook-with-nothing-dialed, stops on dial/leave-Idle/hangup; leave the busy-tone cadence unchanged
    - _Requirements: PR-C5 (refine Req 7.1, 7.2)_
  - [x] 17.5 `*55` echo/loopback test number (PR-C6 / D-PR-C6)
    - Add a `*55` echo test target: recognize it at the dial layer (pure classifier: echo vs home number), route to an echo/loopback path, and either a server-side echo participant (preferred, feature-flagged if the dev stack can't run it) or a clearly-labeled FRONTEND local-mic loopback so a single tester confirms mic capture + playback in one browser; document which shipped
    - Unit-test the `*55` recognition + routing; frontend-test the loopback affordance if client-side
    - _Requirements: PR-C6_
  - [x] 17.6 Re-run suites + manual-QA recheck
    - Backend + frontend test/lint/typecheck green; `go vet -tags docker` compiles; fresh `docker compose up` and confirm: hanging up ends the call on both homes; digits dial on-hook; the Call button works and the dialed number stays visible; the dial tone is a continuous beep; `*55` echoes audio back to a single tester
    - _Requirements: PR-C1..PR-C6_

- [x] 18. Part D revisions — presence/line-state scoping, phonebook live push, cross-host WebSocket (manual-QA feedback)
  - Implements requirements.md Part D (PR-D1..PR-D5) / design.md D-PR-D1..D-PR-D5. PR-D5 is a BUG FIX (calling from another LAN computer never opens the signaling socket) and is high-impact; it can land first.
  - [x] 18.1 Cross-host WebSocket: private-LAN origin allowlist + resilient client (PR-D5 / D-PR-D5)
    - Backend: allow WS upgrades from loopback + RFC1918 private origins (10/8, 172.16/12, 192.168/16) out of the box via an explicit origin check (parse Origin with net/url + net.ParseIP, classify with IsLoopback/IsPrivate), falling through to configured AllowedWSOrigins for explicit hosts; keep public origins rejected (CSRF preserved) and PARTYLINE_ALLOWED_WS_ORIGINS overridable; document the private-LAN default
    - Frontend (presenceClient.ts): guard send() on readyState===OPEN so a non-OPEN socket never throws; add transparent reconnect with capped backoff on unexpected close/error; close() cancels pending reconnect; keep injectable socket/timer seams
    - Unit-test: loopback + three RFC1918 ranges upgrade, public origin rejected, configured allowlist still works; client drops send on non-OPEN, reconnects on unexpected close (fake timers), does NOT reconnect on intentional close, backoff caps/resets
    - _Requirements: PR-D5_
  - [x] 18.2 Scope Who's_On_The_Line to the same home + populate the dialing member (PR-D3 / D-PR-D3)
    - Fix the cross-home leak: broadcastOnTheLine must send EACH home its OWN participant roster, never one home list to the peer home
    - Add the dialing member to onTheLine[callerHome] at Dial (Idle to Dialing) and broadcast the caller home own roster then; remove + rebroadcast on Hangup/abandon/Busy so an abandoned dial does not strand them
    - Unit-test: connected 2-home call broadcasts Home A members to A and Home B members to B (never crossed); dialing member on onTheLine[caller] after Dial, gone after Hangup
    - _Requirements: PR-D3_
  - [x] 18.3 Shared-line lockout + whole-house line state (PR-D1 / D-PR-D1)
    - Verify whole-house CALL_STATE visibility end to end (a housemate must see Dialing when a member dials); fix the client if it does not
    - UI: disable the dial pad + Call button whenever the home line is non-Idle, with a note (Someone at home is on the line); keep pickup/answer available
    - Backend guard: refuse a competing OUTBOUND dial from a home whose own line is non-Idle (sentinel, state untouched); unit-test it
    - _Requirements: PR-D1_
  - [x] 18.4 Phonebook live push over the presence socket (PR-D4 / D-PR-D4)
    - Add a PHONEBOOK_CHANGED server-to-client WS message (lightweight signal) + a per-home BroadcastPhonebookChanged(home) hub fan-out called after a successful add/edit/delete; strictly per-home
    - Frontend: handle PHONEBOOK_CHANGED in usePresence (new onPhonebookChanged signal) and re-run the Phonebook refresh/listContacts on receipt
    - Unit-test: a contact mutation broadcasts to the owning home connections only; the frontend re-fetches on the signal; cross-home isolation holds
    - _Requirements: PR-D4_
  - [x] 18.5 Remove the Dialing XXXXX indicator (PR-D2 / D-PR-D2)
    - Delete the dialing-status paragraph from HomeScreen.tsx; the Line: {callState} readout is the single call-progress indicator; drop the dialing state if it becomes unused
    - _Requirements: PR-D2_
  - [x] 18.6 Re-run suites + manual-QA recheck
    - Backend + frontend test/lint/typecheck green; go vet -tags docker compiles; fresh docker compose up and confirm cross-host: a call from another LAN computer rings the other home; a housemate cannot dial over an in-use line and sees the live Dialing state + disabled controls; Who's_On_The_Line shows only same-home members; the Dialing XXXXX indicator is gone; adding/editing/deleting a contact updates every present housemate phonebook live
    - _Requirements: PR-D1..PR-D5_

- [ ] 19. Part E revisions - call audio path and call state on refresh or dead clients (manual-QA feedback)
  - Implements requirements.md Part E (PR-E1..PR-E7) / design.md D-PR-E1..D-PR-E7. PR-E1 and PR-E2 are the audio blockers and land first.
  - [x] 19.1 LiveKit node IP so browsers can reach the media server (PR-E1 / D-PR-E1)
    - docker-compose.yml: run LiveKit with --node-ip from PARTYLINE_LAN_IP, defaulting to 127.0.0.1; leave the backend-to-LiveKit URL unchanged
    - README: document two-computer calling (set PARTYLINE_LAN_IP to the host LAN IP, rebuild, open the LAN URL, apply the Chrome flag) and how to confirm the advertised nodeIP in the LiveKit log
    - _Requirements: PR-E1_
  - [x] 19.2 Play subscribed remote audio and handle blocked autoplay (PR-E2 / D-PR-E2)
    - liveKitRoom.ts: pass the track to the audio sink and call track.attach / track.detach; detach everything on leave; keep the sink injectable for tests
    - Listen for AudioPlaybackStatusChanged and expose a blocked-audio state plus startAudio through usePresence; HomeScreen shows a Click to enable call audio button
    - Unit-test attach on subscribe, detach on unsubscribe and on leave, and the blocked-audio prompt calling startAudio
    - _Requirements: PR-E2_
  - [x] 19.3 Insecure-origin mic warning, Chrome flag docs, and visible audio errors (PR-E3, PR-E4 / D-PR-E3, D-PR-E4)
    - Pure micAvailability helper (secure context + mediaDevices check); HomeScreen warns when the mic is unavailable on this origin and points to the workaround
    - README: document chrome://flags/#unsafely-treat-insecure-origin-as-secure with the exact origin and relaunch step; HTTPS deferred
    - usePresence: stop swallowing room.join failures; expose an audio error (connect vs microphone) and show a short alert; a mic failure still leaves the participant connected to listen
    - Unit-test the helper, the warning, and both error kinds
    - _Requirements: PR-E3, PR-E4_
  - [x] 19.4 Admit the caller by the dialing member id (PR-E5 / D-PR-E5)
    - admitPickup: mint the caller token for the remembered dialing member and deliver JOIN_ROOM point-to-point to that member; keep the synthetic per-home identity only as a fallback
    - Update tests that expect the synthetic caller identity; add a test that a second connection in the caller home does not receive the caller JOIN_ROOM
    - _Requirements: PR-E5_
  - [x] 19.5 Disconnect hangs up on-the-line members immediately; state snapshot on connect (PR-E6 / D-PR-E6)
    - Add CallService.MemberDisconnected that runs the hangup path only for a member on the line (no-op for a present member of a ringing home)
    - Wire it as the presence hangup hook via late binding; make the presence reaper invoke the hook for reaped sessions too
    - Hub: after Join, send that connection the home current CALL_STATE and ON_THE_LINE before the read loop starts
    - Unit-test: refresh during Active ends the call on both homes; disconnect of a non-participant in a ringing home leaves the ring alone; a reaped session hangs up; a new connection receives the snapshot
    - _Requirements: PR-E6_
  - [x] 19.6 Call liveness sweep ends calls nobody is on (PR-E7 / D-PR-E7)
    - Add a non-Idle line listing to the line store (sqlc query, postgres implementation, fake)
    - Periodic SweepDeadCalls driven from main.go: Active or Dialing end with no live participant ends the call; Ringing judged by the caller end; Busy with no live member returns to Idle; covers lines stranded by a backend restart
    - Unit-test each state live versus dead with an injected clock
    - _Requirements: PR-E7_
  - [x] 19.7 Re-run suites + two-laptop audio QA
    - Backend + frontend test/lint/build green; go vet -tags docker compiles; rebuild the stack with PARTYLINE_LAN_IP set and confirm the LiveKit log advertises that IP
    - Manual (user, two laptops): a call between two homes has two-way audio; refreshing during a call returns both homes to Idle and dialing works again; closing a laptop mid-call ends the call within about the presence timeout
    - _Requirements: PR-E1..PR-E7_

- [ ] 20. Part F - production deployment on Render (12-factor, no hacks)
  - Implements requirements.md Part F (PR-F1..PR-F8) / design.md D-PR-F1..D-PR-F8. Order: configuration first, then the single image, then voicemail, then the Blueprint and docs.
  - [x] 20.1 All configuration from the environment (PR-F3, PR-F5 / D-PR-F3, D-PR-F5)
    - config.Load: PORT precedence; required variables with no code defaults (database URL, LiveKit URL, public URL, API key, API secret) and one startup error listing every missing name; new PARTYLINE_PUBLIC_URL with RENDER_EXTERNAL_URL fallback, PARTYLINE_COOKIE_SECURE, PARTYLINE_WS_ALLOW_PRIVATE_LAN, PARTYLINE_WEB_DIR; PARTYLINE_SEED_DEMO default off
    - Session cookie Secure from config; private-LAN origin allowance behind the flag; public URL host added to the allowed origins; presence timeout wired into the presence service
    - docker-compose.yml sets every local value explicitly
    - Table-test config loading, the cookie flag, and the origin flag on and off
    - _Requirements: PR-F3, PR-F5_
  - [x] 20.2 Browser learns the LiveKit URL from JOIN_ROOM (PR-F4 / D-PR-F4)
    - Add url to the JOIN_ROOM message from PARTYLINE_LIVEKIT_PUBLIC_URL injected at the composition root; frontend joins with that url
    - Remove liveKitServerUrl and the VITE_LIVEKIT_URL override; update tests on both sides
    - _Requirements: PR-F4_
  - [x] 20.3 One image: the backend serves the built frontend (PR-F2 / D-PR-F2)
    - Multi-stage root Dockerfile builds the frontend and the backend; PARTYLINE_WEB_DIR serves static files with SPA fallback; API, WebSocket, and health routes keep precedence
    - Remove the nginx frontend container and its files; compose runs the single app image on the existing local URL; keep the Vite dev proxy
    - Test static serving, SPA fallback, route precedence, and cache headers
    - _Requirements: PR-F2_
  - [x] 20.4 Voicemail recorded in the caller browser (PR-F6 / D-PR-F6)
    - Backend: on ring timeout mint a single-use, expiring voicemail token bound to callee, caller home, and caller member; send MACHINE_ANSWERED to the dialing member; token-authenticated greeting download and message upload endpoints with size, type, and length validation; one inbox message plus message-waiting on success; replay or expired tokens rejected with no write
    - Frontend: leaving-a-message panel with countdown; greeting or default prompt, beep, MediaRecorder capture; upload on hangup or max length; brief success or failure notice
    - Remove the egress path (StartEgress, StopEgress, PlayGreeting, EgressController, GreetingPlayer, capture bookkeeping) and its config; keep the liveness sweep correct without egress
    - Unit-test token lifecycle, both endpoints, the frontend flow, and the abandoned-recording case; update the integration suite so ring-out runs through the upload endpoint
    - _Requirements: PR-F6_
  - [x] 20.5 Local two-computer script (PR-F7 / D-PR-F7)
    - scripts/dev-up.sh detects the LAN IP, exports PARTYLINE_LAN_IP and PARTYLINE_LIVEKIT_PUBLIC_URL, starts compose with --build, and prints the URL and the Chrome flag reminder; plain docker compose up keeps working on one machine
    - _Requirements: PR-F7_
  - [x] 20.6 Render Blueprint and deployment docs (PR-F1, PR-F8 / D-PR-F1, D-PR-F8)
    - render.yaml with the paid Docker web service, Render Postgres, the persistent disk, health check, and all env vars with secrets entered in the dashboard; validate the file and note how
    - README: environment variable reference, local development, Deploy to Render with LiveKit Cloud, known limits; remove stale nginx, VITE_LIVEKIT_URL, and egress references
    - _Requirements: PR-F1, PR-F8_
  - [x] 20.7 Re-run suites, local verification, and first deploy
    - Backend and frontend test, lint, and build green; go vet -tags docker compiles; rebuild locally with scripts/dev-up.sh and confirm a two-laptop call and a voicemail end to end
    - Manual (user): deploy the Blueprint to Render with a LiveKit Cloud project, then confirm login, a two-home call with audio, and a voicemail on the onrender.com address
    - _Requirements: PR-F1..PR-F8_

- [ ] 21. Part G - UI/UX revamp, home creation form, call sounds, remove the test call
  - Implements requirements.md Part G (PR-G1..PR-G7) / design.md D-PR-G1..D-PR-G7. Order: removals and behavior fixes first, then the new creation flow, then the visual revamp.
  - [x] 21.1 Remove the star-55 test call everywhere (PR-G2 / D-PR-G2)
    - Delete the frontend test call button, echo loopback, dial target classifier, echo panel, styles, and tests
    - Delete the backend echo classification and routing, ErrEchoAgentDisabled, WithEchoAgent, the hub echo exception, PARTYLINE_ECHO_AGENT, and README mentions
    - _Requirements: PR-G2_
  - [x] 21.2 Dial pad fixes: Clear button, no instructions, mouse DTMF, lift to dial, hang up clears (PR-G3 / D-PR-G3)
    - Remove the instruction text; add Clear next to Call; keep keyboard Backspace and Delete
    - Reproduce the mouse DTMF bug with a failing test, then fix the real cause
    - Lifting the handset with a complete number on an Idle line places the call; hanging up always clears the readout
    - _Requirements: PR-G3_
  - [x] 21.3 Ringback tone and a realistic bell (PR-G4 / D-PR-G4)
    - Caller hears 440 plus 480 Hz ringback, 2s on and 4s off, while the callee rings; stops on answer, busy, machine answered, hangup, or unmount
    - Replace the ring sound with a synthesized electromechanical bell in the 2s on, 4s off cadence
    - Unit-test the cue specs and the ringback start and stop wiring
    - _Requirements: PR-G4_
  - [x] 21.4 Login screen and the create-home form (PR-G7 / D-PR-G7)
    - Backend: migration adding a nullable home name; POST /api/homes accepts an optional name and an optional 8-hex key, still generating a key when none is given; name returned for the session and carried on RING for caller ID
    - Frontend: login-only first screen; a create-home screen with an explanation, name, key with Generate and copy, a write-it-down notice, and the new home number on success; remove the in-home key banner
    - Test validation (name length, key format and normalization), auto-login, and the screens
    - _Requirements: PR-G7_
  - [x] 21.5 Western Electric 2554 phone (PR-G1 / D-PR-G1)
    - Restyle the handset and dial pad as a 2554 wall phone with CSS and inline SVG: keypad on the face, receiver on the side hook with a coiled cord, off-hook animation that respects reduced motion
    - Keep accessible names and keyboard operation; update markup-specific tests only
    - _Requirements: PR-G1_
  - [x] 21.6 1960s-70s answering machine on the home screen (PR-G5 / D-PR-G5)
    - Render the inbox and greeting recorder as a retro tabletop machine: cassette window with reels, blinking message lamp, counter, chunky buttons
    - Keep play, delete, and record-greeting behavior and its tests
    - _Requirements: PR-G5_
  - [x] 21.7 Home screen structure (PR-G6 / D-PR-G6)
    - Header with home name and number, member name, and a properly placed Leave Home button; phone and answering machine as the main area; presence panels and phonebook as supporting panels; one status area
    - _Requirements: PR-G6_
  - [x] 21.8 Re-run suites and visual QA
    - Backend and frontend test, lint, and build green; go vet -tags docker compiles; integration suite passes against the rebuilt stack
    - Manual (user): review the new look, create a home with a custom and a generated key, call between two homes, hear ringback and the bell, leave and play a voicemail
    - _Requirements: PR-G1..PR-G7_

- [ ] 22. Part H - greeting always visible, presence strip, phone book, home settings, tabbed devices
  - Implements requirements.md Part H (PR-H1..PR-H5) / design.md D-PR-H1..D-PR-H5. Order: the greeting bug first, then the layout and restyle, then the settings feature.
  - [x] 22.1 Greeting load, play, and reset (PR-H1 / D-PR-H1)
    - Backend: GET and DELETE /api/homes/{home}/greeting, session-protected and home-matched, with service and store methods and tests (404 for default, Last-Modified, no-store, idempotent delete removes row and file)
    - Frontend: useGreeting hook; the machine always shows custom or default, recorded time or prompt text, Play (recording or spoken default prompt), Record, and Use default; reels spin while playing
    - Test the refresh case first with a failing test, then the hook, the section, and the API helpers
    - _Requirements: PR-H1_
  - [x] 22.2 Presence strip above the phone (PR-H2 / D-PR-H2)
    - PresenceStrip between the status area and the main area holding the Who's Home and Who's On The Line sections as chip rows; green dots, amber on-the-line lamp, (you) marker, short empty states
    - Remove both sections from the bottom grid; keep headings, roles, and live updates; update placement-specific tests
    - _Requirements: PR-H2_
  - [x] 22.3 Old-school phone book (PR-H3 / D-PR-H3)
    - Spiral-bound address book styling with lined pages and A-Z thumb tabs; contacts sorted and grouped by letter; tabs jump to a group and empty letters are disabled
    - Keep add, edit, delete, dial, validation, and live refresh; update markup-specific tests and add tests for sorting, grouping, and tabs
    - _Requirements: PR-H3_
  - [x] 22.4 Home settings: rename and rekey (PR-H4 / D-PR-H4)
    - Backend: PATCH /api/homes/{home} for the name; POST /api/homes/{home}/rekey verifying the current key with the login limiter; store updates for name and key hash; revoke the other auth sessions in the same transaction; record the session behind each WebSocket; HOME_UPDATED and SESSION_REVOKED messages
    - Frontend: Configure home button in the header; HomeSettings view with the name form and the rekey form (shared key field with Generate and copy, write-it-down notice, confirm step); header updates on HOME_UPDATED; SESSION_REVOKED returns to login with a notice
    - Test validation, wrong key, throttling, session revocation keeping the caller, the hub messages, and the screens
    - _Requirements: PR-H4_
  - [x] 22.5 Tabbed device layout (PR-H5 / D-PR-H5)
    - Wide screens: phone fixed on the left, answering machine and phone book behind folder tabs on the right; narrow screens: bottom tab bar with Phone, Messages, Phone book
    - Unplayed-count badge on the machine tab; initial tab from unplayed messages or the remembered choice; ring and phone-book dial switch to Phone on narrow screens
    - Header, status area, and presence strip stay above the tabs; hidden devices stay mounted; WAI-ARIA tabs with arrow keys
    - Test layout selection, tab switching and keyboard, the badge, the remembered choice, the auto-switch, and that hidden devices keep their state
    - _Requirements: PR-H5_
  - [x] 22.6 Re-run suites and visual QA
    - Backend and frontend test, lint, and build green; go vet -tags docker compiles; integration suite passes against the rebuilt stack
    - Manual (user): refresh keeps the greeting; play the default and a custom greeting; check the presence strip and the phone book; rename the home and see it on a second browser; rekey and confirm the second browser is logged out; switch tabs on a wide and a narrow window and take a call from each
    - _Requirements: PR-H1..PR-H5_

- [x] 23. Release prep for the public GitHub repo
  - Prepares the first commit to github.com/odannyc/partyline: docs match the shipped app, junk can never be committed, and the Go module path matches the repo.
  - [x] 23.1 README, gitignore, and module path
    - Rename the Go module from github.com/odannyc/party-line to github.com/odannyc/partyline across go.mod, imports, sqlc.yaml, Dockerfile, Makefile, and docs; go build, go test, go vet -tags docker, and gofmt stay green
    - Add a root .gitignore for local junk (.DS_Store, .env and .env.*, bin, coverage, logs, editor folders) that does not ignore .kiro
    - Update README for Parts G and H: login and create-home flow with the key shown only at creation, the Western Electric style wall phone, ringback and bell, answering machine with greeting review, address-book phone book, presence strip, device tabs, and Configure home; fix the stale key and phonebook wording and the feature flow
    - _Requirements: PR-F8, PR-G1..PR-G7, PR-H1..PR-H5_
  - [x] 23.2 Short README, details moved to docs
    - README keeps only what the project is, a short feature list, quick start with demo homes, links to the docs, the .kiro note, and the license; plain wording with no pitch
    - Move the details into docs/features.md, docs/development.md (local, two computers, hot reload, make targets, environment variables, tests), docs/deployment.md (Render, known limits), and docs/architecture.md, keeping their content accurate
    - Update every pointer to moved README sections (the mic warning text in HomeScreen and its tests, docker-compose and render.yaml comments, config comments, dev-up.sh output) and check all relative links
    - _Requirements: PR-F8_

- [x] 24. Property-based tests for the design correctness properties
  - Uses pgregory.net/rapid in the Go test suite; each test names the design property and requirements it checks; tests only, no behavior changes unless a property finds a real bug
  - [x] 24.1 Property-based tests with rapid
    - House key: normalizing is idempotent; a key is valid exactly when its normalized form is 8 hex characters; generated keys are always valid; Go normalization agrees with the frontend rules (Property 3 support, PR-3, PR-G7)
    - Home number and names: generated home numbers are always 5 digits and at least 10000; home and member name normalization is idempotent and validity matches the documented length bounds (Property 4 as revised by PR-2, PR-7, PR-G7)
    - Call service state machine with rapid: random sequences of dial, pickup, hangup, and disconnect across a few homes and members keep at most one active call per home line, and a present member picking up an Active line joins it instead of getting Busy (Properties 1 and 2)
    - Auth sessions: random issue, resolve, and revoke sequences; a revoked token never resolves, revoking one session leaves the others resolvable, and a resolved session returns the home that logged in (Property 8)
    - _Requirements: 1.1, 2.2, 10.1, 11.1, 11.5, 18.6, 18.9, PR-2, PR-3, PR-7, PR-G7_

- [x] 25. Audit fixes before the public deploy
  - Two security fixes from the codebase audit; tests first, no unrelated changes
  - [x] 25.1 Member identity requires a session for the same home
    - POST /api/members goes behind withAuth and uses the session home; a different home in the body is 403; without a cookie it is 401 and no member is written
    - The presence query only lists members of the session home, and a WebSocket member id from another home is refused
    - Test the 401 and 403 cases, that no home-existence signal leaks, and the cross-home member case
    - _Requirements: 4.1, 5.1, 18.5, PR-4_
  - [x] 25.2 Rate limit keyed by the real client IP
    - Client IP comes from a header named by PARTYLINE_CLIENT_IP_HEADER (Render sets True-Client-IP), using the first valid IP in it; otherwise the connection IP without the port
    - The limiter drops elapsed windows so memory stays bounded; create home is also limited, with its own budget
    - Render Blueprint, compose, and the environment variable docs set or describe the new variable; the integration suite keeps passing
    - Test spoofed headers, port changes, pruning, and create-home throttling
    - _Requirements: PR-5, PR-F3_

- [x] 26. Stale on-the-line roster after hangup (production QA)
  - When the last member on one side hangs up a connected call, that home keeps showing itself on Who's On The Line until a refresh
  - [x] 26.1 Rebroadcast the hanging-up home's roster on teardown
    - Write a failing test first: a connected call, the caller hangs up, and the caller home must receive an empty ON_THE_LINE; same for the answerer side
    - In endConnectedCall, clear the hanging-up home's participant set and broadcast its roster, as is already done for the peer; the liveness sweep shares the path
    - _Requirements: 10.5, 10.6, PR-D3_
