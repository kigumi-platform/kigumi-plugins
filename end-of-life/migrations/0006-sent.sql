-- Who sent the software list of an image, '' when a source read it itself.
ALTER TABLE images ADD COLUMN sent_by TEXT NOT NULL DEFAULT '';
