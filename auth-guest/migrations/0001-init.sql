-- The key guest sessions are signed with ('session'), the same for every
-- replica. Another one ends every guest session.
CREATE TABLE keys (
	name  TEXT PRIMARY KEY,
	value TEXT NOT NULL    -- base64
);
