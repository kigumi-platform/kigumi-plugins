-- The last public dates that were read, one row.
CREATE TABLE dates (
	id         BIGINT PRIMARY KEY, -- 1
	origin     TEXT NOT NULL,      -- the address or file they are from
	etag       TEXT NOT NULL,
	body       BYTEA NOT NULL,     -- gzipped JSON
	products   BIGINT NOT NULL,
	read_at    BIGINT NOT NULL,    -- when these were read
	checked_at BIGINT NOT NULL,    -- when their source last said that they are the newest
	failed_at  BIGINT NOT NULL,    -- when reading newer ones last failed, 0 when the last try was good
	failure    TEXT NOT NULL
);
