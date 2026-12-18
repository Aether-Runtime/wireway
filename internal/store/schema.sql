PRAGMA journal_mode = WAL;
PRAGMA synchronous = FULL;
PRAGMA busy_timeout = 5000;

CREATE TABLE IF NOT EXISTS events (
    seq INTEGER PRIMARY KEY AUTOINCREMENT,
    id TEXT UNIQUE,
    received INTEGER,
    body BLOB,
    skipped TEXT DEFAULT ''
);

CREATE TABLE IF NOT EXISTS runs (
    n INTEGER PRIMARY KEY AUTOINCREMENT,
    id TEXT UNIQUE,
    status TEXT,
    ord INTEGER,
    record BLOB,
    created INTEGER
);

CREATE INDEX IF NOT EXISTS queue ON runs(status, ord);

CREATE TABLE IF NOT EXISTS subs (
    id TEXT PRIMARY KEY,
    identity TEXT UNIQUE,
    record BLOB
);

CREATE TABLE IF NOT EXISTS delivered (
    identity TEXT,
    event TEXT,
    PRIMARY KEY(identity, event)
);

CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, val TEXT);
CREATE TABLE IF NOT EXISTS turns (thread TEXT PRIMARY KEY, turn INTEGER);
CREATE TABLE IF NOT EXISTS threads (
    id TEXT PRIMARY KEY,
    key TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'open',
    turn INTEGER NOT NULL DEFAULT 0,
    dir TEXT NOT NULL DEFAULT '',
    trigger TEXT NOT NULL DEFAULT '',
    last_run TEXT NOT NULL DEFAULT '',
    updated INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS thread_aliases (
    alias TEXT PRIMARY KEY,
    thread_id TEXT NOT NULL,
    created INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS thread_aliases_by_thread ON thread_aliases(thread_id);
