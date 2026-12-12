-- Each user's own front page: the widgets they chose, in their order.
ALTER TABLE users ADD COLUMN dashboard TEXT NOT NULL DEFAULT '';
