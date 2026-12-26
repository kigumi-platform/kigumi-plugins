-- Which account at the provider (its sub) a kigumi user name belongs to.
CREATE TABLE subjects (
	person  TEXT PRIMARY KEY,
	subject TEXT NOT NULL,
	since   BIGINT NOT NULL
);

-- The sign-ins handed to core. handle is the session's externalId.
CREATE TABLE signins (
	handle  TEXT PRIMARY KEY,
	subject TEXT NOT NULL,
	sid     TEXT NOT NULL,   -- the provider's session, '' for none
	expires BIGINT NOT NULL,
	record  TEXT NOT NULL    -- JSON: signin
);
CREATE INDEX signins_subject ON signins (subject);
CREATE INDEX signins_sid ON signins (sid);
CREATE INDEX signins_expires ON signins (expires);

-- The refresh token of each user's latest sign-in, with lookup.
CREATE TABLE grants (
	person  TEXT PRIMARY KEY,
	subject TEXT NOT NULL,
	key_id  TEXT NOT NULL,   -- the key sealed is under
	sealed  BYTEA NOT NULL,  -- AES-256-GCM: nonce, then ciphertext
	record  TEXT NOT NULL,   -- JSON: what the provider said of the person
	updated BIGINT NOT NULL,
	claim   TEXT NOT NULL,   -- who is redeeming the token now, '' for no one
	claimed BIGINT NOT NULL  -- until when
);
