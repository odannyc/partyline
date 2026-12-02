-- sessions track a member's live WebSocket connection so presence ("who's
-- home") can be derived from real connectivity rather than a stored flag. A
-- member is present iff at least one session row exists whose last_heartbeat_at
-- is recent (the PresenceService reaper deletes stale rows). conn_id is the
-- stable identifier the WebSocket hub assigns to a single live connection and
-- is the natural key the touch/delete operations address, so it is UNIQUE.
--
-- The id is a server-allocated UUID (gen_random_uuid, from the pgcrypto/pg13+
-- built-in) so sessions are addressable independently of their conn_id.
CREATE TABLE sessions (
    id                UUID NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    member_id         UUID NOT NULL REFERENCES members (id) ON DELETE CASCADE,
    home_number       INTEGER NOT NULL REFERENCES homes (home_number),
    conn_id           TEXT NOT NULL UNIQUE,
    connected_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_heartbeat_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Presence queries fan out per home, and the reaper scans by heartbeat age.
CREATE INDEX sessions_home_number_idx ON sessions (home_number);
CREATE INDEX sessions_last_heartbeat_at_idx ON sessions (last_heartbeat_at);
