-- What came to each incoming webhook, for its Received tab.
CREATE TABLE received_hooks (
	webhook TEXT PRIMARY KEY,
	owner   TEXT NOT NULL,   -- whose it was; another team's starts with none
	seq     BIGINT NOT NULL  -- the last request's
);
CREATE TABLE received_requests (
	webhook  TEXT NOT NULL,
	seq      BIGINT NOT NULL,
	refused  BIGINT NOT NULL,
	at       BIGINT NOT NULL,
	record   TEXT NOT NULL, -- JSON
	exchange TEXT NOT NULL, -- JSON; '' once no longer kept
	PRIMARY KEY (webhook, seq)
);
