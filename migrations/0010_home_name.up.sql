-- PR-G7 / D-PR-G7: a home has an optional display name, chosen on the
-- create-home screen and shown in the home header and as caller ID on an
-- incoming ring. It is NULLABLE: homes created before this change (and API
-- clients / the demo seed that create a home without a name) have no name and
-- show only their number. Length (1..50 characters after trimming) is enforced
-- in the application layer (models.ValidHomeName), counted in characters rather
-- than bytes, so no CHECK constraint is added here.
ALTER TABLE homes ADD COLUMN name TEXT;
