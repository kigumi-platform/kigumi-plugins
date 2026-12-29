-- How each entity does on each Scorecard now.
CREATE TABLE results (
	scorecard   TEXT NOT NULL, -- refs
	entity      TEXT NOT NULL,
	state       TEXT NOT NULL, -- rated, notEnoughData or notApplicable
	level_id    TEXT NOT NULL, -- '' below the first
	score       BIGINT NOT NULL, -- -1 while no check is known
	checks      TEXT NOT NULL, -- JSON
	rule        TEXT NOT NULL, -- a hash of what the entity was measured by
	entity_hash TEXT NOT NULL,
	since       BIGINT NOT NULL,
	PRIMARY KEY (scorecard, entity)
);
CREATE INDEX results_entity ON results (entity);

-- Each time one changed.
CREATE TABLE changes (
	scorecard TEXT NOT NULL,
	entity    TEXT NOT NULL,
	at        BIGINT NOT NULL,
	reason    TEXT NOT NULL, -- scorecard, entity or fact
	was_state TEXT NOT NULL,
	was_level TEXT NOT NULL,
	was_score BIGINT NOT NULL,
	state     TEXT NOT NULL,
	level_id  TEXT NOT NULL,
	score     BIGINT NOT NULL,
	PRIMARY KEY (scorecard, entity, at)
);
CREATE INDEX changes_at ON changes (at);

-- How many entities were at each level at the end of each day.
CREATE TABLE totals (
	scorecard TEXT NOT NULL,
	day       TEXT NOT NULL, -- 2026-06-01, in kigumi's time zone
	state     TEXT NOT NULL,
	level_id  TEXT NOT NULL,
	entities  BIGINT NOT NULL,
	PRIMARY KEY (scorecard, day, state, level_id)
);

-- When each Scorecard was last applied to the whole catalog.
CREATE TABLE sweeps (
	scorecard TEXT NOT NULL PRIMARY KEY,
	rule      TEXT NOT NULL,
	at        BIGINT NOT NULL
);

-- The last value of each fact that was read, for while its plugin is away.
CREATE TABLE facts (
	entity      TEXT NOT NULL,
	name        TEXT NOT NULL,
	plugin      TEXT NOT NULL,
	value       TEXT NOT NULL, -- JSON
	observed_at BIGINT NOT NULL,
	url         TEXT NOT NULL,
	PRIMARY KEY (entity, name, plugin)
);
CREATE INDEX facts_observed ON facts (observed_at);

-- What each plugin last said it offers.
CREATE TABLE sources (
	plugin TEXT NOT NULL PRIMARY KEY,
	facts  TEXT NOT NULL -- JSON
);
