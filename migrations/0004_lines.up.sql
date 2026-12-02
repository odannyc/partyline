-- lines is the single shared telephony channel of each home: exactly one row
-- per home (home_number is the primary key AND a foreign key to homes). The
-- line's state is one of the five call-machine states (Idle, Ringing, Dialing,
-- Active, Busy); peer_home records the other end of a call (nullable when the
-- line is free or busy), and room_name holds the LiveKit room while a call is
-- being set up or is live (empty/NULL when Idle/Busy).
--
-- Keeping one row per home with the home as the key makes "the line" a direct,
-- collision-free upsert target: GetLine reads it (defaulting to Idle when no
-- row exists yet) and SaveLine writes it, so the single-line-per-home invariant
-- is structural rather than enforced in application code.
CREATE TABLE lines (
    home_number INTEGER PRIMARY KEY REFERENCES homes (home_number),
    state       TEXT NOT NULL,
    peer_home   INTEGER REFERENCES homes (home_number),
    room_name   TEXT NOT NULL DEFAULT '',
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
