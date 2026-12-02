-- name: CreateHome :exec
-- Inserts a new home with an application-supplied, randomly-allocated
-- home_number (PR-2: numbers are no longer DB-allocated via an IDENTITY
-- sequence). The primary key's UNIQUE constraint rejects a collision, which the
-- HomeService's bounded retry loop handles by regenerating and retrying. name
-- is the optional display name (PR-G7); NULL for an unnamed home.
INSERT INTO homes (home_number, key_hash, name)
VALUES ($1, $2, $3);

-- name: GetHome :one
-- Fetches a home by its number.
SELECT home_number, key_hash, created_at, name
FROM homes
WHERE home_number = $1;

-- name: RenameHome :execrows
-- Sets a home's display name (PR-H4). The caller has already validated the
-- name (1..50 characters after trimming). Zero rows -> the home is unknown.
UPDATE homes
SET name = $2
WHERE home_number = $1;

-- name: UpdateHomeKeyHash :execrows
-- Replaces a home's house-key hash on rekey (PR-H4). Only the bcrypt hash of
-- the new key is stored. Runs in the same transaction as
-- DeleteAuthSessionsForHomeExcept. Zero rows -> the home is unknown.
UPDATE homes
SET key_hash = $2
WHERE home_number = $1;
