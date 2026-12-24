-- Initial schema for forge audiobook pipeline and metadata store.

CREATE TABLE books (
    forge_id      TEXT PRIMARY KEY,
    fingerprint   TEXT NOT NULL DEFAULT '',
    relative_path TEXT NOT NULL,
    disposition   TEXT NOT NULL DEFAULT 'incoming'
        CHECK (disposition IN ('incoming', 'pending_review', 'shelved', 'quarantined', 'trashed')),
    author        TEXT NOT NULL DEFAULT '',
    title         TEXT NOT NULL DEFAULT '',
    series        TEXT NOT NULL DEFAULT '',
    series_index  TEXT NOT NULL DEFAULT '',
    narrator      TEXT NOT NULL DEFAULT '',
    year          INTEGER,
    duration_sec  REAL NOT NULL DEFAULT 0,
    format        TEXT NOT NULL DEFAULT '',
    audible_asin  TEXT NOT NULL DEFAULT '',
    created_at    TEXT NOT NULL,
    updated_at    TEXT NOT NULL
);

CREATE INDEX idx_books_fingerprint   ON books (fingerprint);
CREATE INDEX idx_books_disposition   ON books (disposition);
CREATE INDEX idx_books_audible_asin  ON books (audible_asin);
CREATE INDEX idx_books_relative_path ON books (relative_path);

CREATE TABLE book_artifacts (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    forge_id       TEXT NOT NULL REFERENCES books (forge_id) ON DELETE CASCADE,
    artifact_type  TEXT NOT NULL
        CHECK (artifact_type IN ('source_file', 'converted_m4b', 'cover')),
    path           TEXT NOT NULL,
    size_bytes     INTEGER NOT NULL DEFAULT 0,
    sha256_partial TEXT NOT NULL DEFAULT '',
    created_at     TEXT NOT NULL
);

CREATE INDEX idx_book_artifacts_forge_id ON book_artifacts (forge_id);
CREATE INDEX idx_book_artifacts_sha256   ON book_artifacts (sha256_partial);

CREATE TABLE operations_log (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    forge_id    TEXT NOT NULL REFERENCES books (forge_id) ON DELETE CASCADE,
    operation   TEXT NOT NULL
        CHECK (operation IN ('tag_write', 'move', 'convert', 'ai_apply', 'revert')),
    source      TEXT NOT NULL
        CHECK (source IN ('auto', 'manual', 'ai')),
    model_name  TEXT NOT NULL DEFAULT '',
    confidence  REAL,
    before_json TEXT NOT NULL DEFAULT '{}',
    after_json  TEXT NOT NULL DEFAULT '{}',
    reverted_at TEXT,
    created_at  TEXT NOT NULL
);

CREATE INDEX idx_operations_log_forge_id   ON operations_log (forge_id);
CREATE INDEX idx_operations_log_created_at ON operations_log (created_at);

CREATE TABLE ai_proposals (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    forge_id       TEXT NOT NULL REFERENCES books (forge_id) ON DELETE CASCADE,
    status         TEXT NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'auto_applied', 'approved', 'rejected', 'reverted')),
    confidence     REAL NOT NULL CHECK (confidence >= 0.0 AND confidence <= 1.0),
    provider       TEXT NOT NULL,
    model          TEXT NOT NULL,
    prompt_version TEXT NOT NULL DEFAULT '',
    proposed_json  TEXT NOT NULL DEFAULT '{}',
    diff_summary   TEXT NOT NULL DEFAULT '',
    created_at     TEXT NOT NULL,
    resolved_at    TEXT
);

CREATE INDEX idx_ai_proposals_forge_id ON ai_proposals (forge_id);
CREATE INDEX idx_ai_proposals_status   ON ai_proposals (status);

CREATE TABLE jobs (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    forge_id     TEXT REFERENCES books (forge_id) ON DELETE SET NULL,
    type         TEXT NOT NULL
        CHECK (type IN ('scan', 'probe', 'convert', 'ai_clean', 'shelve')),
    status       TEXT NOT NULL DEFAULT 'queued'
        CHECK (status IN ('queued', 'running', 'done', 'failed', 'cancelled')),
    progress_pct REAL NOT NULL DEFAULT 0
        CHECK (progress_pct >= 0.0 AND progress_pct <= 100.0),
    error        TEXT,
    started_at   TEXT,
    finished_at  TEXT,
    created_at   TEXT NOT NULL
);

CREATE INDEX idx_jobs_status   ON jobs (status);
CREATE INDEX idx_jobs_forge_id ON jobs (forge_id);

CREATE TABLE duplicate_conflicts (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    forge_id    TEXT NOT NULL REFERENCES books (forge_id) ON DELETE CASCADE,
    path_a      TEXT NOT NULL,
    path_b      TEXT NOT NULL,
    detected_at TEXT NOT NULL,
    resolved_at TEXT
);

CREATE INDEX idx_duplicate_conflicts_forge_id ON duplicate_conflicts (forge_id);
CREATE INDEX idx_duplicate_conflicts_open     ON duplicate_conflicts (resolved_at);
