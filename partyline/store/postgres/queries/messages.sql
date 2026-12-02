-- name: AddMessage :one
-- Inserts exactly one recorded message into a home's inbox (Requirement 14.4).
-- from_home is NULL when the caller's origin is unknown/withheld. A freshly
-- inserted row is unplayed, which sets the home's message-waiting indicator
-- (Requirement 14.5). Returns the stored row (with its server-allocated id and
-- timestamp).
INSERT INTO messages (home_number, from_home, storage_path, played)
VALUES ($1, $2, $3, $4)
RETURNING id, home_number, from_home, storage_path, played, created_at;

-- name: ListMessages :many
-- Returns a home's inbox newest-first, scoped by home_number so one home can
-- never read another's messages. Used by the inbox panel (task 8.3).
SELECT id, home_number, from_home, storage_path, played, created_at
FROM messages
WHERE home_number = $1
ORDER BY created_at DESC;

-- name: GetMessage :one
-- Returns a single message matched on BOTH id and home_number so a home can
-- only reach its own messages; no row -> ErrNotFound. Used by play (task 8.3).
SELECT id, home_number, from_home, storage_path, played, created_at
FROM messages
WHERE id = $1 AND home_number = $2;

-- name: MarkMessagePlayed :one
-- Marks a message played, matched on BOTH id and home_number. Used by play
-- (task 8.3) so the message-waiting indicator clears once all are played.
UPDATE messages
SET played = true
WHERE id = $1 AND home_number = $2
RETURNING id, home_number, from_home, storage_path, played, created_at;

-- name: DeleteMessage :one
-- Deletes a message matched on BOTH id and home_number so a home can only
-- delete its own; returns the deleted row (no row -> ErrNotFound). Used by
-- delete (task 8.3).
DELETE FROM messages
WHERE id = $1 AND home_number = $2
RETURNING id, home_number, from_home, storage_path, played, created_at;

-- name: CountUnplayedMessages :one
-- Counts a home's unplayed messages. The message-waiting indicator is SET while
-- this is > 0 (Requirement 14.5, 15.4) and CLEARED when it reaches 0 (15.5).
SELECT count(*)
FROM messages
WHERE home_number = $1 AND played = false;
