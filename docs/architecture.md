# Architecture

How the code is laid out and how the pieces fit together. Back to the [README](../README.md).

Party Line has a Go backend in an onion / DDD layout and a React + TypeScript frontend.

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
docs/                These docs
render.yaml          Render Blueprint (production)
```

- **Onion architecture.** Configuration and dependency wiring live at the composition root
  (`cmd/server`) and are injected inward. Inner layers never read the environment directly.
- **One origin.** The backend serves the built SPA, the REST API, the WebSocket, and `/healthz`
  on one port. The session cookie relies on this.
- **Persistence.** Postgres, accessed through **sqlc**-generated queries behind a `store`
  interface. Because the store boundary is an interface, configuration can switch it to SQLite
  (`PARTYLINE_STORE_DRIVER`).
- **Audio.** Each home's line is a **LiveKit** room: a local LiveKit container in development,
  LiveKit Cloud in production. The backend sends the browser-facing LiveKit URL with each
  `JOIN_ROOM`, so the frontend build contains no environment-specific values.
- **Answering machine.** When a call rings out, the backend gives the caller's browser a
  short-lived, single-use voicemail token. The browser plays the callee's greeting, records the
  message, and uploads it with that token.
- **Storage.** Greetings and voicemail are files under `PARTYLINE_STORAGE_DIR`: a Docker volume
  locally, and the instance's own disk in production, where they are lost on restart (see
  [Known limits](deployment.md#known-limits)).

See [Development](development.md) for running and testing the code, and
[Deployment](deployment.md) for production.
