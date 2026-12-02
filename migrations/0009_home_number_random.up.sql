-- PR-2 / D-PR-2: Home Numbers become application-allocated RANDOM 5-digit
-- integers instead of a Postgres IDENTITY sequence, so they are not guessable
-- or enumerable. The primary key stays on home_number, giving the UNIQUE
-- constraint the application's bounded collision-retry loop relies on.
--
-- DROP IDENTITY IF EXISTS turns home_number into a plain INTEGER the caller
-- supplies on INSERT. Existing rows keep their current numbers and stay valid.
ALTER TABLE homes ALTER COLUMN home_number DROP IDENTITY IF EXISTS;

-- Bound the column to the valid 5-digit range [10000, 99999]. This matches
-- HomeNumber.Valid() and is cheap; it does not reject existing seeded rows
-- (10000, 10001) which already sit inside the range.
ALTER TABLE homes
    ADD CONSTRAINT homes_home_number_range
    CHECK (home_number BETWEEN 10000 AND 99999);
