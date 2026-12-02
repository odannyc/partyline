# Multi-stage build for the single Party Line image (PR-F2): the Go backend
# serves the built React frontend, so the app, REST API, and WebSocket share
# one origin. The same image runs under docker compose and on Render; every
# environment difference is an environment variable.
#
# Stage 1 builds the static SPA, stage 2 compiles a static Go binary, and
# stage 3 ships both in a minimal non-root runtime image.
# ---- frontend build stage ----
FROM node:22-alpine AS web
WORKDIR /src/frontend
# Install dependencies against the lockfile for reproducible builds.
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci
# Build the production bundle into /src/frontend/dist. The bundle contains no
# environment-specific values (PR-F3).
COPY frontend/ ./
RUN npm run build
# ---- backend build stage ----
FROM golang:1.26-alpine AS build
WORKDIR /src
# Cache module downloads. go.sum may be absent at scaffold time (no external
# deps resolved yet), so copy it only if present via a glob.
COPY go.mod ./
COPY go.su[m] ./
RUN go mod download
# Copy the rest of the source and build the server command.
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/party-line ./cmd/server
# ---- runtime stage ----
FROM alpine:3.20 AS runtime
# su-exec lets the entrypoint drop from root to the app user with a plain exec
# (the server stays PID 1 and receives SIGTERM directly).
RUN apk add --no-cache ca-certificates su-exec && adduser -D -u 10001 partyline
WORKDIR /app
COPY --from=build /out/party-line /app/party-line
COPY --from=web /src/frontend/dist /app/web
COPY scripts/docker-entrypoint.sh /app/docker-entrypoint.sh
# Where this image keeps its own built frontend. It is the same in every
# environment (a property of the image, not of the deployment).
ENV PARTYLINE_WEB_DIR=/app/web
# The storage volume for greetings/messages is mounted here in compose. On
# Render the disk is mounted at /var/data (owned by root) and
# PARTYLINE_STORAGE_DIR points inside it.
RUN chmod 0755 /app/docker-entrypoint.sh \
	&& mkdir -p /data/partyline && chown -R partyline:partyline /data/partyline
# No USER directive: the container starts as root only long enough for the
# entrypoint to make PARTYLINE_STORAGE_DIR writable by `partyline` (a mounted
# disk is root-owned), then it execs the server as `partyline` via su-exec.
EXPOSE 8080
ENTRYPOINT ["/app/docker-entrypoint.sh"]
