-- When core read the holds kept here: its replicas each send them, and an
-- older batch can arrive late.
ALTER TABLE state ADD COLUMN holds_at BIGINT NOT NULL DEFAULT 0;
