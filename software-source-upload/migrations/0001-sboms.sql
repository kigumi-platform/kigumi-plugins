-- The newest software list of each image and entity that was sent one.
CREATE TABLE sboms (
	subject  TEXT PRIMARY KEY, -- host/path@sha256:... or kind:namespace/name
	place    TEXT NOT NULL,    -- the image without its digest, or the entity: what shares one part of the room
	contents BYTEA NOT NULL,   -- software.Contents as gzipped JSON
	size     BIGINT NOT NULL,  -- of contents
	sent_by  TEXT NOT NULL,
	sent_at  BIGINT NOT NULL,
	asked_at BIGINT NOT NULL   -- the day it was last asked about
);
CREATE INDEX sboms_place ON sboms (place);
