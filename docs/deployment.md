# Deployment

How to deploy Party Line to Render, and the limits of that setup. Back to the
[README](../README.md).

## Deploy to Render

Production runs on [Render](https://render.com) from the Blueprint in
[`render.yaml`](../render.yaml): one Docker web service (this repo's
[`Dockerfile`](../Dockerfile), `starter` plan, Oregon region) with a 1 GB persistent disk at
`/var/data`, plus a Render Postgres 16 database (`basic-256mb`). Call media runs on
[LiveKit Cloud](https://cloud.livekit.io), because a Render service exposes one HTTP port and no
inbound UDP, so it can't carry WebRTC media. There's no custom domain; the app is served at its
default `https://<service>.onrender.com` address.

For what each variable does, see [Environment variables](development.md#environment-variables).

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
user (uid 10001). The image's entrypoint
([`scripts/docker-entrypoint.sh`](../scripts/docker-entrypoint.sh)) starts as root, creates
`PARTYLINE_STORAGE_DIR`, hands it to `partyline`, and then runs the server as that user.

## Known limits

- **Single instance.** Live call state (lines, rings, who's on the line) is held in memory, and
  a Render disk attaches to exactly one instance, so the service can't scale out.
- **Deploys end calls in progress.** A service with a disk can't do zero-downtime deploys:
  Render stops the old instance before starting the new one. Calls in progress drop, and clients
  reconnect automatically when the new instance is up.
- **Voicemail in progress during a deploy is lost.** Voicemail tokens live in memory, so a
  message being recorded when the instance restarts can't be uploaded. Only that one message is
  lost.
- **Disk backups are daily snapshots.** Render snapshots the disk every 24 hours and keeps
  snapshots for 7 days. Greetings or messages written since the last snapshot are not in it.
