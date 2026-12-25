-- Add probed audio stream bitrate (kbps) and channel count to books.

ALTER TABLE books ADD COLUMN bitrate_kbps INTEGER NOT NULL DEFAULT 0;
ALTER TABLE books ADD COLUMN channels     INTEGER NOT NULL DEFAULT 0;
