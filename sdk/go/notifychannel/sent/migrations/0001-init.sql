-- Deliveries of notifications sent in the last days, so a try whose answer
-- was lost does not send again, and those being sent now.
CREATE TABLE notify_sent (
	id    TEXT PRIMARY KEY,
	at    BIGINT NOT NULL, -- when it was sent; 0 while it is being sent
	until BIGINT NOT NULL  -- when one being sent may be tried again, as after a crash
);
CREATE INDEX notify_sent_at ON notify_sent (at);
