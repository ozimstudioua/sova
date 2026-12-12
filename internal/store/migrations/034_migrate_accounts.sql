-- Panel accounts of a move: the e-mail to use for each, whether to send
-- the new access there, and what came of it.
ALTER TABLE migrations ADD COLUMN accounts TEXT NOT NULL DEFAULT '{}';
