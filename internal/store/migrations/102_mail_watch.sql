-- Forwarding the panel has stopped by itself (when, and the server's answer):
-- letters stay in the mailbox until someone resumes it.
ALTER TABLE mail_boxes ADD COLUMN forward_paused INTEGER NOT NULL DEFAULT 0;
ALTER TABLE mail_boxes ADD COLUMN forward_paused_why TEXT NOT NULL DEFAULT '';
