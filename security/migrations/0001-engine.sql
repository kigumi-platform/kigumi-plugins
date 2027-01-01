-- The last public lists that were read: kev and epss.
CREATE TABLE lists (
	name       TEXT PRIMARY KEY,
	origin     TEXT NOT NULL,      -- the address or file it is from
	etag       TEXT NOT NULL,
	body       BYTEA NOT NULL,     -- gzipped
	entries    BIGINT NOT NULL,
	read_at    BIGINT NOT NULL,    -- when this one was read, 0 for never
	checked_at BIGINT NOT NULL,    -- when its source last said that it is the newest
	failed_at  BIGINT NOT NULL,    -- when reading a newer one last failed, 0 when the last try was good
	failure    TEXT NOT NULL
);

-- What each component, instance and resource runs, and how it stands.
CREATE TABLE entities (
	entity      TEXT PRIMARY KEY,
	parent      TEXT NOT NULL,   -- what an instance is of, or ''
	environment TEXT NOT NULL,   -- or ''
	owners      TEXT NOT NULL,   -- JSON
	folders     TEXT NOT NULL,   -- JSON: of Repositories, that are its own
	how         TEXT NOT NULL,   -- deployed, newest, or '' while no image is known
	uses        TEXT NOT NULL,   -- JSON
	message     TEXT NOT NULL,   -- why no image is known, or the last look failed
	since       TEXT NOT NULL,   -- JSON: from which day it runs what is from each place
	standing    TEXT NOT NULL,   -- JSON, '' before it was worked out
	looked_at   BIGINT NOT NULL, -- when that was last known to be so, 0 for never
	next_at     BIGINT NOT NULL,
	tries       BIGINT NOT NULL, -- failed ones since
	gone        BIGINT NOT NULL, -- 1 until every replica has seen it
	rev         BIGINT NOT NULL
);
CREATE INDEX entities_rev ON entities (rev);

-- The problems each entity has, as they are for it. What is known of a
-- vulnerability itself is in vulnerabilities.
CREATE TABLE problems (
	entity TEXT PRIMARY KEY,
	body   BYTEA NOT NULL,       -- gzipped JSON, the most urgent first
	rest   BYTEA NOT NULL        -- those after them that can wait or need no fix, which most requests leave out
);

-- What can have problems: an image by its digest, or an entity.
CREATE TABLE subjects (
	subject  TEXT PRIMARY KEY,
	num      BIGINT NOT NULL,  -- short, for the tables below
	answers  TEXT NOT NULL,    -- JSON: each source's scans, or why there are none
	asked    TEXT NOT NULL,    -- the sources that were asked, between commas
	related  TEXT NOT NULL,    -- JSON: an image's index and platforms, '' before they are known
	next_at  BIGINT NOT NULL,
	tries    BIGINT NOT NULL,
	used_at  BIGINT NOT NULL,  -- when it last mattered
	gone     BIGINT NOT NULL,
	rev      BIGINT NOT NULL
);
CREATE INDEX subjects_rev ON subjects (rev);
CREATE UNIQUE INDEX subjects_num ON subjects (num);

-- The problems a source knows of a subject.
CREATE TABLE findings (
	num    BIGINT NOT NULL,
	source TEXT NOT NULL,
	hash   TEXT NOT NULL,
	body   BYTEA NOT NULL,     -- gzipped JSON, without what vulnerabilities has
	PRIMARY KEY (num, source)
);

-- Where each problem was found, by each of its names.
CREATE TABLE found (
	id     TEXT NOT NULL,
	num    BIGINT NOT NULL,
	source TEXT NOT NULL,
	PRIMARY KEY (id, num, source)
);
CREATE INDEX found_num ON found (num, source);

-- What is told of a vulnerability, once.
CREATE TABLE vulnerabilities (
	id          TEXT PRIMARY KEY,
	title       TEXT NOT NULL,
	description TEXT NOT NULL,
	url         TEXT NOT NULL,
	scores      TEXT NOT NULL    -- JSON
);

-- Since when each problem is known in an image's repository or an entity.
CREATE TABLE clocks (
	place TEXT PRIMARY KEY,
	body  BYTEA NOT NULL         -- gzipped JSON
);

-- How each entity stood, a row for each day that changed it.
CREATE TABLE days (
	entity TEXT NOT NULL,
	day    TEXT NOT NULL,        -- in UTC; the last of the day
	counts TEXT NOT NULL,        -- JSON
	rev    BIGINT NOT NULL,
	PRIMARY KEY (entity, day)
);
CREATE INDEX days_rev ON days (rev);

-- The RiskAcceptances that are applied.
CREATE TABLE acceptances (
	ref  TEXT PRIMARY KEY,
	body TEXT NOT NULL           -- JSON
);

-- What teams were told. Without about, when somebody was last told on the topic.
CREATE TABLE told (
	recipient TEXT NOT NULL,
	topic     TEXT NOT NULL,
	about     TEXT NOT NULL,     -- an entity or RiskAcceptance, or ''
	what      BYTEA NOT NULL,    -- hashes of the problems, see packTold
	at        BIGINT NOT NULL,
	PRIMARY KEY (recipient, topic, about)
);

-- Counts up with each change, so replicas read only what is new.
CREATE TABLE revision (
	id  BIGINT PRIMARY KEY, -- 1
	rev BIGINT NOT NULL
);
INSERT INTO revision (id, rev) VALUES (1, 0);
