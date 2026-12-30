-- How each entity stood, a row for each day that changed it.
CREATE TABLE history (
	entity TEXT NOT NULL,
	day    TEXT NOT NULL,   -- in UTC; the last state of the day
	state  TEXT NOT NULL,
	rev    BIGINT NOT NULL,
	PRIMARY KEY (entity, day)
);
CREATE INDEX history_rev ON history (rev);
