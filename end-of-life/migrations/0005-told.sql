-- Who was told that the support of a version they run ends, or has ended.
CREATE TABLE told (
	what      TEXT NOT NULL,   -- the topic, the version, its day and how near it was
	recipient TEXT NOT NULL,
	topic     TEXT NOT NULL,
	at        BIGINT NOT NULL,
	PRIMARY KEY (what, recipient)
);
CREATE INDEX told_recipient ON told (recipient, topic);
