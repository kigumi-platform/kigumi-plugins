-- Entities whose level dropped, until their owner is told.
CREATE TABLE notices (
	scorecard TEXT NOT NULL, -- refs
	entity    TEXT NOT NULL,
	owner     TEXT NOT NULL,
	was_level TEXT NOT NULL, -- the id of the level it was at before
	reason    TEXT NOT NULL, -- scorecard, entity or fact
	first_at  BIGINT NOT NULL,
	last_at   BIGINT NOT NULL,
	PRIMARY KEY (scorecard, entity)
);

-- Which dates that come near someone was told of, so nobody is told twice.
CREATE TABLE told (
	what      TEXT NOT NULL,
	recipient TEXT NOT NULL,
	at        BIGINT NOT NULL,
	PRIMARY KEY (what, recipient)
);
