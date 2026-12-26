-- Track archived originals in archive_dir marked reviewed and ready for batch deletion.

CREATE TABLE archive_reviews (
    entry_id    TEXT PRIMARY KEY,
    rel_path    TEXT NOT NULL,
    reviewed_at TEXT NOT NULL
);
