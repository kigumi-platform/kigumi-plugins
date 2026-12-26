-- What each auth plugin last said of each user who signed in.
CREATE TABLE signins (
	person TEXT NOT NULL, -- the user's name
	plugin TEXT NOT NULL,
	at     BIGINT NOT NULL,
	said   TEXT NOT NULL, -- JSON
	PRIMARY KEY (person, plugin)
);
CREATE INDEX signins_at ON signins (at);

-- One row: how many changes there were, so that an answer made once serves
-- until the next.
CREATE TABLE signins_version (version BIGINT NOT NULL);
INSERT INTO signins_version (version) VALUES (0);
