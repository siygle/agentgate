-- Agent-to-Agent bridge (Phase 2 & Phase 3): zero-knowledge channels,
-- scoped capability tokens (SHA-256 hashes only), and handoff state machine.

CREATE TABLE IF NOT EXISTS channels (
    id               TEXT PRIMARY KEY,
    label            TEXT NOT NULL DEFAULT '',
    require_approval INTEGER NOT NULL DEFAULT 0,
    default_ttl_sec  INTEGER NOT NULL DEFAULT 604800,
    created_at       INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS channel_tokens (
    id           TEXT PRIMARY KEY,
    channel_id   TEXT NOT NULL,
    token_hash   TEXT NOT NULL UNIQUE,
    scopes       TEXT NOT NULL,
    label        TEXT NOT NULL DEFAULT '',
    created_at   INTEGER NOT NULL,
    revoked_at   INTEGER
);
CREATE INDEX IF NOT EXISTS idx_channel_tokens_channel ON channel_tokens(channel_id);

CREATE TABLE IF NOT EXISTS handoffs (
    id                TEXT PRIMARY KEY,
    channel_id        TEXT NOT NULL,
    share_id          TEXT NOT NULL,
    parent_handoff_id TEXT,
    recipient_kid     TEXT,
    status            TEXT NOT NULL,
    requires_approval INTEGER NOT NULL DEFAULT 0,
    burn_on_complete  INTEGER NOT NULL DEFAULT 0,
    claimed_by_hash   TEXT,
    claim_token_hash  TEXT,
    lease_until       INTEGER,
    result_share_id   TEXT,
    created_at        INTEGER NOT NULL,
    updated_at        INTEGER NOT NULL,
    expires_at        INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_handoffs_channel_status ON handoffs(channel_id, status, expires_at);
CREATE INDEX IF NOT EXISTS idx_handoffs_share ON handoffs(share_id);
