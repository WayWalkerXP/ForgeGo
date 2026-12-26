-- Allow acknowledging/clearing proposals from the active Review Inbox without losing audit history.

ALTER TABLE ai_proposals ADD COLUMN acknowledged_at TEXT;
CREATE INDEX idx_ai_proposals_inbox ON ai_proposals (acknowledged_at, id DESC);
