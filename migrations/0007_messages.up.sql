-- messages holds the answering-machine inbox: one row per recorded caller
-- clip captured via LiveKit egress on ring-out (Requirement 14.4). A home has
-- MANY messages (the design's "HOME ||--o{ MESSAGE" one-to-many), so unlike
-- greetings this table accumulates rows rather than upserting. The message
-- audio lives on the storage volume; only its path + metadata are recorded
-- here.
--
-- from_home is the caller's home number when known, and NULL when the origin is
-- unknown/withheld. played drives the message-waiting indicator: a home's
-- indicator is SET while at least one row has played = false (Requirement 14.5,
-- 15.4) and CLEARED once none remain (15.5). The id is a server-allocated UUID
-- so a message is addressable independently of its home (used by play/delete in
-- task 8.3).
CREATE TABLE messages (
    id           UUID NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    home_number  INTEGER NOT NULL REFERENCES homes (home_number),
    from_home    INTEGER,
    storage_path TEXT NOT NULL,
    played       BOOLEAN NOT NULL DEFAULT false,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Reads list a home's inbox newest-first and the indicator counts unplayed
-- messages, both scoped by home_number; index it so those stay cheap.
CREATE INDEX messages_home_number_created_at_idx
    ON messages (home_number, created_at DESC);
