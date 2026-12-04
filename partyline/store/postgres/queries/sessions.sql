-- name: UpsertSession :one
-- Registers (or refreshes) the live session for a connection. conn_id is the
-- stable per-connection key, so a reconnect under the same conn_id resolves to
-- the same session row and refreshes its heartbeat rather than duplicating it.
-- A member may hold several sessions (one per live connection) across different
-- conn_ids; presence treats a member as present while any recent session row
-- exists. The (home, member) pair is captured so presence and the reaper stay
-- home-scoped without a join.
INSERT INTO sessions (member_id, home_number, conn_id)
VALUES ($1, $2, $3)
ON CONFLICT (conn_id)
DO UPDATE SET member_id = EXCLUDED.member_id,
              home_number = EXCLUDED.home_number,
              last_heartbeat_at = now()
RETURNING id, member_id, home_number, conn_id, connected_at, last_heartbeat_at;

-- name: TouchSession :one
-- Records a heartbeat for a live connection by bumping last_heartbeat_at to
-- now(). Returns the touched row so the caller can confirm the conn existed
-- (zero rows => the session was already reaped/disconnected).
UPDATE sessions
SET last_heartbeat_at = now()
WHERE conn_id = $1
RETURNING id, member_id, home_number, conn_id, connected_at, last_heartbeat_at;

-- name: DeleteSession :one
-- Removes the session for a connection on disconnect, returning the deleted
-- row so the caller knows which home's presence set changed (and must be
-- rebroadcast). Zero rows => nothing to do (already gone).
DELETE FROM sessions
WHERE conn_id = $1
RETURNING id, member_id, home_number, conn_id, connected_at, last_heartbeat_at;

-- name: ReapStaleSessions :many
-- Deletes every session whose heartbeat is older than the cutoff and returns
-- the deleted rows. The caller derives the set of affected homes from the
-- result and rebroadcasts "who's home" for each. Driving the cutoff from the
-- caller (rather than now() - interval in SQL) keeps the timeout policy in the
-- service and makes the reaper testable with an injected clock.
DELETE FROM sessions
WHERE last_heartbeat_at < $1
RETURNING id, member_id, home_number, conn_id, connected_at, last_heartbeat_at;

-- name: ListPresentMembers :many
-- Returns the DISTINCT members of a home that currently have at least one live
-- session with a recent heartbeat (>= cutoff). This is the "who's home" set:
-- presence equals a live session, scoped strictly to the one home.
SELECT DISTINCT m.id, m.home_number, m.name, m.last_seen_at
FROM sessions s
JOIN members m ON m.id = s.member_id AND m.home_number = s.home_number
WHERE s.home_number = $1
  AND s.last_heartbeat_at >= $2
ORDER BY m.name;
