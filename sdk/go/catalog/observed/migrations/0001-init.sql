-- The last condition one replica saw of an entity, for every replica to
-- report the same.
CREATE TABLE observed (
	ref   TEXT PRIMARY KEY, -- kind:namespace/name
	value TEXT NOT NULL     -- JSON, one condition
);
