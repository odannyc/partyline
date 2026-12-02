# Requirements Document

## Introduction

**Party Line** resurrects the household landline for **Kiroween 2026 (Resurrection)**. Where a cell phone reaches a *person*, Party Line revives reaching a *place*: a call rings a whole house, any present member can pick up, multiple housemates can share one call at once (a party line), there is a hard busy signal because each house has a single shared line, and a household answering machine greets callers and records messages when nobody answers.

A home is created as a self-contained identity — a single 5-digit number that is simultaneously the home's address, its phone number, and its login — secured by one shared, auto-generated house key rather than per-person passwords. Members enter with the shared key, identify themselves by name, and their presence is driven purely by having a live browser session. Real audio flows through a per-home LiveKit room (a call *is* a room), with server-mixed audio and server-side egress recording for the answering machine.

The system is built as a Go (DDD) backend, a React/TypeScript frontend, Postgres accessed through sqlc (swappable to SQLite via config), and LiveKit, all orchestrated under `docker compose up` with local Docker volumes for greetings and recorded messages. These requirements are derived from the locked design document and preserve its correctness properties so the full experience can be demonstrated end-to-end.

## Glossary

- **Home**: A virtual household — the place that a call reaches. Owns one line, one phonebook, one answering machine, and a roster of members.
- **Home Number**: A 5-digit integer (≥ 10000) that uniquely identifies a Home and serves simultaneously as its address, its phone number, and its login identifier.
- **House Key**: The single shared secret for a Home, an auto-generated 8-digit integer whose grouped display (e.g. `8291-5416`) is a frontend-only concern and is not part of the stored value. Shown exactly once at Home creation and stored only as a cryptographic hash.
- **Member**: A person present in a Home, identified by a freeform name scoped to that Home. Members do not have individual passwords.
- **Presence**: The state of being in a Home, defined solely by having at least one live browser/WebSocket session with a recent heartbeat.
- **Session**: An authenticated association between a browser and a Home, established at login and persisted across page reloads until it expires or is revoked via Leave Home. Authentication is scoped to the Home (the House Key is the only secret; a Member name never authenticates), but a Session ALSO carries the Member's freeform name as remembered, non-authenticating convenience data so a reload restores both the Home and the name. Each browser that logs in gets its own independent Session, so two people logged into the same Home hold two separate Sessions and one logging out never affects the other. Distinct from a Presence connection: one Session may span many WebSocket connections over its lifetime.
- **Session_Token**: The opaque, cryptographically random secret that identifies a Session, delivered to the browser as an httpOnly cookie and stored server-side only as a cryptographic hash. Carries no claims; the server resolves it against the store.
- **Who's_Home**: The live list of currently present Members of a Home, visible to all present Members.
- **Line**: The single shared telephony channel of a Home, modeled as a five-state machine (Idle, Ringing, Dialing, Active, Busy). Exactly one Line per Home.
- **Call**: A single conversation that owns a Home's Line and maps 1:1 to one LiveKit room.
- **Party_Line**: A single Active Call shared by multiple present Members at once; Members join by picking up and drop by hanging up, freely, mid-call.
- **Who's_On_The_Line**: The live list of Members currently participating in the Active Call, distinct from Who's_Home.
- **Busy**: The condition in which a Home's Line is already owned by a different Call, causing a separate inbound or outbound attempt to be rejected with a busy tone.
- **Answering_Machine**: The per-Home subsystem that plays an outgoing Greeting and records caller Messages when a Call rings out with no present answerer.
- **Greeting**: The single outgoing recorded message of a Home's Answering_Machine, recorded in-app and replacing any previous Greeting.
- **Message**: A recorded caller audio clip stored in a Home's inbox, captured via LiveKit egress; an unplayed Message sets the message-waiting indicator.
- **Egress**: LiveKit server-side recording that captures a caller's audio track into a stored Message file.
- **Phonebook**: A Home's private set of saved contacts mapping a name to a 5-digit Home Number; per-Home, not a global directory.
- **HomeService / CallService / PresenceService / MachineService**: Application services that orchestrate home registry and identity, the Line state machine, presence, and the Answering_Machine respectively.
- **LiveKitService**: Infrastructure adapter that creates rooms, mints participant tokens, and controls egress.

## Requirements

### Requirement 1: Home Registry and Identity

**User Story:** As a new user, I want to create a home that has a single 5-digit number serving as its address, phone number, and login, so that I can reach and be reached as a place rather than a person.

#### Acceptance Criteria

1. WHEN a user requests creation of a new Home, THE HomeService SHALL allocate a 5-digit Home Number that is greater than or equal to 10000 via a database identity (auto-increment) mechanism starting at 10000.
2. WHEN a user requests creation of a new Home, THE HomeService SHALL allocate a Home Number strictly greater than every previously allocated Home Number.
3. WHEN two Home creation requests are processed concurrently, THE HomeService SHALL allocate a distinct Home Number to each request such that no two Homes share a Home Number.
4. THE HomeService SHALL use the allocated Home Number as the Home's address, phone number, and login identifier.
5. WHEN a Home is created, THE HomeService SHALL persist the Home Number so that the Home can be addressed by that number for login, dialing, and phonebook entries.

### Requirement 2: House Key Generation and Confidentiality

**User Story:** As a home creator, I want an auto-generated shared house key that is shown only once and never stored in plaintext, so that the household has a single secure secret without per-person passwords.

#### Acceptance Criteria

1. WHEN a Home is created, THE HomeService SHALL generate an 8-digit integer House Key (in the range 10000000 to 99999999) in the application (Go) layer.
2. WHEN a Home is created, THE HomeService SHALL return the plaintext House Key to the creator exactly once.
3. WHEN a Home is created, THE HomeService SHALL persist only a bcrypt or argon2 hash of the House Key.
4. THE HomeService SHALL NOT persist or log the plaintext House Key at any point after creation.
5. WHERE a House Key is generated, THE HomeService SHALL present the plaintext House Key to the creator with guidance to record it, because it will not be shown again.

### Requirement 3: Authentication and Rate Limiting

**User Story:** As a household member, I want to log in to a home using its number and the shared house key, so that only people who know the key can enter the home.

#### Acceptance Criteria

1. WHEN a login request provides a Home Number and a House Key, THE HomeService SHALL grant a Session only if the provided House Key verifies against the stored hash for that Home.
2. IF a login request provides a Home Number that does not map to an existing Home, THEN THE HomeService SHALL reject the request with a "number not in service" error.
3. IF a login request provides a House Key that does not verify against the stored hash, THEN THE HomeService SHALL reject the request with an invalid house key error.
4. WHILE the per-Home login attempt budget for a Home is exceeded, THE HomeService SHALL reject further login attempts for that Home with a throttling error before performing key verification.
5. WHEN the per-Home rate-limit window elapses, THE HomeService SHALL permit login attempts for that Home again.

### Requirement 4: Member Identity

**User Story:** As a member entering a home, I want to identify myself by name, so that other members can see who is present without needing an individual password.

#### Acceptance Criteria

1. WHEN a member enters a Home with the shared House Key and provides a non-empty name, THE HomeService SHALL establish a Member identity scoped to that Home.
2. WHERE a name matches a previously used name within the same Home, THE HomeService SHALL treat the pair of Home Number and name as a returning Member identity.
3. WHERE a name has not been used before within the same Home, THE HomeService SHALL accept the name as a freeform new Member identity.
4. THE HomeService SHALL NOT require an individual per-Member password for identification.
5. IF a member provides an empty name, THEN THE HomeService SHALL reject the identification and SHALL request a non-empty name.

### Requirement 5: Automatic Presence

**User Story:** As a household member, I want my presence to reflect whether my browser session is live, so that everyone in the home sees an accurate, live "who's home" list.

#### Acceptance Criteria

1. WHEN a Member opens a live WebSocket session for a Home, THE PresenceService SHALL mark that Member as present in that Home.
2. THE PresenceService SHALL treat a Member as present if and only if that Member has at least one live connection with a recent heartbeat.
3. WHEN a Member's session disconnects or its heartbeat times out, THE PresenceService SHALL mark that Member as not present in that Home.
4. WHEN the set of present Members of a Home changes, THE PresenceService SHALL broadcast the updated Who's_Home list to all present Members of that Home.
5. WHEN a Member who is on the Line disconnects, THE PresenceService SHALL treat the disconnect as a hangup for that Member on the Line.

### Requirement 6: Phonebook

**User Story:** As a household member, I want a shared per-home phonebook of saved contacts, so that anyone present can look up and dial saved numbers without a global directory.

#### Acceptance Criteria

1. WHEN a present Member saves a contact with a name and a 5-digit Home Number, THE HomeService SHALL store the contact in the owning Home's Phonebook.
2. WHILE a Member is present in a Home, THE HomeService SHALL allow that Member to view the Home's Phonebook contacts.
3. WHILE a Member is present in a Home, THE HomeService SHALL allow that Member to edit the Home's Phonebook contacts.
4. WHEN a present Member selects a Phonebook contact to dial, THE CallService SHALL initiate a dial to that contact's Home Number.
5. THE HomeService SHALL scope each Phonebook to its owning Home and SHALL NOT expose Phonebook contacts as a global directory.
6. IF a Phonebook contact is saved with a number that is not a valid 5-digit Home Number, THEN THE HomeService SHALL reject the contact.

### Requirement 7: Retro Phone UI and Sounds

**User Story:** As a user, I want a skeuomorphic retro phone with authentic sounds, so that the experience faithfully evokes the landline era.

#### Acceptance Criteria

1. THE Retro_Handset_UI SHALL present a skeuomorphic handset with a dial pad for entering Home Numbers.
2. WHEN an incoming Call rings a present Member's browser, THE Retro_Handset_UI SHALL play a mechanical bell sound.
3. WHEN a Member picks up a Call, THE Retro_Handset_UI SHALL play a prerecorded handset-lift pickup sound.
4. WHEN a Member hangs up a Call, THE Retro_Handset_UI SHALL play a prerecorded receiver-down hangup sound.
5. THE Retro_Handset_UI SHALL display the Who's_Home list and the Who's_On_The_Line list as distinct panels.

### Requirement 8: Incoming Call Ringing

**User Story:** As a household member, I want a call to a home to ring every present member's browser, so that anyone who is home can answer.

#### Acceptance Criteria

1. WHEN a Call is dialed to a Home with a free Line, THE CallService SHALL transition that Home's Line to Ringing.
2. WHEN a Home's Line transitions to Ringing, THE CallService SHALL ring every present Member of that Home.
3. WHILE a Home's Line is Ringing, THE CallService SHALL allow any present Member of that Home to pick up the Call.
4. WHEN a Member of a Ringing Home picks up the Call, THE CallService SHALL transition that Home's Line to Active.

### Requirement 9: Real Audio Over a Shared Room

**User Story:** As a caller and an answerer, I want to hear each other through real audio when a call connects, so that a conversation actually takes place.

#### Acceptance Criteria

1. THE CallService SHALL map each Home's Call to exactly one LiveKit room.
2. WHEN a Ringing Call is picked up, THE CallService SHALL admit both the answering Member and the remote caller to the Home's LiveKit room.
3. WHEN a participant is admitted to a Call, THE LiveKitService SHALL mint a participant access token scoped to that Home's room.
4. WHILE a Call is Active, THE LiveKitService SHALL provide server-mixed audio to all participants of the Call.
5. IF a LiveKit room creation, token mint, or audio operation fails, THEN THE CallService SHALL revert the affected Line to Idle and SHALL surface a non-fatal error.

### Requirement 10: Party Line

**User Story:** As a household member, I want multiple present members to share one call at the same time, so that the household can talk together on a party line.

#### Acceptance Criteria

1. WHILE a Home's Line is Active, THE CallService SHALL allow any present Member of that Home to join the existing Call by picking up.
2. WHEN a present Member joins an Active Call, THE CallService SHALL admit that Member to the existing LiveKit room without transitioning the Line out of Active.
3. WHILE a Call is Active with multiple participants, THE CallService SHALL deliver every participant's audio to the caller.
4. WHEN a Member on an Active Call hangs up while other participants remain, THE CallService SHALL remove only that Member and SHALL keep the Call Active for the remaining participants.
5. WHEN the set of participants on an Active Call changes, THE CallService SHALL broadcast the updated Who's_On_The_Line list to the Call's participants.
6. THE Retro_Handset_UI SHALL present the Who's_On_The_Line indicator as distinct from the Who's_Home indicator.

### Requirement 11: Single Line and Busy Signal

**User Story:** As a user, I want each house to have one shared line with a real busy signal, so that a house can only hold one conversation at a time while housemates can still join that conversation.

#### Acceptance Criteria

1. THE CallService SHALL maintain exactly one Line per Home.
2. THE CallService SHALL allow at most one distinct active Call to own a Home's Line at a time.
3. IF a different Call attempts to reach a Home whose Line is already owned by another Call, THEN THE CallService SHALL classify the attempt as Busy and SHALL return a busy tone and busy UI.
4. WHILE a Home's Line is owned by an Active Call, THE CallService SHALL leave that Call undisturbed when a different Call is rejected as Busy.
5. WHEN a present Member of a Home whose Line is Active picks up, THE CallService SHALL admit that Member to the existing Call and SHALL NOT classify the pickup as Busy.
6. WHEN a caller who received a Busy result hangs up, THE CallService SHALL transition the caller's Line from Busy to Idle.

### Requirement 12: Call Edge Cases

**User Story:** As a user, I want sensible handling of invalid or abandoned dials, so that the system behaves predictably in error situations.

#### Acceptance Criteria

1. IF a Member dials their own Home Number, THEN THE CallService SHALL reject the dial and SHALL keep the Line Idle.
2. IF a Member dials a number that does not map to an existing Home, THEN THE CallService SHALL return a "number not in service" result and SHALL keep the Line Idle.
3. WHEN a caller hangs up while the callee Home's Line is Ringing, THE CallService SHALL cancel the ring timer, SHALL stop the mechanical bell on all callee browsers, and SHALL release the unused room.
4. WHEN a caller hangs up during ring, THE CallService SHALL transition the callee's Line from Ringing to Idle and the caller's Line from Dialing to Idle.

### Requirement 13: Answering Machine Greeting

**User Story:** As a household member, I want to record one outgoing greeting for the home, so that callers hear our household message when no one answers.

#### Acceptance Criteria

1. WHEN a present Member records a Greeting in-app, THE MachineService SHALL allow the Member to preview the recording before saving.
2. WHEN a present Member saves a recorded Greeting, THE MachineService SHALL store the Greeting audio on the storage volume and SHALL retain exactly one active Greeting per Home.
3. WHEN a new Greeting is saved for a Home that already has a Greeting, THE MachineService SHALL replace the previous Greeting.
4. IF an uploaded Greeting audio fails type or size validation, THEN THE MachineService SHALL reject the upload.

### Requirement 14: Answering Machine Message Capture

**User Story:** As a caller, I want to leave a recorded message when no one answers, so that the household receives my message in its inbox.

#### Acceptance Criteria

1. WHEN a Home's Line is Ringing and the ring timer times out with no present Member having answered, THE CallService SHALL route the Call to the MachineService.
2. WHEN a Call is routed to the MachineService, THE MachineService SHALL play the Home's Greeting followed by a beep to the caller.
3. WHEN a Call is routed to the MachineService, THE MachineService SHALL start LiveKit egress to record the caller's audio.
4. WHEN a caller hangs up after being routed to the MachineService, THE MachineService SHALL stop egress and SHALL write exactly one Message into the Home's inbox.
5. WHEN a Message is written to a Home's inbox, THE MachineService SHALL set the message-waiting indicator for that Home.
6. IF a Home's Line is Busy, THEN THE MachineService SHALL NOT engage the Answering_Machine and SHALL NOT play the Greeting.

### Requirement 15: Answering Machine Inbox

**User Story:** As a household member, I want to see, play, and delete recorded messages, so that any present member can manage the household inbox.

#### Acceptance Criteria

1. WHILE a Member is present in a Home, THE MachineService SHALL allow that Member to list the Home's Messages.
2. WHILE a Member is present in a Home, THE MachineService SHALL allow that Member to play any of the Home's Messages.
3. WHILE a Member is present in a Home, THE MachineService SHALL allow that Member to delete any of the Home's Messages.
4. WHILE a Home has at least one unplayed Message, THE MachineService SHALL keep the message-waiting indicator set for that Home.
5. WHEN a Home has no unplayed Messages remaining, THE MachineService SHALL clear the message-waiting indicator for that Home.

### Requirement 16: Deployment and Submission Hygiene

**User Story:** As a developer and judge, I want the whole system to run under one command with clean open-source submission artifacts, so that the demo is reproducible and submission-ready.

#### Acceptance Criteria

1. WHEN a user runs `docker compose up`, THE System SHALL start the Go backend, the React/TypeScript frontend, Postgres, and LiveKit together.
2. THE System SHALL access Postgres through sqlc-generated queries behind a store interface that supports swapping Postgres for SQLite via configuration.
3. THE System SHALL persist Greetings and recorded Messages on a local Docker storage volume.
4. THE System SHALL include an open-source LICENSE file and a README in the repository.
5. THE System SHALL keep the `/.kiro` directory committed and SHALL NOT gitignore it.
6. WHEN the System starts under `docker compose up`, THE System SHALL seed demo Homes so the full flow can be demonstrated end-to-end.

### Requirement 17: Out-of-Scope Stretch Goals

**User Story:** As a project maintainer, I want stretch goals recorded as future scope, so that MVP acceptance is not blocked by deferred features.

#### Acceptance Criteria

1. THE System SHALL treat PSTN connectivity via a LiveKit SIP trunk as future scope outside the MVP acceptance criteria.
2. THE System SHALL treat a phone theme selector (swappable skins and sound sets) as future scope outside the MVP acceptance criteria.
3. THE System SHALL treat epitaph messages, a hidden operator, and a wrong-number easter egg as future scope outside the MVP acceptance criteria.
4. THE System SHALL treat multiple phones per Home with per-room extensions as future scope outside the MVP acceptance criteria.

### Requirement 18: Session Persistence and Logout

**User Story:** As a household member, I want my login to a home to persist when I reload or reopen the browser, and I want a "Leave Home" button to log out, so that I am not forced to re-enter the house key on every refresh and can explicitly end my session when I am done.

#### Acceptance Criteria

1. WHEN a login succeeds for a Home, THE AuthService SHALL issue a Session bound to that Home, SHALL record the Member name associated with that Session when one is provided (the name is remembered, non-authenticating convenience data), and SHALL deliver the Session token to the browser as an httpOnly cookie.
2. WHEN a login succeeds for a Home, THE AuthService SHALL mint a cryptographically random opaque Session token, SHALL persist only a cryptographic hash of the token with an absolute expiry, and SHALL NOT persist or log the plaintext token.
3. WHEN a browser presents a valid, unexpired, unrevoked Session cookie, THE System SHALL resolve it to the authenticated Home together with the Member name remembered on that Session (if any), and SHALL treat the browser as logged in to that Home without requiring the House Key again.
4. WHEN a browser with a valid Session reloads or reopens the application, THE Retro_Handset_UI SHALL restore the logged-in Home AND the remembered Member name without prompting for the Home Number, the House Key, or the name.
5. IF a request or WebSocket upgrade presents no Session cookie or a Session token that does not resolve to a stored, unexpired, unrevoked Session, THEN THE System SHALL treat the request as unauthenticated and SHALL reject access to protected Home operations.
6. WHEN a Member selects "Leave Home", THE AuthService SHALL revoke ONLY the presenting browser's Session server-side such that its Session token can no longer be resolved, SHALL leave every other Session of the same Home untouched, and THE System SHALL clear that browser's Session cookie.
7. WHEN a Member selects "Leave Home", THE Retro_Handset_UI SHALL return to the create/login screen and SHALL clear the locally held member identity for that browser's session only.
8. THE AuthService SHALL scope a Session's AUTHENTICATION to a Home rather than to an individual Member, consistent with the shared House Key model in which Member identity is freeform and non-authenticating; a Member name stored on a Session is remembered convenience data only and SHALL NOT grant or widen access.
9. WHEN two or more browsers are logged into the same Home, THE AuthService SHALL maintain an independent Session per browser, so that revoking or expiring one Session SHALL NOT affect the others and each browser's presence SHALL be governed solely by its own live connection.
10. WHEN a Member updates the name associated with their browser's Session, THE AuthService SHALL update the remembered name on that Session only, without re-authenticating and without affecting any other Session.

## Pending Revisions — Part A manual-QA feedback (not yet implemented)

These revisions were agreed during manual QA of the create/login/identity flow. They are recorded here to be implemented in a follow-up task; the criteria above describe the CURRENTLY BUILT behavior, and each item below states the NEW target behavior that supersedes the referenced criterion.

### PR-1: Create-home auto-login, key shown inside the home (supersedes Req 1 flow + Req 2.5)
- WHEN a user creates a new Home, THE System SHALL automatically establish an authenticated Session for that Home (issue the Session cookie on the create response), so the creator is logged in without a separate login step.
- WHEN a Home is created, THE Retro_Handset_UI SHALL land the creator inside the logged-in Home and SHALL display the one-time House Key there (still shown exactly once, with "write this down" guidance), rather than on a pre-login screen.

### PR-2: Random, non-guessable Home Number (supersedes Req 1.1, 1.2, and the identity/auto-increment design)
- WHEN a user requests creation of a new Home, THE HomeService SHALL allocate a Home Number as a RANDOM 5-digit integer in the range 10000..99999 (generated in the application layer), NOT via a database auto-increment/identity sequence, so Home Numbers are not guessable or enumerable.
- WHEN a generated Home Number collides with an existing Home, THE HomeService SHALL regenerate until it allocates a unique number (enforced by a uniqueness constraint), such that no two Homes share a Home Number.
- The previous "strictly greater than every previously allocated number / monotonic" guarantee (old Req 1.2) is REMOVED: random allocation makes monotonicity neither required nor desirable.

### PR-3: Alphanumeric House Key `XXXX-XXXX` (supersedes Req 2.1, 2.3 and the HouseKey type/model)
- WHEN a Home is created, THE HomeService SHALL generate a House Key of 8 alphanumeric characters (e.g. uppercase hex-style `13A4B82F`, displayed grouped as `13A4-B82F`), using a cryptographically appropriate generator, REPLACING the 8-digit integer key — for a larger keyspace and better security.
- THE House Key SHALL be stored and compared as its canonical string form (hashed with bcrypt/argon2 as today); any grouping/hyphenation is a frontend display concern only.
- The login request and all APIs SHALL carry the key as this alphanumeric string rather than an integer.

### PR-4: Do not reveal Home existence on login (supersedes Req 3.2)
- IF a login request provides a Home Number that does not map to an existing Home, THEN THE HomeService SHALL reject the request with the SAME invalid-key error it returns for a wrong key (no distinct "number not in service" on the LOGIN path), so an attacker cannot enumerate which Home Numbers exist.
- Note: the "number not in service" tone/message still applies on the DIAL path (Req 12.2) where revealing an unknown number is expected telephony behavior; this change is scoped to LOGIN only.

### PR-5: Rate limiting by client IP (supersedes Req 3.4, 3.5)
- WHILE the login attempt budget for a given CLIENT IP ADDRESS is exceeded, THE HomeService SHALL reject further login attempts from that IP with a throttling error BEFORE performing key verification. (Changed from per-Home to per-IP scope.)
- WHEN the per-IP rate-limit window elapses, THE HomeService SHALL permit login attempts from that IP again.
- The client IP SHALL be derived from the incoming request (honoring the proxy's X-Forwarded-For first hop as already plumbed in the login handler).

### PR-6: Remembered name survives logout and is reused on re-login (refines Req 4.2, Req 18.7)
- WHEN a Member logs out of a Home ("Leave Home"), THE System SHALL clear the ACTIVE session's identity but SHALL retain the remembered Member name for that Home so a later login pre-fills it — the remembered name is NOT deleted on logout.
- WHEN a Member logs back into a Home they have used before, THE Retro_Handset_UI SHALL pre-fill / reuse the name previously entered for that Home.
- This refines Req 18.7: logout clears the active session (and returns to the create/login screen) but MUST NOT erase the per-Home remembered-name cache that makes re-login frictionless.

### PR-7: Name validation — 1 to 100 characters, non-empty (refines Req 4.1, 4.5)
- WHEN a Member provides a name, THE HomeService SHALL accept it only if, after trimming, it is non-empty (minimum 1 character) and at most 100 characters.
- IF a name is empty (after trimming) or exceeds 100 characters, THEN THE HomeService SHALL reject the identification and SHALL request a valid name.

### PR-8: House Key placeholder copy (frontend)
- THE login House Key input placeholder SHALL read `1234-5678` today, and SHALL become an alphanumeric-shaped example (e.g. `13A4-B82F`) once PR-3 lands, matching the new key format.

## Pending Revisions — Part B manual-QA feedback (calling bug + dialing UX, not yet implemented)

These were found during manual QA of calling/audio. PR-B1 is a BUG FIX (calling is currently broken end-to-end); the rest are dialing/UX changes. Each supersedes or refines the referenced criteria.

### PR-B1 (BUG): WebSocket member identity must be the canonical member id, not the remembered name
- ROOT CAUSE: since the session now remembers the member's display name (Req 18.10 / PR-6), the WebSocket upgrade's `resolveWSMember` prefers that NAME as the member identity and passes it to PresenceService.Join → the Postgres session store parses the member identity as a UUID and FAILS, so the hub logs "join failed" and immediately closes the socket. With the socket dead, DIAL is never delivered, so dialing never rings the callee and no frames appear in the browser — calling is fully broken.
- WHEN a browser opens the signaling WebSocket, THE System SHALL identify the member by the canonical Member id (the UUID from the identify step) for the presence session, NOT by the freeform display name. The display name remains remembered convenience data for restore/UI only and SHALL NOT be used as the presence session key.
- THE WebSocket upgrade SHALL take the Member id from the client (the `?member=<id>` the frontend already sends) and use it for `PresenceService.Join`; a Join failure SHALL be surfaced in a way that does not silently kill signaling.
- This supersedes the task-9.2 `resolveWSMember` "prefer session remembered name" behavior for the PRESENCE identity. (Note: `WHOS_HOME`/`ON_THE_LINE` already project the member's display name from the store, so the roster still shows names.)

### PR-B2: Remove the "Sound" caption indicator
- THE Retro_Handset_UI SHALL NOT render the visible "Sound: …" caption strip. (The audio-cue text mirror added for Req 7.5 is removed per user feedback; the mechanical bell, busy-signal text, and call-state chip remain as the visible/accessible cues.)

### PR-B3: Microphone permission requested early; audio setup must actually work
- WHEN a member enters the home (the Retro_Handset_UI home screen mounts, i.e. the member is logged in and identified), THE System SHALL request microphone access up front so permission is granted and the mic is ready BEFORE any call connects. The prompt is tied to being in the home (a legitimate in-app context), not to a cold page load before login.
- IF the member denies or has not yet granted microphone access, THE System SHALL still function for signaling (dial/ring/presence) and SHALL surface audio only once permission is available; a denied mic SHALL NOT break the UI, and the member SHALL be able to grant it later (e.g. the call still connects, just without outgoing audio until granted).
- WHEN a call connects (the line becomes Active and the browser receives JOIN_ROOM), THE System SHALL publish the (already-permitted) local mic to the LiveKit room and SHALL subscribe to and play the other participants' audio, so a two-way call has real audio.
- THE audio path SHALL be verified end-to-end against the running stack (the mic prompt appears on entering the home, both ends hear each other once connected). Any wiring gap found during PR-B1's fix (so the call can actually reach Active) SHALL be corrected.

### PR-B4: Old-school dialing — lift first, dial, auto-timeout to place; `#` places the call; remove Call/Clear buttons (supersedes Req 7.1 dial-pad interaction)
- THE dial pad SHALL accept digits only while the receiver is OFF-HOOK (lifted). Dialing on-hook does nothing (as on a real phone).
- WHEN the member has entered at least a full Home Number and then pauses, THE System SHALL place the call automatically after a short inter-digit TIMEOUT (e.g. ~3 seconds after the last digit), emulating a landline.
- WHEN the member presses the pound key `#`, THE System SHALL place the call immediately (it acts as "send"/enter), without waiting for the timeout.
- THE dial pad SHALL NOT render "Call" or "Clear" buttons; placing the call is driven by the timeout or `#`, and digit correction is handled by Backspace (keyboard) / an on-pad affordance if needed — but NOT a labeled Clear/Call button.

### PR-B5: Remove the on-hook/off-hook text label (refines Req 7.1)
- THE Retro_Handset_UI SHALL NOT render the textual "On hook" / "Off hook" status line; the receiver artwork (lifted vs cradled) already conveys hook state. (Keep the control's accessible state, e.g. aria-pressed, for assistive tech.)

### PR-B6: DTMF tone on every dial-pad key press, sustained while held (refines Req 7.2)
- WHEN a member presses and HOLDS a dial-pad key, THE System SHALL play a continuous DTMF-style tone for that key (a steady tone at a per-key pitch) for as long as the key is held, and stop the tone when the key is released. Each key SHALL map to its own tone/pitch so the pad sounds like a real touch-tone phone.

## Pending Revisions — Part C manual-QA feedback (call teardown bug + dialing UX + echo test number, not yet implemented)

From a second round of calling QA. PR-C1 is a BUG FIX (hangup doesn't tear down the call); PR-C2..C5 are dialing/sound UX; PR-C6 is a new test affordance.

### PR-C1 (BUG): hanging up with no one else on your side must end the call for both homes (supersedes part of Req 10.4 behavior as applied to a 2-party call)
- GIVEN a connected call between Home A and Home B with exactly one participant on each side, WHEN the participant on Home A hangs up, THE CallService SHALL end the call: close the room and return BOTH Home A and Home B to Idle (not leave either Active). Hanging up is only a non-terminating "drop" when OTHER participants remain on the SAME home's line (a party line); with no one else on the hanging-up home's side, the call is over for both ends.
- Symptom today: after a 2-party call connects, hanging up on one home leaves the line "Active" on both homes. Root cause to investigate: the remote CALLER's home is not tracked in that home's on-the-line participant set (only the answering member is added on pickup), so the caller hanging up does not correctly drive the last-participant-out teardown; and/or the teardown path does not reliably return the PEER to Idle. The fix must make a hangup from EITHER end (caller or answerer), when that end has no other participant, tear the call down on both ends.
- Regression test REQUIRED: a 2-home connected call, caller hangs up → both Idle + room closed; and symmetrically answerer hangs up → both Idle + room closed. Party-line case preserved: with a 2nd member still on the answering home, one member dropping keeps the call Active for the rest.

### PR-C2: Allow dialing digits while ON-HOOK (supersedes PR-B4's lift-first-to-dial rule)
- THE dial pad SHALL accept digit entry whether the receiver is on-hook or off-hook. Reversing PR-B4's "digits only while off-hook": the member can key in a number first and then place the call. (Placing the call still lifts the receiver / goes off-hook as part of connecting.)

### PR-C3: Bring back the "Call" button (supersedes PR-B4's "remove Call button")
- THE dial pad SHALL render a "Call" button that places the call for the entered number. This reverses the PR-B4 removal of the Call button. The `#`-sends and inter-digit auto-dial behaviors MAY remain as additional ways to place the call, but an explicit "Call" button is required. (The "Clear" button is NOT required to come back; Backspace still erases.)

### PR-C4: Keep the dialed number visible after placing the call (refines the dial-pad display)
- WHEN the member places a call (via Call / `#` / timeout), THE dial pad display SHALL CONTINUE to show the dialed number rather than resetting to the empty "-----" placeholder. The number stays visible for the duration (so the member can see who they dialed); it clears on hangup / when the line returns to Idle, or when the member starts entering a new number.

### PR-C5 (BUG): the dial tone must be a CONTINUOUS tone, not a repeating "ding" (refines Req 7.1/7.2 dial tone)
- WHEN the receiver is off-hook with no number being placed, THE dial tone SHALL sound as a CONTINUOUS steady tone ("beeeeep"), not a decaying blip repeated once per second ("ding … ding … ding"). Root cause: the dial tone is currently played through the looped one-shot player (a ~1.1s tone with a decay envelope re-triggered every 1s), which produces audible gaps/dings. It SHALL instead use a sustained held-tone primitive (like the DTMF hold tone) so it is flat and gapless until stopped.

### PR-C6: Provide an echo/loopback test number so a single tester can verify call audio
- THE System SHALL provide a special test destination — dial `*55` — that connects the caller to an echo/loopback service: whatever the caller says is played back to them (so one person on one machine can confirm their mic is captured and audio is returned). This is a testing affordance for verifying the audio path without a second participant.
- It SHALL be clearly a test endpoint (not a real home), SHALL work without a second human, and SHALL be implementable within the LiveKit-based audio model (e.g. a server-side echo participant / loopback of the caller's own published track). If a true server-side echo is impractical in the local dev stack (no egress/agent worker), a DOCUMENTED fallback that still lets a tester confirm mic capture + playback is acceptable, but a real loopback is preferred.

## Pending Revisions — Part D manual-QA feedback (presence/line-state scoping, phonebook live updates, cross-host WebSocket)

From a presence/QA round. PR-D1..PR-D3 tighten shared-line + Who's_On_The_Line semantics and remove a confusing indicator; PR-D4 pushes phonebook changes live; PR-D5 is a cross-host WebSocket BUG FIX (calling from another computer on the LAN never opens the signaling socket).

### PR-D1: The line is shared per home — a housemate cannot start a competing outbound dial while the home's line is in use, and the WHOLE house sees the live line state
- GIVEN Home A's line is non-Idle (a member of Home A is Dialing out, Ringing, Active, or Busy), WHEN another member of Home A tries to place an outbound call, THE System SHALL NOT allow a competing outbound dial from that home. The shared line is driven by one member at a time. A housemate may still ANSWER/JOIN a ringing or active call on their own line via pickup (the party-line path, Req 11.5) — the restriction is only on starting a new OUTBOUND dial.
- THE dial controls (dial pad + "Call" button) SHALL be DISABLED for a housemate while the home's line is non-Idle, with a short, clearly-worded note (e.g. "Someone at home is on the line"). This is a per-home shared-line lock surfaced in the UI, not merely a backend rejection.
- THE line state SHALL be kept up to date for the ENTIRE house: when any member of Home A moves the line (e.g. Person A begins dialing out → Dialing), every present member of Home A SHALL see the same "Line" status (e.g. "Dialing") reflected in their UI. (The backend already broadcasts CALL_STATE to all of a home's members; this requirement makes the whole-house visibility explicit and MUST be verified — a housemate who does not see the live state is a bug.)
- Rationale: even before a call connects, an outbound dial is "ringing" activity on the shared line; a second person should not be able to dial over it, and should see that the line is in use.

### PR-D2: Remove the "Dialing XXXXX" status indicator
- THE "Dialing XXXXX…" indicator SHALL be removed. It currently persists even after the line connects and goes Active, which is confusing (it reads as "still dialing" during an active call). The live "Line" status (Idle/Dialing/Ringing/Active/Busy) already conveys call progress, so the separate dialing-target line is redundant and SHALL be dropped.

### PR-D3: "Who's on the line" SHALL show only members of the SAME home, and SHALL include the dialing member from the moment they dial
- THE Who's_On_The_Line roster shown to a home SHALL contain ONLY members of THAT home. It SHALL NOT show the peer home's participants. Root cause today: the broadcast fans the CHANGED home's roster to BOTH that home and its peer home (call_service broadcastOnTheLine sends the same member list to `*line.PeerHome`), so during a connected call each home sees the OTHER home's members. The fix MUST scope each home's Who's_On_The_Line to its own participant set.
- WHEN a member places an outbound call (enters Dialing), THAT member SHALL appear on their OWN home's Who's_On_The_Line roster immediately (from the moment they dial), with the home's Line state showing Dialing — i.e. dialing out is itself "being on the line". The callee home's members appear on the callee home's OWN roster only once they answer. (Each home still only ever sees its own members.)
- Regression tests REQUIRED: during a connected 2-home call, Home A's Who's_On_The_Line lists only Home A's members and Home B's lists only Home B's; and a dialing member shows on their own home's roster before the callee answers.

### PR-D4: Phonebook changes SHALL be pushed live to all present members of the owning home
- WHEN a contact is added, edited, or deleted for a home, THE System SHALL notify all present members of THAT home over the live presence WebSocket so their phonebook UI updates automatically without a manual refresh. The notification is a lightweight "phonebook changed" signal (no contact payload on the socket); each client re-fetches the home's contacts via the existing REST endpoint on receipt.
- THE notification SHALL be scoped strictly to the owning home — it SHALL NOT be delivered to any other home. (Phonebooks are per-home, Req 6.5.)

### PR-D5 (BUG): calling from another computer on the LAN (e.g. http://192.168.1.55:5173) must open the presence/signaling WebSocket
- GIVEN the stack is served via `docker compose up` on a host and a second computer on the same local network opens the app at the host's LAN address (e.g. `http://192.168.1.55:5173`), WHEN that browser opens the presence WebSocket, THE handshake SHALL succeed so calling works (a dial rings the other home). Today the REST API works cross-host but the WebSocket upgrade is rejected, the socket closes immediately, and the dev console shows "WebSocket is already in closing or closed state"; a call never rings the other home.
- Root cause: the WebSocket origin allowlist (config `AllowedWSOrigins`, passed to `websocket.Accept` as `OriginPatterns`) defaults to `localhost:5173` / `127.0.0.1:5173` only. A browser on another host sends `Origin: http://192.168.1.55:5173`, which is not allowed, so the upgrade is refused before any handler runs. REST has no origin check, which is why REST works cross-host but WS does not.
- THE default WS origin allowlist SHALL permit PRIVATE-LAN origins on the app ports out of the box — any RFC1918 private address (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`) plus loopback — so the app works from another computer on a home/office network with zero configuration, while still rejecting genuine public-internet origins (CSRF protection preserved). The allowlist SHALL remain overridable via `PARTYLINE_ALLOWED_WS_ORIGINS`, and the private-LAN default SHALL be documented. (Note: the `coder/websocket` `OriginPatterns` matcher uses `path.Match`, which cannot express numeric IP ranges, so private-LAN matching is implemented as an explicit origin check, not a glob.)
- THE presence WebSocket CLIENT SHALL be made state-aware and resilient: it SHALL NOT attempt to `send()` (heartbeat or intent) on a socket that is not OPEN (so a rejected/closing socket never throws the "already in closing or closed state" error), and it SHALL transparently RECONNECT with capped backoff if the socket drops or fails to open, so a transient failure or a slow remote handshake self-heals instead of leaving the member permanently disconnected until reload.

## Pending Revisions — Part E manual-QA feedback (no call audio between two laptops; call state after refresh / dead clients)

From a two-laptop audio QA round and a refresh-during-call QA round. PR-E1..PR-E5 fix the media path (signaling already works: both participants join the same LiveKit room); PR-E6..PR-E7 fix call state when a browser refreshes or a client dies.

### PR-E1 (BUG): LiveKit must advertise an address the browsers can reach
- WHEN the stack runs under `docker compose up`, THE LiveKit server SHALL advertise ICE candidates on an address reachable from the browsers (the host's loopback for single-machine use, or the host's LAN IP for multi-machine use), not the container's internal Docker address.
- Root cause: compose runs LiveKit with `--dev --bind 0.0.0.0` and no `--node-ip`, so LiveKit advertises its container IP (observed `"nodeIP": "172.19.0.2"`). No laptop can route to it, so ICE never connects and no media flows (logs show RTC sessions start and ICE gathering begins, but no connection and no published tracks).
- THE node IP SHALL be configurable via an environment variable (e.g. `PARTYLINE_LAN_IP`), defaulting to `127.0.0.1` so single-machine testing works with no configuration. Multi-machine use SHALL be documented (e.g. `PARTYLINE_LAN_IP=192.168.1.55 docker compose up`).

### PR-E2 (BUG): Subscribed remote audio must actually play
- WHEN a remote participant's audio track is subscribed, THE frontend SHALL attach that track's media to a playing audio element (the LiveKit SDK's `track.attach()`), and detach it on unsubscribe or leave.
- Root cause: the browser audio sink receives only the track id string, creates an empty hidden `<audio>` element, and never connects the track's media to it. livekit-client does not auto-play remote audio, so the call is silent even when media arrives.
- WHEN the browser blocks audio playback (autoplay policy), THE UI SHALL show a clear prompt (e.g. "Click to enable call audio") that resumes playback on a user gesture (`room.startAudio()`).

### PR-E3: Microphone on an insecure origin — documented workaround + in-app warning
- Browsers only expose the microphone (`navigator.mediaDevices`) on secure origins (HTTPS or `localhost`). A laptop opening the app at the host's LAN address over plain HTTP (e.g. `http://192.168.1.55:5173`) cannot capture the mic, so it cannot be heard.
- For now (HTTPS is deferred), THE README SHALL document the test workaround: on each non-host laptop, add the app origin (e.g. `http://192.168.1.55:5173`) to Chrome's `chrome://flags/#unsafely-treat-insecure-origin-as-secure` and relaunch Chrome.
- WHEN the page is not a secure context (or `navigator.mediaDevices` is unavailable), THE home screen SHALL show a visible warning that the microphone is unavailable on this origin and point to the workaround, instead of failing silently.

### PR-E4: Call audio failures must be visible
- WHEN joining the call's LiveKit room fails, or publishing the microphone fails, THE UI SHALL show a short, clear error (e.g. "Couldn't connect call audio" / "Couldn't use your microphone") rather than swallowing it. The call signaling state is unaffected; this is a user-visible notice so a silent call is never a mystery.

### PR-E5 (BUG): The caller's audio identity must be unique per member
- THE remote caller SHALL join the LiveKit room under an identity unique to the member who dialed, and the JOIN_ROOM for the caller SHALL be delivered only to that member's connection.
- Root cause: the caller is admitted under a shared per-home identity (`caller-<home>`) and the JOIN_ROOM is fanned to every connection of the caller's home. With two tabs/browsers open in the caller's home, both join with the same identity and LiveKit kicks one as a duplicate, so audio drops unpredictably. The dialing member is already known on the backend (remembered at Dial time), so the caller can be admitted by member id like any other participant.

### PR-E6: A browser refresh (or closed tab) during a call hangs that member up immediately; a reconnecting page sees the true call state
- WHEN a member's presence connection closes (refresh, closed tab, navigation) while that member is on the line, THE System SHALL immediately treat it as that member hanging up, with the same semantics as an explicit hangup: on a 2-party call both ends return to Idle and the room closes; on a party line with others remaining on that home's side, only that member drops.
- Root cause: presence `Leave` invokes a disconnect-is-a-hangup hook, but the composition root never wired it (it is nil), so a refresh leaves both lines Active, the member on the roster, and the room open. The refreshed page then shows Idle (its default) while the backend still holds the line, and every dial is silently rejected because the home's own line is in use (PR-D1 guard).
- THE disconnect hangup SHALL apply only to a member who is on the line (an Active participant, or the dialing caller). A member who is merely present in a home that is being rung SHALL NOT cancel the incoming call by disconnecting.
- WHEN the presence reaper drops a timed-out session (no heartbeat), THE same disconnect hangup SHALL apply (a reaped session is a disconnect).
- WHEN a presence connection opens, THE backend SHALL immediately send that connection the home's current CALL_STATE and Who's_On_The_Line roster, so a refreshed or reconnected page always reflects the backend's real state instead of assuming Idle.
- Note (accepted trade-off): a refresh ends the member's call; there is no rejoin grace period. A member with two tabs open who closes one is also hung up.

### PR-E7: Call liveness — end calls nobody is on anymore
- THE backend SHALL periodically check every non-Idle line and END any call (both ends to Idle, room closed, rings stopped) when the participants driving one end of it no longer have a live presence session — for example a laptop that died, lost network, or slept without a clean disconnect. Liveness is the existing presence heartbeat (client heartbeats every ~10s; a session times out after the presence timeout, ~30s); a call whose participants on either end have all timed out is over.
- The check SHALL cover each line state: an Active or Dialing end with no live participant → end the call; a Ringing callee whose caller end is no longer live → stop the ring and return to Idle; a Busy caller line whose home has no live member → return to Idle.
- THE check SHALL also recover lines left non-Idle with no tracked participants at all (e.g. after a backend restart, when in-memory call bookkeeping is lost but the durable line row still says Active), returning them to Idle once no live session supports them.

## Pending Revisions — Part F: production deployment on Render (12-factor, no hacks)

Decisions: the app (Go backend + built frontend) and Postgres run on Render, with greetings and voicemail stored on a Render persistent disk. Call media runs on LiveKit Cloud in production (Render cannot carry WebRTC media: one HTTP port per service, no inbound UDP) and on a local LiveKit container in development. There is no custom domain yet; production uses the default `*.onrender.com` address. Voicemail is recorded in the caller's browser and uploaded (option A), replacing server-side egress. Every environment difference is configuration in environment variables; the same code and the same build artifact run everywhere (12-factor).

### PR-F1: Deploy to Render from a Blueprint
- THE repository SHALL include a Render Blueprint (`render.yaml`) that defines: one Docker web service on a paid plan (persistent disks and always-on WebSockets need a paid instance), a Render Postgres database wired to the service via its connection string, a persistent disk mounted for app storage, a health check on `/healthz`, and every environment variable the service needs, with secrets (LiveKit API key and secret) declared as values entered in the Render dashboard, never committed.
- THE deployed app SHALL be reachable at its default `onrender.com` HTTPS address with no custom domain.
- Known limits SHALL be documented: the service runs as a single instance (live call state is in memory, and a disk attaches to one instance); deploys are not zero-downtime because the disk forces the old instance to stop first, so a deploy ends calls in progress (clients reconnect automatically); Render snapshots the disk daily.

### PR-F2: One origin, one image
- THE Go backend SHALL serve the built frontend (static assets plus single-page-app fallback to `index.html`), so the app, the REST API, and the WebSocket share one origin, which the session cookie relies on.
- THE same container image SHALL run locally (docker compose) and in production. The separate nginx frontend container SHALL be removed. The Vite dev server remains available for frontend hot-reload development.

### PR-F3: All configuration from the environment (12-factor)
- EVERY setting that differs between environments SHALL come from environment variables; code and build artifacts SHALL NOT change between environments. The frontend build SHALL contain no environment-specific values (no build-time LiveKit URL).
- THE backend SHALL listen on `PORT` when set (Render sets it), falling back to `PARTYLINE_HTTP_ADDR`.
- Secret-bearing or environment-specific settings SHALL have no defaults baked into code: the database URL and the LiveKit server URL, public URL, API key, and API secret. WHEN any required variable is missing at startup, THE backend SHALL exit immediately with one clear error naming every missing variable.
- Local development values SHALL live in `docker-compose.yml` (configuration), not in code.
- THE README SHALL include an environment variable reference: name, purpose, whether it is required, and the local and production values.

### PR-F4: The browser learns the LiveKit URL at runtime
- THE backend SHALL send the browser-facing LiveKit URL (`PARTYLINE_LIVEKIT_PUBLIC_URL`) with each JOIN_ROOM, and THE frontend SHALL connect to that URL. The derivation from the page hostname plus port 7880, and the build-time `VITE_LIVEKIT_URL` override, SHALL be removed.
- THE backend's own server-to-server LiveKit URL (`PARTYLINE_LIVEKIT_URL`) stays separate, because inside docker compose it differs from what the browser can reach.

### PR-F5: Production-safe defaults
- Demo seeding SHALL default to off; local compose turns it on (`PARTYLINE_SEED_DEMO=true`). A production deploy must never ship the demo homes whose house keys are published in the README.
- THE session cookie SHALL set the `Secure` attribute when `PARTYLINE_COOKIE_SECURE=true` (production); local plain-HTTP development leaves it off.
- Allowing private-LAN WebSocket origins SHALL be an explicit environment flag (`PARTYLINE_WS_ALLOW_PRIVATE_LAN`), off by default and on in local compose.
- THE allowed WebSocket origins SHALL include the service's own public URL, taken from `PARTYLINE_PUBLIC_URL` or, when that is unset, Render's automatically provided `RENDER_EXTERNAL_URL`.
- `PARTYLINE_PRESENCE_TIMEOUT`, which is read today but never applied, SHALL configure the presence service.

### PR-F6: Voicemail recorded in the caller's browser (replaces server-side egress)
- WHEN a ringing call times out to the answering machine, THE backend SHALL notify the caller's connection that the machine answered, with a short-lived, single-use voicemail token bound to that callee home and that caller, and the maximum message length.
- THE caller's browser SHALL then play the callee home's greeting (fetched with the token; a default prompt when the home has none), play the beep, record the caller's microphone, and upload the recording with the token when the caller hangs up or the maximum length is reached. The UI SHALL show clearly that the caller is leaving a message and how long they have.
- THE backend SHALL validate the upload (token valid, unexpired, unused; audio content type; size and duration limits), store it on the persistent disk under `PARTYLINE_STORAGE_DIR`, write exactly one inbox message for the callee home, and set the message-waiting indicator. The token SHALL grant access only to that one greeting download and that one message upload, and to no other home data.
- An abandoned recording (the caller closes the tab before upload, or the token expires) SHALL leave no message and no stuck line state.
- THE server-side egress recording path (room-composite egress to a local file path, greeting playback into the room) SHALL be removed, along with configuration that exists only for it.

### PR-F7: Local development stays fully local, with no hardcoded values
- Local development SHALL run entirely on the developer's machine via docker compose, including a local LiveKit container.
- Two-computer testing on a LAN SHALL need no edits to any file: `scripts/dev-up.sh` SHALL detect the host LAN IP, export it as `PARTYLINE_LAN_IP` plus the matching public LiveKit URL, start the stack, and print the URL to open on the other computer. Without the script, `docker compose up` SHALL still work for single-machine use with loopback defaults.

### PR-F8: Deployment documentation
- THE deployment guide (`docs/deployment.md`, linked from the README) SHALL include a "Deploy to Render" section: create a LiveKit Cloud project and copy its URL, API key, and secret; deploy the Blueprint; enter the secrets; verify the health check and a two-home call. It SHALL also list the known limits from PR-F1.

## Pending Revisions — Part G: UI/UX revamp, home creation form, call sounds, remove the test call

From a QA round on the running app. Visual and interaction changes to the home screen, a real home-creation flow, more realistic call sounds, and removal of the `*55` test call.

### PR-G1: The phone looks like a Western Electric 2554
- THE handset UI SHALL be redesigned to resemble a Western Electric 2554, the 1970s Touch-Tone wall telephone: a wall-mounted body with the 12-button keypad on its face, and the handset hanging vertically on the side hook, attached by a coiled cord. Lifting the handset visibly takes it off the hook; hanging up returns it.
- THE keypad keeps the 2554 layout (1-2-3 / 4-5-6 / 7-8-9 / * 0 #) with square keys and the number readout above or beside it, styled to match.
- THE design SHALL stay readable and accessible: every control keeps an accessible name, keyboard operation keeps working, and the light-spooky theme (Req 11.1) is kept as an accent rather than replacing the 2554 look.
- The visuals SHALL be built with CSS and inline SVG; no binary image assets.

### PR-G2: Remove the `*55` test call completely
- THE "Test call (*55)" button, the echo/loopback panel and level meter, and all `*55` code SHALL be removed: frontend (button, loopback, dial-target classifier, panel, styles, tests), backend (echo classification and routing in `CallService.Dial`, `ErrEchoAgentDisabled`, `WithEchoAgent`, the hub's echo handling), configuration (`PARTYLINE_ECHO_AGENT`), and documentation. This supersedes PR-C6.
- A dial target that is not a valid Home Number is rejected exactly like any other invalid number.

### PR-G3: Dial pad behavior
- THE instruction text under the dial pad ("Type the five digits…") SHALL be removed.
- THE dial pad SHALL have a "Clear" button next to "Call" that erases the whole entered number. Backspace (and Delete) on the keyboard SHALL keep erasing the last digit.
- BUG: clicking a key with the mouse (or tapping it) SHALL sound its DTMF tone while the key is held, the same as pressing the digit on the keyboard. Today only the keyboard path is audible. The cause must be reproduced with a failing test and fixed.
- WHEN the member lifts the handset while a complete number is entered and the line is Idle, THE System SHALL place the call to that number (as if Call were pressed), with no dial tone.
- WHEN the member hangs up, THE dial pad readout SHALL clear, including when no call was placed (number typed, then hung up).

### PR-G4: Call sounds
- WHILE an outbound call is ringing the other home (the caller's line is Dialing and the callee is Ringing), THE caller SHALL hear a ringback tone: the North American 440 + 480 Hz pair, 2 seconds on, 4 seconds off, until the call is answered, goes to the answering machine, or the caller hangs up.
- THE incoming ring SHALL sound like a physical electromechanical bell: a clapper striking metal gongs rapidly (about 20 strikes a second) with bright, inharmonic, ringing partials and natural decay, in the standard cadence of 2 seconds ringing, 4 seconds silent. It SHALL be synthesized at runtime (no binary assets, consistent with the existing sound design).

### PR-G5: 1960s–70s answering machine
- THE home screen SHALL show the household answering machine as its own device next to the phone, styled like a 1960s–70s tabletop machine: a cabinet with a cassette or reel window, a message-waiting lamp that blinks while unplayed messages exist, a message counter, and chunky mechanical buttons.
- It SHALL provide what the inbox and greeting features already support: play each message (marking it played), delete messages, see who called and when, and record, preview, and save the outgoing greeting. Today the inbox and greeting components exist but are not rendered on the home screen.

### PR-G6: Home screen structure
- THE home screen layout SHALL be reworked so it reads clearly: a header with the home's name and number, the member's name, and the "Leave Home" button (fixing its current awkward placement and styling); the phone and the answering machine as the main area; Who's Home, Who's On The Line, and the Phonebook as supporting panels.
- Status messages (line state, busy, audio errors, mic warnings, voicemail progress) SHALL appear in one consistent place instead of stacking at the top of the page.
- THE home screen SHALL NOT show the house key. The key is shown only during home creation (PR-G7).

### PR-G7: Login screen and a home-creation form
- THE first screen SHALL be a login form only (home number and house key, then "Enter home"). Below it, a "Create a home" link or button SHALL go to a separate screen; it SHALL NOT create a home immediately.
- THE create-home screen SHALL briefly explain what a home is (one shared number and one shared key for everyone in the household, no personal accounts, anyone with the key can enter). It SHALL ask for:
  - a home name (required, 1–50 characters after trimming);
  - a house key: 8 hexadecimal characters (0–9, A–F, case-insensitive, an optional hyphen in the middle is accepted, shown grouped as `XXXX-XXXX`), which the member types or fills with a "Generate key" button using a cryptographically random value.
- THE screen SHALL tell the member to write the key down because it will not be shown again, and offer a copy button.
- WHEN the member submits "Create home", THE backend SHALL validate the name and key, assign a random Home Number as today (PR-2), store only the key's hash, log the browser in (PR-1 auto-login), and show the new Home Number. The key SHALL NOT be shown again after this screen (supersedes the in-home key banner from PR-1).
- THE backend SHALL keep generating a key when none is supplied, for API clients and the demo seed.
- THE home name SHALL be stored with the home and shown in the home screen header and as caller ID on an incoming ring ("Call from <name> (<number>)"). Existing homes created before this change have no name and show only their number.

## Pending Revisions — Part H: answering-machine greeting, presence strip, phone book, home settings

From a QA round on the Part G UI.

### PR-H1: The outgoing greeting is always visible
- BUG: after a greeting is recorded and saved, a page refresh shows no greeting. The home screen has no way to load the saved greeting (the API only has `PUT /api/homes/{home}/greeting`).
- THE answering machine SHALL always show the home's current outgoing greeting: either "Custom greeting" with when it was recorded, or "Default greeting" with the default prompt text. It SHALL survive a refresh and be the same for every member of the home.
- THE member SHALL be able to play the current greeting. A custom greeting plays its recording; the default greeting is spoken exactly as a caller hears it (the same prompt and speech path as the voicemail flow). The reels spin while it plays.
- THE member SHALL be able to re-record at any time (record, preview, save or discard), and to switch a custom greeting back to the default.

### PR-H2: Presence strip above the phone
- Who's Home and Who's On The Line SHALL move out of the bottom panels into a compact presence strip directly above the phone and answering machine.
- Who's Home SHALL show each present member as a chip with a green dot. The member's own chip is marked "(you)".
- Who's On The Line SHALL show each member on the active call as a chip with a lit "on the line" marker, and SHALL read "Line's quiet" when nobody is on a call.
- The two groups SHALL stay visually and semantically distinct (Req 7.5, 10.6), keep live updates, and keep their accessible headings.

### PR-H3: Old-school phone book
- THE phonebook SHALL be restyled to match the phone and answering machine: a 1960s–70s spiral-bound telephone address book with lined pages and A–Z thumb tabs.
- Contacts SHALL be listed alphabetically and grouped by first letter; picking a tab jumps to (or filters to) that letter, and letters with no contacts are dimmed.
- Every existing behavior SHALL stay: add, edit, delete, tap to dial, validation messages, and live refresh on PHONEBOOK_CHANGED.

### PR-H4: Configure home (name and rekey)
- THE home screen header SHALL have a "Configure home" button that opens a home settings view. Leave Home stays where it is.
- Rename: THE member SHALL be able to change the home name (1–50 characters after trimming, same rule as PR-G7). The new name SHALL appear in every connected member's header right away and be used for caller ID from then on.
- Rekey: THE member SHALL be able to replace the house key. They SHALL first enter the current key; the new key is typed or generated exactly as on the create-home screen (8 hex characters, grouped display, Generate, copy, and a "write this down, it will not be shown again" notice) and requires an explicit confirmation step.
- WHEN the key is changed, THE backend SHALL store only the new key's hash, revoke every other login session of the home, and keep the session that made the change. Other browsers of the home SHALL be sent back to the login screen with a short notice that the house key was changed. A wrong current key SHALL be rejected with no change, rate limited like login.
- THE home number SHALL NOT change.

### PR-H5: Tabbed devices so the screen is not crowded
- THE phone SHALL always stay visible on wide screens: it shows rings, the hook state, and the dial pad, and dialing from the phone book places a call on it.
- WHEN the screen is wide (about 48rem or more), THE phone SHALL sit in a fixed left column, and the right column SHALL show one of two devices, the answering machine or the phone book, chosen with folder-style tabs labelled "Answering machine" and "Phone book".
- WHEN the screen is narrow, THE three devices SHALL be chosen with a bottom tab bar: Phone, Messages, Phone book. Phone is the default.
- THE answering-machine tab (and the narrow Messages tab) SHALL show a badge with the unplayed message count while there are unplayed messages.
- THE initial right-column device SHALL be the answering machine when unplayed messages exist, otherwise the last tab the member chose in this browser (remembered locally), otherwise the answering machine.
- WHEN a call rings in, THE narrow layout SHALL switch to the Phone tab. WHEN the member dials from the phone book, THE narrow layout SHALL switch to the Phone tab.
- THE header, the status area, and the presence strip SHALL stay above the tabs at every width.
- Hidden devices SHALL stay mounted: message playback, a half-typed contact, greeting recording, and live updates SHALL continue while another tab is shown.
- THE tabs SHALL follow the WAI-ARIA tabs pattern (tablist, tab, tabpanel, arrow keys move between tabs, the selected tab is announced).
