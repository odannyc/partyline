-- auth_sessions holds the authenticated Home Session that survives a browser
-- reload (Requirement 18). It is DISTINCT from the `sessions` table: `sessions`
-- tracks live WebSocket connections for presence ("who's home"), whereas
-- auth_sessions is the durable login token a browser presents on every request
-- to prove it is logged in to a Home without re-entering the House Key.
--
-- Authentication is scoped to a HOME, not a Member, per the shared House Key
-- model: home_number is the authenticating subject. member_name is remembered,
-- non-authenticating convenience data (so a reload restores the typed name) and
-- is NULLABLE — it is "" / NULL until the member provides a name and never
-- grants or widens access.
--
-- Only a SHA-256 hash of the opaque token is persisted (token_hash), mirroring
-- the hash-only posture of the House Key: the plaintext token is returned to
-- the browser exactly once at issue and is never stored or logged. Lookups are
-- by hash. expires_at is an absolute expiry; a row at or past it resolves as
-- invalid and is cleaned up opportunistically.
--
-- The id is a server-allocated UUID so a session is addressable independently
-- of its token hash. Each issue inserts an INDEPENDENT row, so two browsers on
-- the same home hold two separate rows: revoking or expiring one never affects
-- the other (Requirement 18.9).
CREATE TABLE auth_sessions (
    id          UUID NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    home_number INTEGER NOT NULL REFERENCES homes (home_number),
    member_name TEXT,
    token_hash  BYTEA NOT NULL UNIQUE,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at  TIMESTAMPTZ NOT NULL
);

-- Resolve/update/delete all address a session by its token hash, so index it
-- (the UNIQUE constraint already provides this, but the intent is explicit).
CREATE INDEX auth_sessions_home_number_idx ON auth_sessions (home_number);
