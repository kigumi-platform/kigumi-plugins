-- What plugins observe about entities (entity-status.v1), so every replica
-- of the catalog shows what any of them was told.
CREATE TABLE statuses (
	entity     TEXT NOT NULL, -- an entity ref, lowercase
	plugin     TEXT NOT NULL, -- the one that reports
	conditions TEXT NOT NULL, -- JSON
	updated    BIGINT NOT NULL,
	print      TEXT NOT NULL, -- of the entity it was reported against
	PRIMARY KEY (entity, plugin)
);

-- The entities each replica serves, as one hash, so that changes are told
-- once all of them have them.
CREATE TABLE indexes (
	replica TEXT PRIMARY KEY,
	hash    TEXT NOT NULL,
	seen    BIGINT NOT NULL
);

-- The entities whose changes were told last.
CREATE TABLE told (
	one  BIGINT PRIMARY KEY CHECK (one = 1),
	hash TEXT NOT NULL
);
