-- What the panel itself is writing or wrote into an owner's data/ (a move,
-- a restore, a deploy), until a whole scan that began after it settles it.
-- Kept here so that a restart of the panel does not turn it into news.
CREATE TABLE watch_quiet (
    id     INTEGER PRIMARY KEY,
    owner  TEXT    NOT NULL,           -- the owner account's name
    path   TEXT    NOT NULL,           -- under the owner's data/
    by     TEXT    NOT NULL,           -- shown as who reviewed the files
    began  INTEGER NOT NULL,
    ended  INTEGER                     -- NULL: still writing
);
CREATE INDEX watch_quiet_owner ON watch_quiet(owner);
