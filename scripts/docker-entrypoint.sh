#!/bin/sh
# Container entrypoint for the Party Line image.
#
# The app runs as the unprivileged `partyline` user (uid 10001), but the
# storage directory may live on a mount the image does not control: a Render
# persistent disk is mounted owned by root at deploy time, so uid 10001 cannot
# create PARTYLINE_STORAGE_DIR inside it. When the container starts as root
# (the image default), this script creates the storage directory, gives it to
# `partyline` if it is owned by anyone else, and then drops privileges with
# su-exec, so the server process itself never runs as root. When the container
# is started as a non-root user (e.g. `docker run --user`), it skips that step
# and runs the server directly.
set -eu

APP=/app/party-line
RUN_USER=partyline

if [ "$(id -u)" = "0" ]; then
	# Same default as config.Load (PARTYLINE_STORAGE_DIR).
	dir="${PARTYLINE_STORAGE_DIR:-/data/partyline}"
	case "$dir" in
	/ | "" | /app | /app/*)
		echo "docker-entrypoint: refusing to take ownership of PARTYLINE_STORAGE_DIR=\"$dir\"" >&2
		exit 1
		;;
	esac
	mkdir -p "$dir"
	uid="$(id -u "$RUN_USER")"
	if [ "$(stat -c %u "$dir")" != "$uid" ]; then
		chown -R "$RUN_USER:$RUN_USER" "$dir"
	fi
	exec su-exec "$RUN_USER" "$APP" "$@"
fi

exec "$APP" "$@"
