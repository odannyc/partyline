#!/usr/bin/env bash
# Start the local Party Line stack so a second computer on the same LAN can call in.
#
# Detects this machine's LAN IP, exports PARTYLINE_LAN_IP (LiveKit's advertised
# media address) and PARTYLINE_LIVEKIT_PUBLIC_URL (the LiveKit URL browsers are
# given), then runs `docker compose up --build -d --remove-orphans`. Nothing is
# written to any file; docker-compose.yml reads both variables and falls back to
# loopback defaults, so plain `docker compose up` still works on one machine.
#
# Usage: scripts/dev-up.sh [--print-env] [--help] [extra `docker compose up` args...]
#
# Works with the bash 3.2 that ships with macOS.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

APP_PORT=5173
LIVEKIT_PORT=7880
HEALTH_URL="http://localhost:8080/healthz"
HEALTH_TIMEOUT_SECONDS=60

usage() {
  cat <<EOF
Usage: scripts/dev-up.sh [--print-env] [--help] [docker compose up args...]

Start the Party Line stack for calls between two computers on the same network.

Detects this machine's LAN IP, exports PARTYLINE_LAN_IP and
PARTYLINE_LIVEKIT_PUBLIC_URL=ws://<IP>:${LIVEKIT_PORT}, runs
'docker compose up --build -d --remove-orphans' from the repo root, waits for
the backend health check, checks LiveKit advertised the right IP, and prints
the URLs to open.

Options:
  --print-env   Print the detected values and exit without starting anything.
  -h, --help    Show this help and exit.

Any other arguments are passed to 'docker compose up' (e.g. a service name).

Environment (both optional; already-exported values win over detection):
  PARTYLINE_LAN_IP              LAN IPv4 address LiveKit advertises to browsers.
  PARTYLINE_LIVEKIT_PUBLIC_URL  LiveKit URL the backend gives browsers.

LAN IP detection order: PARTYLINE_LAN_IP, then macOS 'ipconfig getifaddr en0'
and en1, then Linux 'hostname -I' and 'ip route get 1.1.1.1', then 127.0.0.1
(this machine only).
EOF
}

warn() { printf 'warning: %s\n' "$*" >&2; }
die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

# is_ipv4 ADDR: true when ADDR is a dotted-quad IPv4 address with octets 0-255.
is_ipv4() {
  local addr="$1" octet
  [[ "$addr" =~ ^[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}$ ]] || return 1
  local IFS=.
  for octet in $addr; do
    ((10#$octet <= 255)) || return 1
  done
}

# detect_lan_ip: print the first usable LAN IPv4 address, or nothing.
detect_lan_ip() {
  local candidate iface
  if command -v ipconfig >/dev/null 2>&1; then
    for iface in en0 en1; do
      candidate="$(ipconfig getifaddr "$iface" 2>/dev/null || true)"
      if is_ipv4 "$candidate"; then
        printf '%s\n' "$candidate"
        return
      fi
    done
  fi
  if command -v hostname >/dev/null 2>&1; then
    # `hostname -I` is Linux-only; on macOS it fails and prints nothing.
    candidate="$(hostname -I 2>/dev/null | awk '{print $1}' || true)"
    if is_ipv4 "$candidate"; then
      printf '%s\n' "$candidate"
      return
    fi
  fi
  if command -v ip >/dev/null 2>&1; then
    candidate="$(ip route get 1.1.1.1 2>/dev/null |
      awk '{for (i = 1; i < NF; i++) if ($i == "src") {print $(i + 1); exit}}' || true)"
    if is_ipv4 "$candidate"; then
      printf '%s\n' "$candidate"
      return
    fi
  fi
}

# ---- arguments ---------------------------------------------------------------

print_env=false
compose_args=()
for arg in "$@"; do
  case "$arg" in
    -h | --help)
      usage
      exit 0
      ;;
    --print-env) print_env=true ;;
    *) compose_args+=("$arg") ;;
  esac
done

# ---- resolve values ----------------------------------------------------------

loopback_only=false
if [[ -n "${PARTYLINE_LAN_IP:-}" ]]; then
  is_ipv4 "$PARTYLINE_LAN_IP" ||
    die "PARTYLINE_LAN_IP='$PARTYLINE_LAN_IP' is not an IPv4 address"
  lan_ip="$PARTYLINE_LAN_IP"
else
  lan_ip="$(detect_lan_ip)"
  if [[ -z "$lan_ip" ]]; then
    lan_ip="127.0.0.1"
    loopback_only=true
    warn "could not detect a LAN IP; using 127.0.0.1, so only this machine can join calls." \
      "Set PARTYLINE_LAN_IP=<this machine's LAN IP> and rerun to call from another computer."
  fi
fi
[[ "$lan_ip" == 127.* ]] && loopback_only=true

export PARTYLINE_LAN_IP="$lan_ip"
export PARTYLINE_LIVEKIT_PUBLIC_URL="${PARTYLINE_LIVEKIT_PUBLIC_URL:-ws://${lan_ip}:${LIVEKIT_PORT}}"

if [[ "$print_env" == true ]]; then
  printf 'PARTYLINE_LAN_IP=%s\n' "$PARTYLINE_LAN_IP"
  printf 'PARTYLINE_LIVEKIT_PUBLIC_URL=%s\n' "$PARTYLINE_LIVEKIT_PUBLIC_URL"
  exit 0
fi

# ---- start the stack ---------------------------------------------------------

command -v docker >/dev/null 2>&1 || die "docker is not installed or not on PATH"
cd "$REPO_ROOT"

echo "Starting Party Line with LiveKit advertising ${PARTYLINE_LAN_IP}..."
# --remove-orphans clears containers for services no longer in the compose file.
docker compose up --build -d --remove-orphans ${compose_args[@]+"${compose_args[@]}"}

printf 'Waiting for the backend health check (%s)' "$HEALTH_URL"
healthy=false
deadline=$((SECONDS + HEALTH_TIMEOUT_SECONDS))
while ((SECONDS < deadline)); do
  if curl -fsS -o /dev/null --max-time 2 "$HEALTH_URL" 2>/dev/null; then
    healthy=true
    break
  fi
  printf '.'
  sleep 2
done
echo
if [[ "$healthy" == true ]]; then
  echo "Backend is healthy."
else
  warn "backend did not pass $HEALTH_URL within ${HEALTH_TIMEOUT_SECONDS}s; check 'docker compose logs backend'."
fi

# LiveKit logs `"nodeIP": "<ip>"` at startup. Take the latest start's value.
advertised="$(docker compose logs --no-log-prefix livekit 2>/dev/null |
  grep -o '"nodeIP": "[^"]*"' | tail -n 1 | sed 's/.*: "\(.*\)"/\1/' || true)"
if [[ "$advertised" == "$PARTYLINE_LAN_IP" ]]; then
  echo "LiveKit is advertising ${advertised}."
elif [[ -z "$advertised" ]]; then
  warn "could not find LiveKit's nodeIP in its logs; check 'docker compose logs livekit | grep nodeIP'."
else
  warn "LiveKit is advertising '${advertised}', expected '${PARTYLINE_LAN_IP}'." \
    "Browsers on other computers will not get call audio." \
    "Rerun with 'scripts/dev-up.sh --force-recreate' to recreate the containers."
fi

# ---- report ------------------------------------------------------------------

other_url="http://${PARTYLINE_LAN_IP}:${APP_PORT}"
cat <<EOF

Party Line is up.
  This computer:    http://localhost:${APP_PORT}
EOF
if [[ "$loopback_only" == true ]]; then
  echo "  Other computers: unavailable (LiveKit is advertising loopback ${PARTYLINE_LAN_IP})"
else
  cat <<EOF
  Other computer:   ${other_url}

On the other computer, Chrome only allows the microphone on HTTPS or localhost:
  1. Open chrome://flags/#unsafely-treat-insecure-origin-as-secure
  2. Add ${other_url}, set it to Enabled
  3. Relaunch Chrome
EOF
fi
cat <<EOF

Note: a later plain 'docker compose up' recreates LiveKit advertising 127.0.0.1,
which breaks audio for the other computer. Rerun scripts/dev-up.sh instead.
EOF
