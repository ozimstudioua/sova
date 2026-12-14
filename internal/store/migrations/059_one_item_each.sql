-- For databases that had 056 to 058 while they were being written; nothing
-- changes in the others.

-- The first 056 kept the memory of an app here.
CREATE TABLE docker_apps_new (
    name TEXT PRIMARY KEY,
    user_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
    disk_bytes INTEGER NOT NULL DEFAULT 0
);
INSERT INTO docker_apps_new (name, user_id, disk_bytes) SELECT name, user_id, disk_bytes FROM docker_apps;
DROP TABLE docker_apps;
ALTER TABLE docker_apps_new RENAME TO docker_apps;

-- Before 058 an item could outlive its row and come to be about the next one
-- with that id. Once that one was in the trash too, there were two items for
-- it; the later is its own. From here on there can be only one.
DELETE FROM trash WHERE kind <> 'files' AND EXISTS (SELECT 1 FROM trash t WHERE t.kind = trash.kind AND t.ref = trash.ref AND t.id > trash.id);
DROP INDEX trash_ref;
CREATE UNIQUE INDEX trash_ref ON trash(kind, ref) WHERE kind <> 'files';
