-- Migration 0014: Series watchlist, cached Audible series catalog entries, and ignored unowned series entries.

CREATE TABLE series_watch (
    series_key        TEXT PRIMARY KEY,
    series_name       TEXT NOT NULL,
    author_hint       TEXT NOT NULL DEFAULT '',
    audible_series_id TEXT NOT NULL DEFAULT '',
    audible_region    TEXT NOT NULL DEFAULT '',
    watched           INTEGER NOT NULL DEFAULT 0 CHECK (watched IN (0, 1)),
    last_checked_at   TEXT,
    last_error        TEXT NOT NULL DEFAULT '',
    updated_at        TEXT NOT NULL
);

CREATE INDEX idx_series_watch_watched ON series_watch (watched);

CREATE TABLE series_catalog_entries (
    series_key      TEXT NOT NULL,
    asin            TEXT NOT NULL,
    title           TEXT NOT NULL,
    subtitle        TEXT NOT NULL DEFAULT '',
    sequence_raw    TEXT NOT NULL DEFAULT '',
    sequence_num    REAL,
    is_novella      INTEGER NOT NULL DEFAULT 0 CHECK (is_novella IN (0, 1)),
    is_prequel      INTEGER NOT NULL DEFAULT 0 CHECK (is_prequel IN (0, 1)),
    is_omnibus      INTEGER NOT NULL DEFAULT 0 CHECK (is_omnibus IN (0, 1)),
    release_date    TEXT NOT NULL DEFAULT '',
    narrator        TEXT NOT NULL DEFAULT '',
    runtime_minutes INTEGER NOT NULL DEFAULT 0,
    fetched_at      TEXT NOT NULL,
    PRIMARY KEY (series_key, asin)
);

CREATE INDEX idx_series_catalog_entries_series ON series_catalog_entries (series_key);

CREATE TABLE series_ignored_entries (
    series_key     TEXT NOT NULL,
    entry_key      TEXT NOT NULL,
    title_snapshot TEXT NOT NULL DEFAULT '',
    reason         TEXT NOT NULL DEFAULT '',
    created_at     TEXT NOT NULL,
    PRIMARY KEY (series_key, entry_key)
);

CREATE INDEX idx_series_ignored_entries_series ON series_ignored_entries (series_key);
