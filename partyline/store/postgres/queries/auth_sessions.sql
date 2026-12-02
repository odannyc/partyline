-- name: InsertAuthSession :one
-- Inserts a new authenticated Home Session (Requirement 18.1, 18.2). Only the
-- token hash is stored (never the plaintext); home_number is the authenticating
-- subject and member_name is remembered, non-authenticating convenience data
-- (NULL/"" until the member provides one). expires_at is an absolute expiry.
-- Each call inserts an INDEPENDENT row so two browsers on the same home hold
-- two separate sessions (Requirement 18.9). Returns the stored row (with its
-- server-allocated id and created_at).
INSERT INTO auth_sessions (home_number, member_name, token_hash, expires_at)
VALUES ($1, $2, $3, $4)
RETURNING id, home_number, member_name, token_hash, created_at, expires_at;

-- name: GetAuthSessionByHash :one
-- Looks up a session by its token hash (Requirement 18.3). The service checks
-- the returned expires_at and fails closed (and cleans up) on an expired row;
-- a missing row -> ErrNotFound (unknown/revoked token).
SELECT id, home_number, member_name, token_hash, created_at, expires_at
FROM auth_sessions
WHERE token_hash = $1;

-- name: UpdateAuthSessionNameByHash :one
-- Updates the remembered member name on the session for a token hash
-- (Requirement 18.10), affecting that ONE session only (no re-authentication,
-- no effect on other sessions of the same home). Returns the updated row; a
-- missing row -> ErrNotFound.
UPDATE auth_sessions
SET member_name = $2
WHERE token_hash = $1
RETURNING id, home_number, member_name, token_hash, created_at, expires_at;

-- name: DeleteAuthSessionByHash :exec
-- Deletes the session for a token hash: used for both Leave Home / logout
-- (Requirement 18.6) and the opportunistic cleanup of an expired row
-- (Requirement 18.3). Deleting a missing/foreign hash is a no-op, so revoking
-- an unknown token is idempotent and revoking one browser's session leaves
-- every other session of the same home untouched (Requirement 18.9).
DELETE FROM auth_sessions
WHERE token_hash = $1;

-- name: DeleteAuthSessionsForHomeExcept :exec
-- Revokes every login session of a home except the one whose token hash is
-- kept (PR-H4 rekey): the browser that changed the key stays logged in, every
-- other browser of the home must log in again with the new key.
DELETE FROM auth_sessions
WHERE home_number = $1
  AND token_hash <> $2;
