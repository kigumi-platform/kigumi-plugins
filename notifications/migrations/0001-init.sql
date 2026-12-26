-- Each person's inbox. A newer item takes the place of one about the same
-- thing.
CREATE TABLE inbox (
	id     TEXT PRIMARY KEY,
	person TEXT NOT NULL,
	seq    BIGINT NOT NULL,   -- newer is higher
	at     BIGINT NOT NULL,
	unread BIGINT NOT NULL,   -- 0 or 1
	thing  TEXT NOT NULL,     -- sender, topic and dedupe key; '' without a key
	note   TEXT NOT NULL      -- JSON
);
CREATE INDEX inbox_person ON inbox (person, seq);
CREATE INDEX inbox_at ON inbox (at);

-- What went out on each other channel, or waits to, or was held back.
CREATE TABLE deliveries (
	id           TEXT PRIMARY KEY,
	seq          BIGINT NOT NULL,
	channel      TEXT NOT NULL,
	recipient    TEXT NOT NULL,
	notification TEXT NOT NULL,
	status       TEXT NOT NULL,
	created      BIGINT NOT NULL,
	updated      BIGINT NOT NULL,
	next         BIGINT NOT NULL, -- when a waiting one is tried; 0 for now
	delivery     TEXT NOT NULL    -- JSON
);
CREATE INDEX deliveries_seq ON deliveries (seq);
CREATE INDEX deliveries_recipient ON deliveries (recipient, seq);
CREATE INDEX deliveries_waiting ON deliveries (next) WHERE status = 'pending';
CREATE INDEX deliveries_channel ON deliveries (channel, status, created);

-- People's choices.
CREATE TABLE preferences (
	person  TEXT PRIMARY KEY,
	choices TEXT NOT NULL -- JSON
);

CREATE TABLE silences (
	id      TEXT PRIMARY KEY,
	created BIGINT NOT NULL,
	ends    BIGINT NOT NULL,
	silence TEXT NOT NULL -- JSON
);
CREATE INDEX silences_ends ON silences (ends);

-- The problems platform health saw and told of (store.Mirror).
CREATE TABLE platform_health (
	name  TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE numbers (
	name TEXT PRIMARY KEY,
	last BIGINT NOT NULL
);
INSERT INTO numbers (name, last) VALUES ('inbox', 0), ('deliveries', 0);
