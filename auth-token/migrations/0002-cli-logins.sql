-- Command-line sign-ins waiting for their person, or approved and waiting
-- for their tool. What finishes or approves one is kept only as a hash.
CREATE TABLE cli_logins (
	id      TEXT PRIMARY KEY,   -- sha256 of the login's id
	address TEXT NOT NULL,      -- that started it, '' for unknown; an IPv6 one's /64
	expires BIGINT NOT NULL,
	record  TEXT NOT NULL       -- JSON: login
);
CREATE INDEX cli_logins_expires ON cli_logins (expires);

-- Wrong user codes people entered lately.
CREATE TABLE cli_login_fails (
	person TEXT NOT NULL,       -- user ref
	at     BIGINT NOT NULL
);
CREATE INDEX cli_login_fails_person ON cli_login_fails (person, at);
