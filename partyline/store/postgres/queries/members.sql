-- name: UpsertMember :one
-- Resolves the member identity for (home_number, name): the pair is the
-- identity key, so an INSERT that conflicts on it touches last_seen_at and
-- returns the existing row (a returning member), while a first-time name
-- inserts a fresh row (a new member). Either way exactly one member row is
-- returned for the pair.
INSERT INTO members (home_number, name)
VALUES ($1, $2)
ON CONFLICT (home_number, name)
DO UPDATE SET last_seen_at = now()
RETURNING id, home_number, name, last_seen_at;

-- name: ListMembers :many
-- Returns every member known for a home, most-recently-seen first.
SELECT id, home_number, name, last_seen_at
FROM members
WHERE home_number = $1
ORDER BY last_seen_at DESC;
