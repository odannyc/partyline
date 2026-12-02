-- name: SaveGreeting :one
-- Upserts a home's single outgoing greeting. home_number is the PRIMARY KEY, so
-- a home that already has a greeting has its row REPLACED in place (new id,
-- path, content type, and timestamp), keeping exactly one active greeting per
-- home (Requirement 13.2, 13.3). Returns the stored row.
INSERT INTO greetings (home_number, storage_path, content_type)
VALUES ($1, $2, $3)
ON CONFLICT (home_number) DO UPDATE
SET id = gen_random_uuid(),
    storage_path = EXCLUDED.storage_path,
    content_type = EXCLUDED.content_type,
    created_at = now()
RETURNING id, home_number, storage_path, content_type, created_at;

-- name: GetGreeting :one
-- Returns a home's active greeting, or no row (-> ErrNotFound) when the home
-- has never recorded one.
SELECT id, home_number, storage_path, content_type, created_at
FROM greetings
WHERE home_number = $1;

-- name: DeleteGreeting :one
-- Removes a home's custom greeting so callers hear the default prompt again
-- (PR-H1). Returns the deleted row so the caller can remove its audio file;
-- no row (-> ErrNotFound) when the home already uses the default.
DELETE FROM greetings
WHERE home_number = $1
RETURNING id, home_number, storage_path, content_type, created_at;
