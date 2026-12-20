-- Last attempt to send this invoice explicitly. A mail server accepting
-- the message does not confirm delivery to the recipient's inbox.
ALTER TABLE invoices ADD COLUMN mail_status TEXT NOT NULL DEFAULT '';
ALTER TABLE invoices ADD COLUMN mail_at INTEGER NOT NULL DEFAULT 0;
