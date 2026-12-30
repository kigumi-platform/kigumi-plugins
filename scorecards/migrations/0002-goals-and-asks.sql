-- The goals with a match of their own that count the entity, by id, with a
-- space between.
ALTER TABLE results ADD COLUMN goals TEXT NOT NULL DEFAULT '';

-- The Scorecards someone asked to have applied again, until that is done.
CREATE TABLE asks (
	scorecard TEXT NOT NULL PRIMARY KEY,
	at        BIGINT NOT NULL
);
