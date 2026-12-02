-- members are the people present in a home, identified by a freeform name
-- scoped to that home. There is no per-member password: identity is just the
-- pair (home_number, name). That pair is the identity key for RETURNING
-- members, so a UNIQUE constraint on (home_number, name) lets us upsert — the
-- first time a name appears it creates a row, and a later entry with the same
-- name resolves to the same member.
--
-- The id is a server-allocated UUID (gen_random_uuid, from pgcrypto/pg13+
-- built-in) so members are addressable independently of their name.
CREATE TABLE members (
    id           UUID NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    home_number  INTEGER NOT NULL REFERENCES homes (home_number),
    name         TEXT NOT NULL,
    last_seen_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (home_number, name)
);

CREATE INDEX members_home_number_idx ON members (home_number);
