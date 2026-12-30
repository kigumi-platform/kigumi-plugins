-- The images each component, instance and resource runs.
CREATE TABLE entities (
	entity      TEXT PRIMARY KEY,
	parent      TEXT NOT NULL,   -- what an instance is of, or ''
	environment TEXT NOT NULL,   -- or ''
	how         TEXT NOT NULL,   -- deployed, newest, or '' while no image is known
	uses        TEXT NOT NULL,   -- JSON
	message     TEXT NOT NULL,   -- why no image is known, or the last look failed
	looked_at   BIGINT NOT NULL, -- when that was last known to be so, 0 for never
	next_at     BIGINT NOT NULL,
	tries       BIGINT NOT NULL, -- failed ones since
	gone        BIGINT NOT NULL, -- 1 until every replica has seen it
	rev         BIGINT NOT NULL
);
CREATE INDEX entities_rev ON entities (rev);

-- The software with dates in each image, by its digest.
CREATE TABLE images (
	image       TEXT PRIMARY KEY, -- ghcr.io/acme/receipts@sha256:...
	known       BIGINT NOT NULL,  -- 1 when its software is
	software    TEXT NOT NULL,    -- JSON
	parts       BIGINT NOT NULL,  -- all there are
	method      TEXT NOT NULL,
	tool        TEXT NOT NULL,
	observed_at BIGINT NOT NULL,
	reason      TEXT NOT NULL,    -- why it isn't known, or the last look failed
	message     TEXT NOT NULL,
	fingerprint TEXT NOT NULL,    -- of what the software was matched with
	first_at    BIGINT NOT NULL,
	next_at     BIGINT NOT NULL,
	tries       BIGINT NOT NULL,
	used_at     BIGINT NOT NULL,  -- when an entity last ran it
	gone        BIGINT NOT NULL,
	rev         BIGINT NOT NULL
);
CREATE INDEX images_rev ON images (rev);

-- Counts up with each change, so replicas read only what is new.
CREATE TABLE revision (
	id  BIGINT PRIMARY KEY, -- 1
	rev BIGINT NOT NULL
);
INSERT INTO revision (id, rev) VALUES (1, 0);
