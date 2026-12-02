-- Reverse 0010: drop the optional home display name.
ALTER TABLE homes DROP COLUMN IF EXISTS name;
