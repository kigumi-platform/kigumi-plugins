-- What was told of each entity, so that the replica that tells next, after
-- one died too, tells exactly what is missing. told.seq counts the tellings.
CREATE TABLE told_entities (
	ref       TEXT PRIMARY KEY,
	print     TEXT NOT NULL, -- of the entity as it was then
	kind_name TEXT NOT NULL  -- as entities spell it, such as Component
);

ALTER TABLE told ADD COLUMN seq BIGINT NOT NULL DEFAULT 0;
