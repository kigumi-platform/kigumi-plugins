-- What the owners were last told of each secret, by its name; never a value.
CREATE TABLE told (
	secret_store TEXT NOT NULL, -- a SecretStore's ref
	secret       TEXT NOT NULL,
	property     TEXT NOT NULL,
	state        TEXT NOT NULL,
	PRIMARY KEY (secret_store, secret, property)
);
