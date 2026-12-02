# Party Line

> A Kiroween 2026 ("Resurrection") submission that resurrects the household landline.

Party Line brings back the shared home phone. A call doesn't ring a person — it rings a
**home** (a place). Anyone who is present in that home can pick up, and when more than one
housemate is on the call they all share the same line, exactly like the old party line.
Because a home has a single shared line, a second caller hits a hard **busy signal**. When
nobody is home to answer, the household **answering machine** plays the home's greeting and
records a message.

It's a landline for a world that forgot what a landline felt like — one number for the whole
house, no personal accounts, presence that comes from simply being there.

## Theme

Kiroween 2026's theme is **Resurrection**. Party Line resurrects a dead piece of everyday
technology — the shared household phone line — and rebuilds it with modern real-time audio.

## What it does

- **Homes, not people.** A home has a name, a random 5-digit number, and one shared house key
  of 8 hexadecimal characters (`0-9`, `A-F`), shown grouped as `XXXX-XXXX` (e.g. `13A4-B82F`).
  There are no per-person accounts. Only a hash of the key is stored.
- **Log in or create a home.** The first screen is a login form (home number and house key).
  **Create a home** opens a separate screen that explains what a home is and asks for a name
  (1–50 characters) and a house key, typed or filled with **Generate key**. After you create the
  home, that screen shows the new home number and the key with a copy button. Write the key
  down: the app never shows it again, and it isn't displayed anywhere inside the home. Creating
  a home logs that browser straight in.
- **Freeform identity.** Members identify themselves with a freeform name (1–100 characters)
  after logging into a home.
- **Live presence.** Who's "home" is driven by live browser sessions, so presence reflects who
  is actually there right now.
- **Ring the whole house.** Dialing a home rings the line; any present member can answer. The
  ring shows caller ID with the calling home's name and number.
- **Party line.** Multiple housemates can be on the same call together.
- **Busy signal.** One shared line per home means a second inbound call gets a hard busy signal.
- **Answering machine.** If the line rings out with no pickup, the caller's browser plays the
  household greeting, records a message, and uploads it to the home's inbox.
- **Session persistence.** A browser session survives reload; a per-browser **Leave Home**
  action logs out of the home.

### The home screen

The home screen is laid out as period hardware, drawn with CSS and inline SVG (no image files).
A header shows the home's name and number, your name, **Configure home**, and **Leave Home**.
Status messages (line state, busy, audio and microphone problems, voicemail progress) appear in
one status area under the header.

- **Wall phone.** A 1970s Touch-Tone wall phone inspired by the Western Electric 2554: a
  12-key keypad on the body and a handset on the side hook with a coiled cord. Lift the handset
  to go off the hook and hang it up to end the call. Keys play their DTMF tones while held,
  whether clicked, tapped, or typed. **Clear** erases the number, Backspace erases one digit,
  and **Call** dials. Lifting the handset with a full 5-digit number entered dials it straight
  away. Hanging up clears the number.
- **Call sounds.** The caller hears a North American ringback tone (440 + 480 Hz, 2 seconds
  on, 4 off) while the other home rings. The home being called hears an electromechanical bell,
  synthesized in the browser, in the same 2-on, 4-off cadence.
- **Answering machine.** A 1960s–70s tabletop machine with tape reels, a message lamp that
  blinks while unplayed messages exist, and a message counter. Each message shows who called and
  when, and can be played (which marks it played) or deleted. The machine always shows the
  current outgoing greeting, either "Custom greeting" with when it was recorded or "Default
  greeting" with its prompt text. You can play it the way a caller hears it, record a new one
  (record, preview, then save or discard), or switch back with **Use default**.
- **Phone book.** A spiral-bound address book of the home's saved contacts (name and home
  number), sorted alphabetically with A–Z thumb tabs; letters with no contacts are dimmed. You
  can add, edit, and delete contacts, and tapping one dials it on the phone. Every member of the
  home sees changes live.
- **Presence strip.** Above the devices, **Who's Home** shows a chip for each present member
  (yours is marked "(you)"), and **Who's On The Line** shows who is on the current call, or
  "Line's quiet" when nobody is.
- **Device tabs.** On a wide screen the phone stays in a fixed left column and folder tabs
  switch the right column between the answering machine and the phone book. On a narrow screen a
  bottom tab bar switches between Phone, Messages, and Phone book, and it jumps to Phone when a
  call rings in or you dial from the phone book. The answering-machine tab shows a badge with the
  number of unplayed messages. Hidden devices keep running, so playback, recording, and live
  updates continue while another tab is shown.
- **Configure home.** Rename the home (the new name appears in every member's header right
  away and is used for caller ID), or change the house key. Changing the key requires the
  current key and a confirmation step. It logs out every other browser in the home, which return
  to the login screen with a notice. The home number never changes.

## Local development

Everything runs on your machine through docker compose: Postgres, a local LiveKit server, and
the app. The app is one image in which the Go backend serves the built React frontend alongside
the API, the WebSocket, and `/healthz` on a single port. The same image runs in production; only
environment variables differ (see [Environment variables](#environment-variables)).

### One machine

On a fresh checkout, bring the whole stack up with one command:

```sh
docker compose up --build
# or, detached:
make up
```

The backend **applies database migrations at startup**, and the compose file turns on demo
seeding (`PARTYLINE_SEED_DEMO=true`), so the system is immediately usable end to end.

Open the app at <http://localhost:5173>. The same app is also published on
<http://localhost:8080>. If you upgraded from a checkout that still had the separate `frontend`
container, run `docker compose up --build --remove-orphans` once so the old container releases
port 5173.

#### Seeded demo credentials

Local compose seeds two demo homes so you can log in right away (and dial one from the other).
The credentials are logged at startup:

| Home number | House key   |
| ----------- | ----------- |
| `10000`     | `13A4-B82F` |
| `10001`     | `C0FF-EE42` |

House keys are 8 hexadecimal characters shown grouped as `XXXX-XXXX`; login accepts the key with
or without the hyphen and is case-insensitive.

Seeding is idempotent. It is off unless `PARTYLINE_SEED_DEMO=true`; production never turns it
on, because these keys are published here.

### Calling between two computers

By default LiveKit advertises `127.0.0.1` as its media address, which only works for browsers on
the host machine. To call from another computer on the same network:

1. Start the stack with `scripts/dev-up.sh` (or `make up-lan`). It detects the host's LAN IP,
   exports `PARTYLINE_LAN_IP` and `PARTYLINE_LIVEKIT_PUBLIC_URL=ws://<host LAN IP>:7880`, runs
   `docker compose up --build -d`, checks LiveKit's advertised address, and prints the URL for
   the other computer. To use a different IP, export `PARTYLINE_LAN_IP` first;
   `scripts/dev-up.sh --print-env` shows the values without starting anything. A later plain
   `docker compose up` switches LiveKit back to `127.0.0.1`, so rerun the script instead.
2. On the other computer, open `http://<host LAN IP>:5173`.
3. On every computer that is **not** using `localhost`, enable the microphone with a Chrome
   flag. Browsers only allow the mic on HTTPS or `localhost`, and local development is plain
   HTTP: open `chrome://flags/#unsafely-treat-insecure-origin-as-secure`, add
   `http://<host LAN IP>:5173`, set it to **Enabled**, and relaunch Chrome.

To check that LiveKit is advertising the right address:

```sh
docker compose logs livekit | grep nodeIP
```

The line should show `"nodeIP": "<host LAN IP>"`. A `172.x` address means `PARTYLINE_LAN_IP` was
not picked up and browsers will not get call audio.

If the home screen says your microphone is unavailable on this address, apply the Chrome flag in
step 3 for that exact address and relaunch Chrome. During a call, "Couldn't use your microphone"
means the other side can't hear you (you can still hear them), and "Couldn't connect call audio"
means the browser could not reach LiveKit; check the `nodeIP` line above.

### Frontend hot reload

For frontend work, run the backend natively and the Vite dev server in front of it. Vite serves
the app on port 5173 and proxies `/api` and `/ws` to the backend on `:8080`, so both ports must
be free of the compose `backend` container:

```sh
docker compose stop backend                    # if the full stack is up
docker compose up -d postgres livekit
PARTYLINE_STORAGE_DIR=/tmp/partyline make run  # native backend on :8080, seeds demo homes
make frontend-dev                              # in a second terminal
```

Open <http://localhost:5173>. `make run` sets the same local values as the compose file;
`PARTYLINE_STORAGE_DIR` points greetings and voicemail at a directory your user can write (the
default, `/data/partyline`, is the container path).

### Make targets

A `Makefile` wraps the common flows (tools are invoked via `go run <pkg>@<version>`, so there's
nothing to install globally):

| Target              | What it does                                                                 |
| ------------------- | ---------------------------------------------------------------------------- |
| `make up`           | Bring the whole stack up via `docker compose` (backend migrates and seeds).  |
| `make up-lan`       | Same, reachable from another computer on the LAN (`scripts/dev-up.sh`).      |
| `make dev-db`       | Start Postgres in Docker, wait for health, and apply migrations.             |
| `make run`          | Run the backend natively (migrates and seeds against localhost Postgres).    |
| `make frontend-dev` | Run the Vite dev server (proxies `/api` and `/ws` → `:8080`).                |
| `make test`         | Run all tests (backend + frontend).                                          |

Run `make help` to see the full set of targets (migrations, sqlc, lint, etc.).

## Environment variables

All configuration comes from the environment; the code has no environment-specific defaults
(`config/config.go` is the source of truth). When a required variable is missing, the backend
exits at startup with one error naming every missing variable. Boolean flags accept the usual
forms (`true`/`false`, `1`/`0`); an unrecognized value keeps the default. Durations accept a Go
duration (`30s`) or a whole number of seconds.

| Variable                         | Purpose                                                                                                    | Required                          | Default                                  | Local (compose)                                                         | Production (Render)                                   |
| -------------------------------- | ---------------------------------------------------------------------------------------------------------- | --------------------------------- | ---------------------------------------- | ----------------------------------------------------------------------- | ----------------------------------------------------- |
| `PORT`                           | Listen port. Takes precedence over `PARTYLINE_HTTP_ADDR`.                                                  | No                                | unset                                    | unset                                                                   | Set by Render                                         |
| `PARTYLINE_HTTP_ADDR`            | Listen address when `PORT` is unset.                                                                       | No                                | `:8080`                                  | `:8080`                                                                 | unset                                                 |
| `PARTYLINE_STORE_DRIVER`         | Persistence backend: `postgres` or `sqlite`.                                                               | No                                | `postgres`                               | `postgres`                                                              | `postgres`                                            |
| `PARTYLINE_DATABASE_URL`         | Postgres connection string.                                                                                | Yes, with the `postgres` driver   | none                                     | `postgres://partyline:partyline@postgres:5432/partyline?sslmode=disable` | From the Render Postgres internal connection string   |
| `PARTYLINE_LIVEKIT_URL`          | LiveKit URL the backend uses for the server API.                                                           | Yes                               | none                                     | `ws://livekit:7880`                                                     | `wss://<project>.livekit.cloud` (dashboard)           |
| `PARTYLINE_LIVEKIT_PUBLIC_URL`   | LiveKit URL sent to browsers with each `JOIN_ROOM`.                                                        | Yes                               | none                                     | `ws://localhost:7880` (`scripts/dev-up.sh`: `ws://<LAN IP>:7880`)        | `wss://<project>.livekit.cloud` (dashboard)           |
| `PARTYLINE_LIVEKIT_API_KEY`      | LiveKit API key.                                                                                           | Yes                               | none                                     | `devkey`                                                                | LiveKit Cloud key (dashboard)                         |
| `PARTYLINE_LIVEKIT_API_SECRET`   | LiveKit API secret.                                                                                        | Yes                               | none                                     | `devsecret`                                                             | LiveKit Cloud secret (dashboard)                      |
| `PARTYLINE_STORAGE_DIR`          | Directory for greeting and voicemail audio.                                                                | No                                | `/data/partyline`                        | `/data/partyline` (the `storage` volume)                                | `/var/data/partyline` (the persistent disk)           |
| `PARTYLINE_SEED_DEMO`            | Seed the two demo homes listed above.                                                                      | No                                | `false`                                  | `true`                                                                  | `false`                                               |
| `PARTYLINE_COOKIE_SECURE`        | Set `Secure` on the session cookie. Needs HTTPS.                                                           | No                                | `false`                                  | `false`                                                                 | `true`                                                |
| `PARTYLINE_ALLOWED_WS_ORIGINS`   | Comma-separated `host[:port]` patterns allowed to open the WebSocket (`*` wildcard).                        | No                                | empty                                    | `localhost:5173,127.0.0.1:5173,localhost:8080,127.0.0.1:8080`           | unset                                                 |
| `PARTYLINE_WS_ALLOW_PRIVATE_LAN` | Also allow WebSocket origins on any loopback or private (RFC 1918) IP, any port.                           | No                                | `false`                                  | `true`                                                                  | `false`                                               |
| `PARTYLINE_PUBLIC_URL`           | The service's own public URL; its host is added to the WebSocket origin allowlist.                         | No                                | `RENDER_EXTERNAL_URL`, else unset        | unset                                                                   | unset (falls back to `RENDER_EXTERNAL_URL`)           |
| `RENDER_EXTERNAL_URL`            | Provided by Render (`https://<service>.onrender.com`); used when `PARTYLINE_PUBLIC_URL` is unset.          | No                                | unset                                    | unset                                                                   | Set by Render                                         |
| `PARTYLINE_WEB_DIR`              | Directory of the built frontend to serve. Empty serves no SPA (API only).                                  | No                                | empty                                    | `/app/web` (set by the image)                                           | `/app/web` (set by the image)                         |
| `PARTYLINE_PRESENCE_TIMEOUT`     | How long a session stays present after its last heartbeat.                                                 | No                                | `30s`                                    | unset                                                                   | unset                                                 |
| `PARTYLINE_RING_TIMEOUT`         | How long a call rings before the answering machine picks up.                                               | No                                | `20s`                                    | Forwarded from the host shell; empty uses the default                   | unset                                                 |

`make run` sets its own local values for a native backend (LiveKit at `ws://localhost:7880`,
Postgres at `localhost:5432`); see the `run` target in the `Makefile`.

## Deploy to Render

Production runs on [Render](https://render.com) from the Blueprint in [`render.yaml`](render.yaml):
one Docker web service (this repo's `Dockerfile`, `starter` plan, Oregon region) with a 1 GB
persistent disk at `/var/data`, plus a Render Postgres 16 database (`basic-256mb`). Call media
runs on [LiveKit Cloud](https://cloud.livekit.io), because a Render service exposes one HTTP port
and no inbound UDP, so it can't carry WebRTC media. There's no custom domain; the app is served
at its default `https://<service>.onrender.com` address.

1. **Create a LiveKit Cloud project.** In the LiveKit Cloud dashboard, create a project and copy
   its WebSocket URL (`wss://<project>.livekit.cloud`), an API key, and its API secret.
2. **Create the Blueprint.** In the Render Dashboard, choose **New > Blueprint** and connect this
   repository. Render reads `render.yaml` and lists the web service, the disk, and the database.
3. **Enter the LiveKit values when prompted.** Render asks for the four `sync: false` variables:
   `PARTYLINE_LIVEKIT_URL` and `PARTYLINE_LIVEKIT_PUBLIC_URL` (both the `wss://` URL),
   `PARTYLINE_LIVEKIT_API_KEY`, and `PARTYLINE_LIVEKIT_API_SECRET`. Render only prompts during
   the first Blueprint creation; change them later on the service's **Environment** page.
4. **Deploy, then verify.** Apply the Blueprint and wait for the first deploy to go live. The
   backend applies migrations at startup, so there's no separate migration step. Then:
   - `curl https://<service>.onrender.com/healthz` returns `{"status":"ok"}`.
   - Make a two-home call: open the onrender.com URL in two browsers that don't share cookies
     (two computers, or a normal and a private window), create a home in each (demo seeding is
     off in production), and dial one home's number from the other. The site is HTTPS, so the
     microphone works without the Chrome flag needed for local LAN testing.
5. **Costs.** You pay Render for the `starter` web service, the `basic-256mb` Postgres instance,
   and the 1 GB disk; see [Render pricing](https://render.com/pricing). The free plans don't fit:
   free web services can't attach a disk and spin down when idle (dropping every WebSocket), and
   free Postgres expires after 30 days. LiveKit Cloud's free Build tier includes 5,000 WebRTC
   participant minutes a month; see [LiveKit pricing](https://livekit.com/pricing).

The Render disk is mounted owned by root, while the server runs as the unprivileged `partyline`
user (uid 10001). The image's entrypoint (`scripts/docker-entrypoint.sh`) starts as root, creates
`PARTYLINE_STORAGE_DIR`, hands it to `partyline`, and then runs the server as that user.

### Known limits

- **Single instance.** Live call state (lines, rings, who's on the line) is held in memory, and
  a Render disk attaches to exactly one instance, so the service can't scale out.
- **Deploys end calls in progress.** A service with a disk can't do zero-downtime deploys:
  Render stops the old instance before starting the new one. Calls in progress drop and clients
  reconnect automatically when the new instance is up.
- **Voicemail in progress during a deploy is lost.** Voicemail tokens live in memory, so a
  message being recorded when the instance restarts can't be uploaded. Only that one message is
  lost.
- **Disk backups are daily snapshots.** Render snapshots the disk every 24 hours and keeps
  snapshots for 7 days; greetings or messages written since the last snapshot are not in it.

## Feature flow

1. **Log in** — enter a home number and its house key (hyphen optional, case-insensitive).
2. **Create a home** — from the login screen, open **Create a home**, enter a name, and type or
   generate a house key. The screen shows the new home number and the key once, with a copy
   button, and logs the browser in.
3. **Identify** — give a freeform name (1–100 characters) for this session.
4. **Who's home** — the presence strip shows which members are present and who is on the line.
5. **Phone book** — save the homes you call as contacts and tap one to dial it.
6. **Dial / ring / pickup / hangup** — lift the handset and dial a home. The caller hears
   ringback, the other home's bell rings with caller ID, a present member answers, and either
   side can hang up.
7. **Party line** — more than one housemate can join the same call.
8. **Busy** — a second inbound call to an occupied home gets a hard busy signal.
9. **Answering machine** — if the line rings out unanswered, the greeting plays and the caller
   can leave a recorded message. The home plays and deletes messages on its answering machine
   and records or resets its outgoing greeting there.
10. **Configure home** — rename the home or change its house key, which logs out the home's
    other browsers.
11. **Session persistence / Leave Home** — the session survives reload; **Leave Home** logs the
    browser out of the home.

## Architecture

Party Line uses a Go **onion / DDD** backend with a React + TypeScript frontend.

```
cmd/server/          Composition root: config load, dependency wiring, migrations, demo seed
config/              Strongly typed env → Config (the onion's outer shell)
partyline/
  models/            Domain models
  services/          Domain / application services
  store/             Persistence boundary (interface) + driver implementations
server/              HTTP + WebSocket surface (handlers, hub, auth, middleware, SPA serving)
integrationtests/    Black-box suite driving only the public HTTP/WS surface
migrations/          SQL migrations (embedded and applied at backend startup)
frontend/            React + TypeScript (Vite) client
scripts/             LAN dev launcher and the container entrypoint
render.yaml          Render Blueprint (production)
```

- **Onion architecture.** Configuration and dependency wiring live at the composition root
  (`cmd/server`) and are injected inward; inner layers never read the environment directly.
- **One origin.** The backend serves the built SPA, the REST API, the WebSocket, and `/healthz`
  on one port, which the session cookie relies on.
- **Persistence.** Postgres accessed through **sqlc**-generated queries behind a `store`
  interface. The store boundary is an interface, so Postgres is **swappable to SQLite via
  configuration** (`PARTYLINE_STORE_DRIVER`).
- **Audio.** Each home's line is a **LiveKit** room: a local LiveKit container in development,
  LiveKit Cloud in production. The backend sends the browser-facing LiveKit URL with each
  `JOIN_ROOM`, so the frontend build contains no environment-specific values.
- **Answering machine.** When a call rings out, the backend gives the caller's browser a
  short-lived, single-use voicemail token. The browser plays the callee's greeting, records the
  message, and uploads it with that token.
- **Storage.** Greetings and voicemail are files under `PARTYLINE_STORAGE_DIR`: a Docker volume
  locally, a Render persistent disk in production.

## Running tests

Backend (unit):

```sh
go test ./...
# or
make test.go
```

Frontend:

```sh
cd frontend && npm run test
# or
make test.frontend
```

The black-box integration suite skips when no backend is reachable, so it stays green under a
plain `go test ./...`. The tests that need the **live stack** (real backend + Postgres +
LiveKit) are gated behind the `docker` build tag. They cover the full flow end to end, including
ring-out to the answering machine and a voicemail upload. Start the stack with a short ring
timeout so the ring-out test doesn't wait the default 20 seconds:

```sh
PARTYLINE_RING_TIMEOUT=3s docker compose up --build -d
go test -tags docker ./integrationtests/...
```

Point the suite at a non-default backend with `PARTYLINE_BASE_URL`.

## About the `/.kiro` directory

The `/.kiro` spec directory (requirements, design, and tasks for this feature) is **intentionally
committed** as part of this submission. It is not gitignored — it's meant to show how the project
was specified and built.

## License

Released under the [MIT License](LICENSE).
