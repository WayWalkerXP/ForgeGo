-- Migration 0011: Retroactive library duplicate candidate groups, members, and ignored pairs.

CREATE TABLE duplicate_groups (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    match_tier          TEXT NOT NULL
        CHECK (match_tier IN ('exact_fingerprint', 'exact_asin', 'exact_author_title', 'fuzzy')),
    match_reason        TEXT NOT NULL DEFAULT '',
    confidence          REAL NOT NULL
        CHECK (confidence >= 0.0 AND confidence <= 1.0),
    recommended_book_id TEXT REFERENCES books (forge_id) ON DELETE SET NULL,
    recommend_reason    TEXT NOT NULL DEFAULT '',
    status              TEXT NOT NULL DEFAULT 'open'
        CHECK (status IN ('open', 'resolved', 'dismissed')),
    created_at          TEXT NOT NULL,
    updated_at          TEXT NOT NULL
);

CREATE INDEX idx_duplicate_groups_status_tier
    ON duplicate_groups (status, match_tier, confidence DESC);

CREATE TABLE duplicate_group_members (
    group_id           INTEGER NOT NULL REFERENCES duplicate_groups (id) ON DELETE CASCADE,
    book_id            TEXT NOT NULL REFERENCES books (forge_id) ON DELETE CASCADE,
    duration_delta_pct REAL NOT NULL DEFAULT 0.0,
    keep_score         INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (group_id, book_id)
);

CREATE INDEX idx_duplicate_group_members_book
    ON duplicate_group_members (book_id);

CREATE TRIGGER trg_prune_singleton_duplicate_groups
AFTER DELETE ON duplicate_group_members
BEGIN
    DELETE FROM duplicate_groups
    WHERE id = OLD.group_id
      AND (SELECT COUNT(*) FROM duplicate_group_members WHERE group_id = OLD.group_id) < 2;
END;

CREATE TABLE duplicate_ignored_pairs (
    book_id_a  TEXT NOT NULL REFERENCES books (forge_id) ON DELETE CASCADE,
    book_id_b  TEXT NOT NULL REFERENCES books (forge_id) ON DELETE CASCADE,
    created_at TEXT NOT NULL,
    CHECK (book_id_a < book_id_b),
    PRIMARY KEY (book_id_a, book_id_b)
);
