-- Track when an incoming book duplicates an existing shelved library book.

ALTER TABLE books ADD COLUMN duplicate_of TEXT NOT NULL DEFAULT '';
CREATE INDEX idx_books_duplicate_of ON books (duplicate_of);
