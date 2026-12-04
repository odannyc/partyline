# Deployment

How to deploy Party Line to Render for a demo, and the limits of that setup. Back to the
[README](../README.md).

## Deploy to Render

The Blueprint in [`render.yaml`](../render.yaml) runs everything on
[Render's free plans](https://render.com/docs/free): one Docker web service (this repo's
[`Dockerfile`](../Dockerfile), Oregon region) and a Render Postgres 16 database. Call media runs
on [LiveKit Cloud](https://cloud.livekit.io), because a Render service exposes one HTTP port and
no inbound UDP, so it can't carry WebRTC media. The app is served at the custom domain
<https://partyline.live>, added on the service's **Settings > Custom Domains** page.
`PARTYLINE_PUBLIC_URL` in `render.yaml` names that domain, because the backend only accepts
WebSocket connections from the origin it names. If you deploy your own copy, set it to your
domain, or remove it to use the default `https://<service>.onrender.com` address.

For what each variable does, see [Environment variables](development.md#environment-variables).

1. **Create a LiveKit Cloud project.** Sign up at [cloud.livekit.io](https://cloud.livekit.io)
   and create a project. Then open the project's **Settings > API Keys** page and click
   **Create key**. The dialog shows three values; copy all of them before closing it, because
   the secret is shown only once:
   - the **WebSocket URL** (`wss://<project>.livekit.cloud`)
   - the **API Key**
   - the **API Secret**

   If you lose the secret, delete the key and create a new one.
2. **Create the Blueprint.** In the Render Dashboard, choose **New > Blueprint** and connect this
   repository. Render reads `render.yaml` and lists the web service and the database.
3. **Enter the LiveKit values when prompted.** Render asks for the four `sync: false` variables:

   | Variable                       | Value                        |
   | ------------------------------ | ---------------------------- |
   | `PARTYLINE_LIVEKIT_URL`        | the WebSocket URL            |
   | `PARTYLINE_LIVEKIT_PUBLIC_URL` | the same WebSocket URL       |
   | `PARTYLINE_LIVEKIT_API_KEY`    | the API Key                  |
   | `PARTYLINE_LIVEKIT_API_SECRET` | the API Secret               |

   Both URLs are the same because the backend and the browsers reach the same LiveKit Cloud
   host. Render only prompts during the first Blueprint creation; change the values later on the
   service's **Environment** page.
4. **Deploy, then verify.** Apply the Blueprint and wait for the first deploy to go live. The
   backend applies migrations at startup, so there's no separate migration step. Then:
   - `curl https://partyline.live/healthz` returns `{"status":"ok"}`.
   - Make a two-home call: open the site in two browsers that don't share cookies
     (two computers, or a normal and a private window), create a home in each (demo seeding is
     off in production), and dial one home's number from the other. The site is HTTPS, so the
     microphone works without the Chrome flag needed for local LAN testing.
5. **Costs.** Nothing, as long as you stay within the free limits. Render gives each workspace
   750 free instance hours a month, which covers one service running all month. LiveKit Cloud's
   free Build tier includes 5,000 WebRTC participant minutes a month; see
   [LiveKit pricing](https://livekit.com/pricing).

The image's entrypoint ([`scripts/docker-entrypoint.sh`](../scripts/docker-entrypoint.sh))
starts as root, makes sure `PARTYLINE_STORAGE_DIR` exists and belongs to the unprivileged
`partyline` user (uid 10001), and then runs the server as that user.

## Known limits

These come from the free plans and from keeping live state in memory.

- **Spins down when idle.** After 15 minutes with no traffic, Render stops the service. The next
  visitor sees a Render loading page for about a minute while it starts again. An open Party
  Line tab keeps the service awake, because its WebSocket messages count as traffic.
- **Audio doesn't survive a restart.** Free services have no persistent disk, so greetings and
  voicemail, stored as files under `PARTYLINE_STORAGE_DIR`, are lost whenever the service spins
  down, restarts, or redeploys. Homes, members, phone books, and logins are in Postgres and are
  kept.
- **Restarts end calls in progress.** Live call state (lines, rings, who's on the line) and
  voicemail upload tokens are held in memory. A spin-down, redeploy, or restart drops calls in
  progress and any message being recorded; clients reconnect automatically when the service is
  back. Render may restart a free service at any time.
- **Single instance.** Because call state is in memory, the service must run as exactly one
  instance.
- **The database expires.** A free Render Postgres database expires 30 days after it's created
  and is deleted 14 days after that, along with every home. It has no backups. To keep the data,
  upgrade the database to a paid plan before it expires.
- **Small instance.** The free web service has 0.1 CPU and 512 MB of RAM, enough for a demo.
