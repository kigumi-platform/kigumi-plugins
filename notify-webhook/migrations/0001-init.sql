-- Event subscriptions. A change to one's queue or deliveries locks its row.
CREATE TABLE subscriptions (
	ref       TEXT PRIMARY KEY,
	next      BIGINT NOT NULL, -- the next number, for the queue and the deliveries
	suspended BIGINT NOT NULL  -- as last seen: 0 or 1; -1 not seen yet
);

CREATE TABLE queued (
	subscription TEXT NOT NULL,
	seq          BIGINT NOT NULL,
	id           TEXT NOT NULL,
	at           BIGINT NOT NULL,
	event        TEXT NOT NULL, -- JSON; '' for a resync
	resync       TEXT NOT NULL, -- why, for a resync
	PRIMARY KEY (subscription, seq)
);

-- What became of each subscription's latest events, and its dead letters.
CREATE TABLE deliveries (
	subscription TEXT NOT NULL,
	seq          BIGINT NOT NULL,
	id           TEXT NOT NULL,
	at           BIGINT NOT NULL,
	record       TEXT NOT NULL, -- JSON
	exchange     TEXT NOT NULL, -- JSON; '' once no longer kept
	item         TEXT NOT NULL, -- JSON: a dead letter's, for Try again
	PRIMARY KEY (subscription, seq)
);
CREATE INDEX deliveries_dead ON deliveries (subscription) WHERE item <> '';

-- How far the plugin has heard kigumi's events, and what else it knows.
CREATE TABLE heard (
	name  TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
