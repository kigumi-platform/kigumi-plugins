-- What the replica that runs the triggers knows (store.Mirror): how far it
-- read each event log, the runs it follows, and what waits.
CREATE TABLE trigger_state (
	name  TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

-- Pull requests from forks waiting for someone to approve their runs.
CREATE TABLE approvals (
	id           TEXT PRIMARY KEY,
	workflow     TEXT NOT NULL,
	trigger_name TEXT NOT NULL,
	subject      TEXT NOT NULL,   -- the pull request
	event        TEXT NOT NULL,   -- the change's id
	created      BIGINT NOT NULL,
	claimed      BIGINT NOT NULL, -- when someone began to decide; 0 for no one
	approved     BIGINT NOT NULL, -- when it was approved; 0 while it waits
	approved_by  TEXT NOT NULL,
	approval     TEXT NOT NULL    -- JSON
);
CREATE INDEX approvals_workflow ON approvals (workflow, created);

-- What each trigger decided about each change, for a week.
CREATE TABLE decisions (
	seq          BIGINT PRIMARY KEY,
	at           BIGINT NOT NULL,
	workflow     TEXT NOT NULL,
	trigger_name TEXT NOT NULL,
	result       TEXT NOT NULL,
	decision     TEXT NOT NULL -- JSON
);
CREATE INDEX decisions_workflow ON decisions (workflow, seq);
CREATE INDEX decisions_at ON decisions (at);

CREATE TABLE numbers (
	name TEXT PRIMARY KEY,
	last BIGINT NOT NULL
);
INSERT INTO numbers (name, last) VALUES ('decisions', 0);
