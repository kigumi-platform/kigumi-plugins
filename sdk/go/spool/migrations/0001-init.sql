CREATE TABLE spool_items (
	lane      TEXT NOT NULL,
	id        TEXT NOT NULL,
	source    TEXT NOT NULL,
	received  BIGINT NOT NULL,
	header    TEXT NOT NULL, -- JSON
	body      BYTEA NOT NULL,
	confirmed BIGINT NOT NULL,
	PRIMARY KEY (lane, id)
);
CREATE INDEX spool_items_order ON spool_items (lane, received, id);
