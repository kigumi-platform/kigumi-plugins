-- What the replica that watches Dagu's runs knows (store.Mirror): since when
-- it watches, the runs and waits people were told of, and how each DAG's
-- last run went.
CREATE TABLE watched (
	name  TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
