-- Phase 4 schema additions: Incoming vs Library workflow, .forge_id sync metadata,
-- staged editable metadata, runtime mismatch warnings, and library_sync job type.

CREATE TABLE books_new (
    forge_id          TEXT PRIMARY KEY,
    fingerprint       TEXT NOT NULL DEFAULT '',
    relative_path     TEXT NOT NULL,
    disposition       TEXT NOT NULL DEFAULT 'incoming'
        CHECK (disposition IN ('incoming', 'pending_review', 'shelved', 'missing', 'quarantined', 'trashed')),
    author            TEXT NOT NULL DEFAULT '',
    title             TEXT NOT NULL DEFAULT '',
    subtitle          TEXT NOT NULL DEFAULT '',
    series            TEXT NOT NULL DEFAULT '',
    series_index      TEXT NOT NULL DEFAULT '',
    narrator          TEXT NOT NULL DEFAULT '',
    year              INTEGER,
    genre             TEXT NOT NULL DEFAULT '',
    publisher         TEXT NOT NULL DEFAULT '',
    language          TEXT NOT NULL DEFAULT '',
    comment           TEXT NOT NULL DEFAULT '',
    duration_sec      REAL NOT NULL DEFAULT 0,
    format            TEXT NOT NULL DEFAULT '',
    audible_asin      TEXT NOT NULL DEFAULT '',
    include_in_run    INTEGER NOT NULL DEFAULT 0,
    tag_stamped       INTEGER NOT NULL DEFAULT 0,
    file_size         INTEGER NOT NULL DEFAULT 0,
    file_mtime        INTEGER NOT NULL DEFAULT 0,
    match_confidence  REAL,
    runtime_warning   TEXT NOT NULL DEFAULT '',
    cover_url         TEXT NOT NULL DEFAULT '',
    use_audible_cover INTEGER NOT NULL DEFAULT 0,
    created_at        TEXT NOT NULL,
    updated_at        TEXT NOT NULL
);

INSERT INTO books_new (
    forge_id, fingerprint, relative_path, disposition,
    author, title, series, series_index, narrator,
    year, duration_sec, format, audible_asin,
    created_at, updated_at
)
SELECT
    forge_id, fingerprint, relative_path, disposition,
    author, title, series, series_index, narrator,
    year, duration_sec, format, audible_asin,
    created_at, updated_at
FROM books;

DROP TABLE books;
ALTER TABLE books_new RENAME TO books;

CREATE INDEX idx_books_fingerprint   ON books (fingerprint);
CREATE INDEX idx_books_disposition   ON books (disposition);
CREATE INDEX idx_books_audible_asin  ON books (audible_asin);
CREATE INDEX idx_books_relative_path ON books (relative_path);

CREATE TABLE jobs_new (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    forge_id     TEXT REFERENCES books (forge_id) ON DELETE SET NULL,
    type         TEXT NOT NULL
        CHECK (type IN ('scan', 'library_sync', 'probe', 'convert', 'ai_clean', 'shelve')),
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
