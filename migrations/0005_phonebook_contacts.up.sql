-- phonebook_contacts is a home's private set of saved contacts, each mapping a
-- freeform name to a target 5-digit Home Number. The phonebook is scoped to its
-- owning home (home_number) and is never a global directory: every query is
-- filtered by home_number so one home can never see another's contacts.
--
-- The target `number` is a plain INTEGER, not a foreign key: a contact may be
-- saved for a number whose home has not been created yet, and the "is this a
-- valid 5-digit Home Number?" rule (>= 10000) is enforced in the HomeService
-- (Requirement 6.6) rather than by a referential constraint. We do not add a
-- unique (home_number, name) constraint so a home may keep multiple contacts
-- with the same display name if it wishes.
--
-- The id is a server-allocated UUID (gen_random_uuid, from the pgcrypto/pg13+
-- built-in) so contacts are addressable (for edit/delete) independently of
-- their name or target number.
CREATE TABLE phonebook_contacts (
    id          UUID NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    home_number INTEGER NOT NULL REFERENCES homes (home_number),
    name        TEXT NOT NULL,
    number      INTEGER NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Phonebook listings fan out per owning home.
CREATE INDEX phonebook_contacts_home_number_idx ON phonebook_contacts (home_number);
