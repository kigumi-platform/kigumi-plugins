-- The software a source reports for the entity itself, such as from a
-- database's metrics: JSON, or '' when no source has it.
ALTER TABLE entities ADD COLUMN reported TEXT NOT NULL DEFAULT '';
