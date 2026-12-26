-- Each person's starred entities. A star outlives the entity and the
-- person's access to it: what is shown is only what they may read now.
CREATE TABLE stars (
	person  TEXT NOT NULL, -- a user ref
	entity  TEXT NOT NULL, -- an entity ref, lowercase
	starred BIGINT NOT NULL,
	PRIMARY KEY (person, entity)
);
