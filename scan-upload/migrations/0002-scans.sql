-- The newest scan of each image and entity by each tool. A tool can have
-- several of one, told apart by category and folder.
CREATE TABLE scans (
	subject     TEXT NOT NULL, -- as in sboms
	id          TEXT NOT NULL, -- of tool, category and path
	place       TEXT NOT NULL, -- as in sboms
	tool        TEXT NOT NULL, -- in lower case
	category    TEXT NOT NULL,
	path        TEXT NOT NULL,
	contents    BYTEA NOT NULL,  -- findings.Item as gzipped JSON
	size        BIGINT NOT NULL, -- of contents
	findings    BIGINT NOT NULL,
	sent_by     TEXT NOT NULL,
	sent_at     BIGINT NOT NULL,
	observed_at BIGINT NOT NULL, -- when it was scanned
	asked_at    BIGINT NOT NULL,
	PRIMARY KEY (subject, id)
);
CREATE INDEX scans_place ON scans (place);
