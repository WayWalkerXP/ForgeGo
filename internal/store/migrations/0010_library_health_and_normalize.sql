-- Migration 0010: Library health inspection columns on books, entity indexes,
-- and expanded job/operation types for batch entity normalization and 0.2 jobs.

ALTER TABLE books ADD COLUMN has_cover     INTEGER;
ALTER TABLE books ADD COLUMN chapter_count INTEGER;
ALTER TABLE books ADD COLUMN track_count   INTEGER;

CREATE INDEX idx_books_health_shelved
    ON books (disposition, format, has_cover, chapter_count, track_count);
CREATE INDEX idx_books_author   ON books (author);
CREATE INDEX idx_books_series   ON books (series);
CREATE INDEX idx_books_narrator ON books (narrator);

CREATE TABLE jobs_new (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    forge_id     TEXT REFERENCES books (forge_id) ON DELETE SET NULL,
    type         TEXT NOT NULL
        CHECK (type IN (
            'scan',
            'library_sync',
            'library_batch_normalize',
            'library_duplicate_scan',
            'series_catalog_sync',
            'probe',
            'convert',
            'ai_clean',
            'shelve'
        )),
    status       TEXT NOT NULL DEFAULT 'queued'
        CHECK (status IN ('queued', 'running', 'done', 'failed', 'cancelled')),
    progress_pct REAL NOT NULL DEFAULT 0
        CHECK (progress_pct >= 0.0 AND progress_pct <= 100.0),
    error        TEXT,
    started_at   TEXT,
    finished_at  TEXT,
    created_at   TEXT NOT NULL
);

INSERT INTO jobs_new (
    id, forge_id, type, status, progress_pct, error, started_at, finished_at, created_at
)
SELECT
    id, forge_id, type, status, progress_pct, error, started_at, finished_at, created_at
FROM jobs;

DROP TABLE jobs;
ALTER TABLE jobs_new RENAME TO jobs;

CREATE INDEX idx_jobs_status   ON jobs (status);
CREATE INDEX idx_jobs_forge_id ON jobs (forge_id);

CREATE TABLE operations_log_new (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    forge_id    TEXT NOT NULL REFERENCES books (forge_id) ON DELETE CASCADE,
    operation   TEXT NOT NULL
        CHECK (operation IN (
            'tag_write',
            'move',
            'convert',
            'ai_apply',
            'normalize',
            'normalize_failed',
            'revert'
        )),
    source      TEXT NOT NULL
        CHECK (source IN ('auto', 'manual', 'ai')),
    model_name  TEXT NOT NULL DEFAULT '',
    confidence  REAL,
    before_json TEXT NOT NULL DEFAULT '{}',
    after_json  TEXT NOT NULL DEFAULT '{}',
    reverted_at TEXT,
    created_at  TEXT NOT NULL
);

INSERT INTO operations_log_new (
    id, forge_id, operation, source, model_name, confidence, before_json, after_json, reverted_at, created_at
)
SELECT
    id, forge_id, operation, source, model_name, confidence, before_json, after_json, reverted_at, created_at
FROM operations_log;

DROP TABLE operations_log;
ALTER TABLE operations_log_new RENAME TO operations_log;

CREATE INDEX idx_operations_log_forge_id   ON operations_log (forge_id);
CREATE INDEX idx_operations_log_created_at ON operations_log (created_at);
