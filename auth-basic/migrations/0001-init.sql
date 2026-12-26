CREATE TABLE users (
	username      TEXT PRIMARY KEY,
	password_hash TEXT NOT NULL,   -- bcrypt
	in_groups     TEXT NOT NULL,   -- JSON
	created       BIGINT NOT NULL
);

-- The key password fingerprints are made with ('session'), the same for
-- every replica. Another one ends every session.
CREATE TABLE keys (
	name  TEXT PRIMARY KEY,
	value TEXT NOT NULL            -- base64
);
