-- Phase 3 schema additions: Audible lookup cache, versioned AI prompts, and persisted AI settings.

CREATE TABLE audible_cache (
    cache_key    TEXT PRIMARY KEY,
    kind         TEXT NOT NULL CHECK (kind IN ('asin', 'search')),
    region       TEXT NOT NULL,
    payload_json TEXT NOT NULL,
    fetched_at   TEXT NOT NULL,
    expires_at   TEXT NOT NULL
);

CREATE INDEX idx_audible_cache_expires ON audible_cache (expires_at);

CREATE TABLE prompt_revisions (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    purpose     TEXT NOT NULL,
    version     INTEGER NOT NULL,
    prompt_text TEXT NOT NULL,
    created_at  TEXT NOT NULL,
    UNIQUE (purpose, version)
);

CREATE INDEX idx_prompt_revisions_purpose ON prompt_revisions (purpose, version DESC);

CREATE TABLE ai_settings (
    id                   INTEGER PRIMARY KEY CHECK (id = 1),
    enabled              INTEGER NOT NULL DEFAULT 0,
    active_provider      TEXT NOT NULL DEFAULT 'local',
    fallback_provider    TEXT NOT NULL DEFAULT '',
    auto_apply_threshold REAL NOT NULL DEFAULT 0.90
        CHECK (auto_apply_threshold >= 0.0 AND auto_apply_threshold <= 1.0),
    local_base_url       TEXT NOT NULL DEFAULT '',
    local_model          TEXT NOT NULL DEFAULT '',
    gemini_base_url      TEXT NOT NULL DEFAULT '',
    gemini_model         TEXT NOT NULL DEFAULT '',
    active_prompt_id     INTEGER REFERENCES prompt_revisions (id) ON DELETE SET NULL,
    updated_at           TEXT NOT NULL
);
