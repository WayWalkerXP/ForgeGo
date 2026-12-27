-- Migration 0013: Add rationale category, free-text note, and scanner decision snapshot to duplicate_ignored_pairs.

ALTER TABLE duplicate_ignored_pairs ADD COLUMN reason_category TEXT NOT NULL DEFAULT '';
ALTER TABLE duplicate_ignored_pairs ADD COLUMN reason_note     TEXT NOT NULL DEFAULT '';
ALTER TABLE duplicate_ignored_pairs ADD COLUMN context_json    TEXT NOT NULL DEFAULT '';
