-- Who loaded the server, a row a minute for each group of processes that
-- mattered then. Kept for a week, see load_history.go.
CREATE TABLE load_names (
    id   INTEGER PRIMARY KEY,
    kind TEXT NOT NULL,
    name TEXT NOT NULL,
    UNIQUE (kind, name)
);
CREATE TABLE load_history (
    ts      INTEGER NOT NULL,
    name_id INTEGER NOT NULL,
    cpu     REAL    NOT NULL, -- 100 is one core
    mem     INTEGER NOT NULL,
    io      INTEGER NOT NULL, -- bytes a second
    top_id  INTEGER NOT NULL DEFAULT 0, -- the busiest process of the group
    PRIMARY KEY (ts, name_id)
) WITHOUT ROWID;
