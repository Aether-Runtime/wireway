CREATE TABLE IF NOT EXISTS accounts (
    id text PRIMARY KEY,
    seq bigint NOT NULL DEFAULT 0,
    floor bigint NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS tokens (
    hash text PRIMARY KEY,
    account text NOT NULL REFERENCES accounts(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS links (
    account text REFERENCES accounts(id) ON DELETE CASCADE,
    source text,
    scope text,
    identity text,
    PRIMARY KEY(account, source, scope)
);

CREATE TABLE IF NOT EXISTS hooks (
    id text PRIMARY KEY,
    account text REFERENCES accounts(id) ON DELETE CASCADE,
    name text NOT NULL,
    hash text NOT NULL,
    UNIQUE(account, name)
);

CREATE TABLE IF NOT EXISTS log (
    account text REFERENCES accounts(id) ON DELETE CASCADE,
    seq bigint,
    received timestamptz DEFAULT now(),
    body bytea NOT NULL,
    PRIMARY KEY(account, seq)
);

CREATE INDEX IF NOT EXISTS log_received ON log(received);

CREATE TABLE IF NOT EXISTS deliveries (
    source text,
    scope text,
    id text,
    received timestamptz DEFAULT now(),
    PRIMARY KEY(source, scope, id)
);

CREATE TABLE IF NOT EXISTS devices (
    hash text PRIMARY KEY,
    code text UNIQUE,
    action text,
    account text,
    expires timestamptz DEFAULT now()+interval '10 minutes',
    state text UNIQUE,
    installation text,
    identity text
);
