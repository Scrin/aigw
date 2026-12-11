-- Clients made in the web UI, their tokens (as hashes), and the audit of every change to them. Times are Unix
-- milliseconds. Uniqueness of names, token hashes and Basic usernames among these clients is the store's; across the
-- config file's clients too, it's aigw's.
CREATE TABLE clients (
	name TEXT PRIMARY KEY,
	description TEXT NOT NULL,
	enabled INTEGER NOT NULL,
	backends TEXT,
	max_request_body BIGINT,
	forward_usage TEXT NOT NULL,
	sees_costs INTEGER,
	basic_username TEXT UNIQUE,
	basic_password_hash TEXT,
	created_at BIGINT NOT NULL,
	created_by TEXT NOT NULL,
	updated_at BIGINT NOT NULL,
	updated_by TEXT NOT NULL,
	revision BIGINT NOT NULL
);

CREATE TABLE client_tokens (
	id TEXT PRIMARY KEY,
	client TEXT NOT NULL REFERENCES clients (name) ON DELETE CASCADE,
	hash TEXT NOT NULL UNIQUE,
	label TEXT NOT NULL,
	created_at BIGINT NOT NULL,
	created_by TEXT NOT NULL
);
CREATE INDEX client_tokens_by_client ON client_tokens (client);

CREATE TABLE audit_log (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	at BIGINT NOT NULL,
	user TEXT NOT NULL,
	via TEXT NOT NULL,
	client_address TEXT NOT NULL,
	action TEXT NOT NULL,
	target TEXT NOT NULL,
	result TEXT NOT NULL,
	detail TEXT NOT NULL
);
CREATE INDEX audit_log_by_time ON audit_log (at);

-- The clients' revision: it changes with every write, so another instance can tell its copy is stale.
CREATE TABLE store_revisions (
	name TEXT PRIMARY KEY,
	value BIGINT NOT NULL
);
INSERT INTO store_revisions (name, value) VALUES ('clients', 0);
