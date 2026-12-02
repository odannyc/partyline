-- name: AddContact :one
-- Inserts a new phonebook contact for the owning home and returns the stored
-- row (including the server-allocated id). Scoped by home_number: a contact
-- always belongs to exactly one home. The caller (HomeService) validates that
-- `number` is a valid 5-digit Home Number before reaching here.
INSERT INTO phonebook_contacts (home_number, name, number)
VALUES ($1, $2, $3)
RETURNING id, home_number, name, number;

-- name: ListContacts :many
-- Returns every contact saved by a home, newest first. The WHERE home_number
-- filter keeps the phonebook per-home: this query can never surface another
-- home's contacts, so the phonebook is never a global directory.
SELECT id, home_number, name, number
FROM phonebook_contacts
WHERE home_number = $1
ORDER BY created_at DESC;

-- name: UpdateContact :one
-- Edits an existing contact in place, matching on BOTH id AND home_number so a
-- home can only ever edit its own contacts (a mismatched home_number returns no
-- row -> ErrNotFound). Returns the updated row.
UPDATE phonebook_contacts
SET name = $3, number = $4
WHERE id = $1 AND home_number = $2
RETURNING id, home_number, name, number;

-- name: DeleteContact :one
-- Removes a contact, matching on BOTH id AND home_number so a home can only
-- delete its own contacts. Returns the deleted id so the caller can detect a
-- no-op (nothing matched -> ErrNotFound).
DELETE FROM phonebook_contacts
WHERE id = $1 AND home_number = $2
RETURNING id;
