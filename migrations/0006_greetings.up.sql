-- greetings holds a home's single outgoing answering-machine greeting. A home
-- has AT MOST ONE active greeting (the design's "HOME ||--o| GREETING" one-to-
-- zero-or-one relationship): home_number is the PRIMARY KEY, so saving a new
-- greeting UPSERTS the row and replaces the previous metadata rather than
-- accumulating rows (Requirement 13.2, 13.3). The audio itself lives on the
-- storage volume; only its path + content type are recorded here.
--
-- storage_path is an opaque key into the storage volume (returned by the
-- storage adapter), and content_type is the validated audio MIME type the clip
-- was recorded with. The id is a server-allocated UUID so a greeting is
-- addressable independently of its home.
CREATE TABLE greetings (
    id           UUID NOT NULL DEFAULT gen_random_uuid(),
    home_number  INTEGER NOT NULL PRIMARY KEY REFERENCES homes (home_number),
    storage_path TEXT NOT NULL,
    content_type TEXT NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
