-- Migration 0012: Add duplicate_resolve operation type to operations_log for Stage 4B duplicate dispositions.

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
            'duplicate_resolve',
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
