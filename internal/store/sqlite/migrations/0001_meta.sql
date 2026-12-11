-- The store's own facts: its random ID, when it was created, and the heartbeat each health check writes.
CREATE TABLE store_meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
