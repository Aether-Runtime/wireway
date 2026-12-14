PRAGMA journal_mode = WAL;
PRAGMA synchronous = FULL;
PRAGMA busy_timeout = 5000;

CREATE TABLE IF NOT EXISTS meta (
    key TEXT PRIMARY KEY,
    val TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS hooks (
    id TEXT PRIMARY KEY,
    name TEXT UNIQUE NOT NULL,
    hash TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS log (
    seq INTEGER PRIMARY KEY,
    received INTEGER NOT NULL,
    body BLOB NOT NULL
);

CREATE INDEX IF NOT EXISTS log_received ON log(received);

CREATE TABLE IF NOT EXISTS deliveries (
    source TEXT NOT NULL,
    scope TEXT NOT NULL,
    id TEXT NOT NULL,
    received INTEGER NOT NULL,
    PRIMARY KEY(source, scope, id)
);

CREATE TABLE IF NOT EXISTS poll_state (
    kind TEXT NOT NULL,
    key TEXT NOT NULL,
    val TEXT NOT NULL,
    PRIMARY KEY(kind, key)
);
