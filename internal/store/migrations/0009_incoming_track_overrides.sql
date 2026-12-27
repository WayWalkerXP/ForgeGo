-- Migration 0009: Staged track numbers and chapter titles for incoming folder books.
CREATE TABLE incoming_track_overrides (
    book_id       TEXT NOT NULL REFERENCES books (forge_id) ON DELETE CASCADE,
    rel_path      TEXT NOT NULL,
    track_number  INTEGER NOT NULL CHECK (track_number >= 1),
    chapter_title TEXT NOT NULL DEFAULT '',
    updated_at    TEXT NOT NULL,
    PRIMARY KEY (book_id, rel_path)
);

CREATE INDEX idx_incoming_track_overrides_book_order
    ON incoming_track_overrides (book_id, track_number, rel_path);

-- Automatically purge staged incoming track overrides once a book is shelved.
CREATE TRIGGER trg_cleanup_track_overrides_on_shelve
AFTER UPDATE OF disposition ON books
WHEN NEW.disposition = 'shelved'
BEGIN
    DELETE FROM incoming_track_overrides WHERE book_id = NEW.forge_id;
END;
