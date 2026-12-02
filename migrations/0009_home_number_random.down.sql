-- Reverse 0009: drop the range check and restore the IDENTITY allocation.
--
-- This is a best-effort restore. A perfect round-trip to the original
-- GENERATED ALWAYS AS IDENTITY (START WITH 10000) is not clean once rows exist
-- with application-chosen (possibly non-contiguous) numbers, so we re-add the
-- identity and then advance its internal sequence past the largest existing
-- number. This keeps any future database-allocated number from colliding with
-- an already-present row. Pre-existing rows keep their numbers.
ALTER TABLE homes DROP CONSTRAINT IF EXISTS homes_home_number_range;

ALTER TABLE homes
    ALTER COLUMN home_number ADD GENERATED ALWAYS AS IDENTITY (START WITH 10000);

-- Advance the freshly-added identity sequence past the current max so the next
-- generated number does not clash with an existing row. COALESCE guards the
-- empty-table case (no rows -> leave the sequence at its START WITH value).
SELECT setval(
    pg_get_serial_sequence('homes', 'home_number'),
    (SELECT COALESCE(max(home_number), 9999) FROM homes),
    true
);
