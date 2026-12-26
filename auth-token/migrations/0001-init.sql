-- API tokens: never the token itself, only its keyed hash.
CREATE TABLE tokens (
	id        TEXT PRIMARY KEY,
	owner     TEXT NOT NULL,          -- user or service account ref
	maker     TEXT NOT NULL,          -- user ref, '' when unknown
	hash      TEXT NOT NULL UNIQUE,   -- HMAC-SHA256 under key_id
	key_id    TEXT NOT NULL,
	issuer    TEXT NOT NULL,          -- of an exchanged token, else ''
	created   BIGINT NOT NULL,
	expires   BIGINT NOT NULL,
	ended     BIGINT NOT NULL,        -- 0 while not ended
	used      BIGINT NOT NULL,        -- last use, 0 for never
	used_from TEXT NOT NULL,          -- JSON: client, '' for unknown
	record    TEXT NOT NULL           -- JSON: record
);
CREATE INDEX tokens_owner ON tokens (owner);
CREATE INDEX tokens_maker ON tokens (maker);
CREATE INDEX tokens_expires ON tokens (ended, expires);

-- Changes to tokens wait for this row, so two replicas can't both give
-- someone their last allowed token.
CREATE TABLE locks (
	name TEXT PRIMARY KEY,
	n    BIGINT NOT NULL
);
INSERT INTO locks (name, n) VALUES ('tokens', 0);
