-- homes is the registry of virtual households. The home_number is allocated by
-- a Postgres IDENTITY column (no counter table, no custom allocation logic):
-- GENERATED ALWAYS AS IDENTITY starting at 10000 guarantees unique, monotonic,
-- collision-safe 5-digit numbers under concurrent inserts.
--
-- key_hash is nullable at this step (task 1.2 allocates the number only); the
-- house-key hash is populated in task 2.1. It stores a bcrypt/argon2 hash of the
-- 8-digit house key and never the plaintext.
CREATE TABLE homes (
    home_number INTEGER GENERATED ALWAYS AS IDENTITY (START WITH 10000) PRIMARY KEY,
    key_hash    BYTEA,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
