-- What software images contain, as their SBOMs in the registries tell.
CREATE TABLE software_images (
	image    TEXT PRIMARY KEY, -- host/path@sha256:...
	reason   TEXT NOT NULL,    -- why it can't be told, '' when it can
	contents BYTEA NOT NULL,   -- software.Contents as gzipped JSON, empty when it can't be told
	first_at BIGINT NOT NULL,  -- when the image was first asked about
	read_at  BIGINT NOT NULL,  -- when its registry last answered
	asked_at BIGINT NOT NULL   -- the day it was last asked about
);
CREATE INDEX software_images_asked ON software_images (asked_at);
