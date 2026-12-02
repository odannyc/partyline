-- name: GetLine :one
-- Fetches a home's single line row. Zero rows => the line has never been
-- written; the store maps that to ErrNotFound and the service treats an absent
-- line as Idle (a home that has never placed or received a call is free).
SELECT home_number, state, peer_home, room_name, updated_at
FROM lines
WHERE home_number = $1;

-- name: SaveLine :exec
-- Upserts a home's single line row. There is exactly one line per home, so the
-- home_number primary key makes this a natural upsert: the first SaveLine for a
-- home inserts the row, and every later transition updates it in place. peer_home
-- is nullable (free/busy lines have no peer); room_name defaults to '' when there
-- is no LiveKit room. updated_at is bumped to now() on every write so the row
-- reflects the latest transition time.
INSERT INTO lines (home_number, state, peer_home, room_name, updated_at)
VALUES ($1, $2, $3, $4, now())
ON CONFLICT (home_number)
DO UPDATE SET state = EXCLUDED.state,
              peer_home = EXCLUDED.peer_home,
              room_name = EXCLUDED.room_name,
              updated_at = now();

-- name: ListNonIdleLines :many
-- Lists every line that is not Idle (Dialing, Ringing, Active, Busy). The call
-- liveness sweep (PR-E7) walks these to end calls whose participants no longer
-- have a live presence session, including lines stranded by a backend restart.
-- state is stored as the LineState string, so Idle is the literal 'Idle'.
SELECT home_number, state, peer_home, room_name, updated_at
FROM lines
WHERE state <> 'Idle'
ORDER BY home_number;
