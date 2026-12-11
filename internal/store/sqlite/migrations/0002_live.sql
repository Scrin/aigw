-- The web UI's live view, kept per instance: the view as a whole, finished requests, groups' totals and history
-- slots. Documents are internal/live's; the store sorts and prunes by the other columns. Times are Unix milliseconds.
CREATE TABLE live_meta (
	instance TEXT PRIMARY KEY,
	since BIGINT NOT NULL,
	next_id BIGINT NOT NULL,
	resolution_ms BIGINT NOT NULL,
	saved_at BIGINT NOT NULL
);

CREATE TABLE live_requests (
	instance TEXT NOT NULL,
	id BIGINT NOT NULL,
	ended_at BIGINT NOT NULL,
	doc BLOB NOT NULL,
	PRIMARY KEY (instance, id)
);
CREATE INDEX live_requests_by_end ON live_requests (instance, ended_at);
CREATE INDEX live_requests_by_age ON live_requests (ended_at);

CREATE TABLE live_groups (
	instance TEXT NOT NULL,
	kind TEXT NOT NULL,
	name TEXT NOT NULL,
	doc BLOB NOT NULL,
	PRIMARY KEY (instance, kind, name)
);

CREATE TABLE live_slots (
	instance TEXT NOT NULL,
	kind TEXT NOT NULL,
	name TEXT NOT NULL,
	at BIGINT NOT NULL,
	doc BLOB NOT NULL,
	PRIMARY KEY (instance, kind, name, at)
);
CREATE INDEX live_slots_by_start ON live_slots (instance, kind, at);

-- The web UI's sessions, kept only while aigw is stopped: written at a clean shutdown, taken at startup. Documents
-- are internal/webapi's; key is the SHA-256 of the session's ID, never the ID.
CREATE TABLE ui_sessions (
	instance TEXT NOT NULL,
	key TEXT NOT NULL,
	doc BLOB NOT NULL,
	PRIMARY KEY (instance, key)
);
