-- The recent events: the columns they are searched by, and the line as core
-- wrote it.
CREATE TABLE events (
	n           BIGINT PRIMARY KEY,   -- the order they were stored in
	instance    TEXT NOT NULL,
	seq         BIGINT NOT NULL,
	id          TEXT NOT NULL,
	time        BIGINT NOT NULL,
	type        TEXT NOT NULL,
	class       TEXT NOT NULL,
	activity    TEXT NOT NULL,
	outcome     TEXT NOT NULL,
	severity    TEXT NOT NULL,
	actor       TEXT NOT NULL,
	group_set   TEXT NOT NULL,        -- the actor's groups, in group_sets; '' for none
	plugin      TEXT NOT NULL,
	resource    TEXT NOT NULL,
	owner       TEXT NOT NULL,        -- the resource's, when it was written
	request_id  TEXT NOT NULL,
	trace_id    TEXT NOT NULL,
	correlation TEXT NOT NULL,
	session     TEXT NOT NULL,        -- these four are what a restriction hides
	credential  TEXT NOT NULL,
	ip          TEXT NOT NULL,
	user_agent  TEXT NOT NULL,
	hash        TEXT NOT NULL,
	chain       TEXT NOT NULL,        -- what is wrong with its place in the chain
	raw         BYTEA NOT NULL
);
CREATE UNIQUE INDEX events_seq ON events (instance, seq);
CREATE INDEX events_time ON events (time, n);
CREATE INDEX events_severity ON events (severity, time);
CREATE INDEX events_outcome ON events (outcome, time);
CREATE INDEX events_group_set ON events (group_set, time);
CREATE INDEX events_actor ON events (actor, time);
CREATE INDEX events_type ON events (type, time);
CREATE INDEX events_resource ON events (resource, time);
CREATE INDEX events_owner ON events (owner, time) WHERE owner <> '';
CREATE INDEX events_trace ON events (trace_id) WHERE trace_id <> '';
CREATE INDEX events_request ON events (request_id) WHERE request_id <> '';
CREATE INDEX events_correlation ON events (correlation) WHERE correlation <> '';

-- The groups of each group set. People share few sets, so what a group's
-- members did is found without a row for each group of each event.
CREATE TABLE group_sets (
	group_set TEXT NOT NULL,          -- a hash of its groups
	name      TEXT NOT NULL,
	PRIMARY KEY (group_set, name)
);
CREATE INDEX group_sets_name ON group_sets (name);

-- How far each instance's chain is read.
CREATE TABLE chains (
	instance  TEXT PRIMARY KEY,
	last_seq  BIGINT NOT NULL,
	last_hash TEXT NOT NULL,
	signed    BIGINT NOT NULL,        -- the last seq a verified checkpoint signs
	problems  BIGINT NOT NULL,
	events    BIGINT NOT NULL         -- how many the store has
);

-- One row, which each writer locks: events are then seen in the order of n,
-- and no reader passes one still being written.
CREATE TABLE state (
	one   BIGINT PRIMARY KEY,
	n     BIGINT NOT NULL,            -- the newest event's
	masks BIGINT NOT NULL,            -- raised when what restrictions hide changes
	holds TEXT NOT NULL               -- the holds table's content, as a hash
);
INSERT INTO state (one, n, masks, holds) VALUES (1, 0, 0, '');

-- The public keys of core's checkpoints.
CREATE TABLE public_keys (
	kid TEXT PRIMARY KEY,
	pem TEXT NOT NULL
);

-- A copy of core's active legal holds.
CREATE TABLE holds (
	id          TEXT PRIMARY KEY,
	created     BIGINT NOT NULL,
	reason      TEXT NOT NULL,
	actor       TEXT NOT NULL,
	resource    TEXT NOT NULL,
	type        TEXT NOT NULL,        -- a LIKE pattern
	correlation TEXT NOT NULL,
	from_time   BIGINT NOT NULL,
	to_time     BIGINT NOT NULL
);

CREATE TABLE restrictions (
	id          TEXT PRIMARY KEY,
	subject     TEXT NOT NULL,
	pseudonym   TEXT NOT NULL,
	cutoff      BIGINT NOT NULL,
	reason      TEXT NOT NULL,
	created     BIGINT NOT NULL,
	created_by  TEXT NOT NULL,
	lifted      BIGINT NOT NULL,
	lifted_by   TEXT NOT NULL,
	lift_reason TEXT NOT NULL,
	replaces    TEXT NOT NULL
);

-- The plugin's own keys: the one pseudonyms are made with.
CREATE TABLE keys (
	name  TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
