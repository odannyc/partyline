# Development

How to run, configure, and test Party Line on your own machine. Back to the
[README](../README.md).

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
seeding (`PARTYLINE_SEED_DEMO=true`), so you can use the whole app right away.

Open the app at <http://localhost:5173>. The same app is also published on
<http://localhost:8080>. If you upgraded from a checkout that still had the separate `frontend`
container, run `docker compose up --build --remove-orphans` once so the old container releases
port 5173.

#### Seeded demo credentials

Local compose seeds two demo homes so you can log in right away and dial one from the other.
The credentials are logged at startup:

| Home number | House key   |
| ----------- | ----------- |
| `10000`     | `13A4-B82F` |
| `10001`     | `C0FF-EE42` |

House keys are 8 hexadecimal characters shown grouped as `XXXX-XXXX`. Login accepts the key with
or without the hyphen and is case-insensitive.

Seeding is idempotent. It is off unless `PARTYLINE_SEED_DEMO=true`. Production never turns it
on, because these keys are published in the README and here.

### Calling between two computers

By default LiveKit advertises `127.0.0.1` as its media address, which only works for browsers on
the host machine. To call from another computer on the same network:

1. Start the stack with `scripts/dev-up.sh` (or `make up-lan`). It detects the host's LAN IP,
   exports `PARTYLINE_LAN_IP` and `PARTYLINE_LIVEKIT_PUBLIC_URL=ws://<host LAN IP>:7880`, runs
   `docker compose up --build -d`, checks LiveKit's advertised address, and prints the URL for
   the other computer. To use a different IP, export `PARTYLINE_LAN_IP` first.
   `scripts/dev-up.sh --print-env` shows the values without starting anything. A later plain
   `docker compose up` switches LiveKit back to `127.0.0.1`, so rerun the script instead.
2. On the other computer, open `http://<host LAN IP>:5173`.
3. On every computer that is **not** using `localhost`, enable the microphone with a Chrome
   flag. Browsers only allow the mic on HTTPS or `localhost`, and local development is plain
   HTTP. Open `chrome://flags/#unsafely-treat-insecure-origin-as-secure`, add
   `http://<host LAN IP>:5173`, set it to **Enabled**, and relaunch Chrome.

To check that LiveKit is advertising the right address:

```sh
docker compose logs livekit | grep nodeIP
```

The line should show `"nodeIP": "<host LAN IP>"`. A `172.x` address means `PARTYLINE_LAN_IP` was
not picked up, and browsers will not get call audio.

If the home screen says your microphone is unavailable on this address, apply the Chrome flag in
step 3 for that exact address and relaunch Chrome. During a call, "Couldn't use your microphone"
means the other side can't hear you (you can still hear them). "Couldn't connect call audio"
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

Open <http://localhost:5173>. `make run` sets the same local values as the compose file.
`PARTYLINE_STORAGE_DIR` points greetings and voicemail at a directory your user can write to
(the default, `/data/partyline`, is the container path).

### Make targets

The [`Makefile`](../Makefile) wraps the common flows. Tools are invoked via
`go run <pkg>@<version>`, so there's nothing to install globally.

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

All configuration comes from the environment. The code has no environment-specific defaults
([`config/config.go`](../config/config.go) is the source of truth). When a required variable is
missing, the backend exits at startup with one error naming every missing variable. Boolean
flags accept the usual forms (`true`/`false`, `1`/`0`); an unrecognized value keeps the default.
Durations accept a Go duration (`30s`) or a whole number of seconds.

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
| `PARTYLINE_STORAGE_DIR`          | Directory for greeting and voicemail audio.                                                                | No                                | `/data/partyline`                        | `/data/partyline` (the `storage` volume)                                | `/data/partyline` (lost on restart; no disk)          |
| `PARTYLINE_SEED_DEMO`            | Seed the two [demo homes](#seeded-demo-credentials).                                                       | No                                | `false`                                  | `true`                                                                  | `false`                                               |
| `PARTYLINE_COOKIE_SECURE`        | Set `Secure` on the session cookie. Needs HTTPS.                                                           | No                                | `false`                                  | `false`                                                                 | `true`                                                |
| `PARTYLINE_ALLOWED_WS_ORIGINS`   | Comma-separated `host[:port]` patterns allowed to open the WebSocket (`*` wildcard).                        | No                                | empty                                    | `localhost:5173,127.0.0.1:5173,localhost:8080,127.0.0.1:8080`           | unset                                                 |
| `PARTYLINE_WS_ALLOW_PRIVATE_LAN` | Also allow WebSocket origins on any loopback or private (RFC 1918) IP, any port.                           | No                                | `false`                                  | `true`                                                                  | `false`                                               |
| `PARTYLINE_PUBLIC_URL`           | The service's own public URL; its host is added to the WebSocket origin allowlist.                         | No                                | `RENDER_EXTERNAL_URL`, else unset        | unset                                                                   | `https://partyline.live`                              |
| `RENDER_EXTERNAL_URL`            | Provided by Render (`https://<service>.onrender.com`); used when `PARTYLINE_PUBLIC_URL` is unset.          | No                                | unset                                    | unset                                                                   | Set by Render                                         |
| `PARTYLINE_WEB_DIR`              | Directory of the built frontend to serve. Empty serves no SPA (API only).                                  | No                                | empty                                    | `/app/web` (set by the image)                                           | `/app/web` (set by the image)                         |
| `PARTYLINE_PRESENCE_TIMEOUT`     | How long a session stays present after its last heartbeat.                                                 | No                                | `30s`                                    | unset                                                                   | unset                                                 |
| `PARTYLINE_RING_TIMEOUT`         | How long a call rings before the answering machine picks up.                                               | No                                | `20s`                                    | Forwarded from the host shell; empty uses the default                   | unset                                                 |
| `PARTYLINE_CLIENT_IP_HEADER`     | The one header trusted for the client IP that keys the login and create-home rate limits. Set it only behind a proxy that overwrites it. Empty uses the connection IP. | No | empty | unset (the integration suite forwards `X-Forwarded-For` from the host) | `True-Client-IP` |

`make run` sets its own local values for a native backend (LiveKit at `ws://localhost:7880`,
Postgres at `localhost:5432`); see the `run` target in the [`Makefile`](../Makefile).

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

The black-box integration suite skips when no backend is reachable, so it passes under a plain
`go test ./...`. The tests that need the **live stack** (real backend + Postgres + LiveKit) are
gated behind the `docker` build tag. They cover the full flow end to end, including ring-out to
the answering machine and a voicemail upload. Start the stack with a short ring timeout so the
ring-out test doesn't wait the default 20 seconds, and trust `X-Forwarded-For` so each test
client gets its own rate-limit budget (only for this local stack; never in production):

```sh
PARTYLINE_RING_TIMEOUT=3s PARTYLINE_CLIENT_IP_HEADER=X-Forwarded-For docker compose up --build -d
go test -tags docker ./integrationtests/...
```

Point the suite at a non-default backend with `PARTYLINE_BASE_URL`.
