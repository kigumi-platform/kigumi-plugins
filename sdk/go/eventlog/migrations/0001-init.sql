CREATE TABLE eventlog_events (
	seq     BIGINT PRIMARY KEY,
	id      TEXT NOT NULL,
	type    TEXT NOT NULL,
	source  TEXT NOT NULL,
	subject TEXT NOT NULL,
	time    BIGINT NOT NULL,
	data    TEXT NOT NULL, -- JSON
	sent_as TEXT NOT NULL, -- Event.Key
	origin  TEXT NOT NULL,
	sender  TEXT NOT NULL,
	size    BIGINT NOT NULL
);
CREATE UNIQUE INDEX eventlog_events_sent_as ON eventlog_events (sent_as) WHERE sent_as <> '';
CREATE INDEX eventlog_events_origin ON eventlog_events (origin) WHERE origin <> '';

-- One row, which each writer locks: events are then seen in the order of
-- their numbers, and no reader passes one still being written.
CREATE TABLE eventlog_state (
	one       BIGINT PRIMARY KEY,
	seq       BIGINT NOT NULL, -- the newest event's
	gone      BIGINT NOT NULL, -- the newest dropped; a cursor before it is gone
	published BIGINT NOT NULL, -- the newest core took
	bytes     BIGINT NOT NULL  -- about what the events take
);
INSERT INTO eventlog_state (one, seq, gone, published, bytes) VALUES (1, 0, 0, 0, 0);

CREATE TABLE eventlog_senders (
	sender TEXT PRIMARY KEY,
	bytes  BIGINT NOT NULL
);
