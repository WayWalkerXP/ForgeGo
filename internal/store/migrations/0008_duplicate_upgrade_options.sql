-- Migration 0008: Per-book bitrate preservation and duplicate folder disambiguation.
ALTER TABLE books ADD COLUMN preserve_bitrate INTEGER NOT NULL DEFAULT 0;
ALTER TABLE books ADD COLUMN shelf_suffix TEXT NOT NULL DEFAULT '';
ALTER TABLE books ADD COLUMN duplicate_ignored_of TEXT NOT NULL DEFAULT '';
