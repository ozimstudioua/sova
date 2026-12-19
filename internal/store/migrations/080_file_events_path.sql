-- The file watch looks a file up by its owner and path for each one it
-- finds; without this an owner with many unseen files held the database
-- for seconds and other writes failed as busy.
CREATE INDEX file_events_path ON file_events(sysuser_id, path, seen);
