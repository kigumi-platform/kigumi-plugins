-- What every replica of the plugin has to know for a short while, such as a
-- sign-in under way or a token that was used. key is a sha256: some keys are
-- secrets a browser holds.
CREATE TABLE short_lived (
	kind  TEXT NOT NULL,
	key   TEXT NOT NULL,
	value TEXT NOT NULL,
	until BIGINT NOT NULL,
	PRIMARY KEY (kind, key)
);
CREATE INDEX short_lived_until ON short_lived (kind, until);
