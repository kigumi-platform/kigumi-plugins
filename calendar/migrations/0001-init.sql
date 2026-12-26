-- People's choices of calendar layers: on or off, in place of the default.
CREATE TABLE layer_choices (
	person TEXT NOT NULL,
	layer  TEXT NOT NULL,
	shown  BIGINT NOT NULL, -- 0 or 1
	PRIMARY KEY (person, layer)
);
