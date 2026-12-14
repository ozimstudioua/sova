-- Docker apps in backup plans: "all", "none" or names. The plans there are do
-- not take them: an app stops while it is copied, and nobody asked for that.
ALTER TABLE backup_plans ADD COLUMN docker TEXT NOT NULL DEFAULT 'none';

-- How many apps a client may have (0: none) and the memory of them all.
ALTER TABLE hosting_plans ADD COLUMN docker_apps INTEGER NOT NULL DEFAULT 0;
ALTER TABLE hosting_plans ADD COLUMN docker_memory_mb INTEGER NOT NULL DEFAULT 0;

-- Apps that clients installed. Like a site, an app stays when its client is
-- deleted; it is the administrators' then.
CREATE TABLE docker_apps (
    name TEXT PRIMARY KEY,
    user_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
    memory_mb INTEGER NOT NULL,
    disk_bytes INTEGER NOT NULL DEFAULT 0
);

-- Apps with newer images, as the registries said last. told: announced.
CREATE TABLE docker_newer (
    name TEXT PRIMARY KEY,
    digest TEXT NOT NULL,
    told INTEGER NOT NULL DEFAULT 0
);
