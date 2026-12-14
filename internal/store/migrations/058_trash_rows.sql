-- Ids are reused. An item of the trash goes together with the row it is
-- about, in one transaction: left behind, it would be about whatever gets
-- the id next.
CREATE TRIGGER sites_trash_gone AFTER DELETE ON sites BEGIN
    DELETE FROM trash WHERE kind = 'site' AND ref = OLD.id;
END;
CREATE TRIGGER databases_trash_gone AFTER DELETE ON databases BEGIN
    DELETE FROM trash WHERE kind = 'db' AND ref = OLD.id;
END;
CREATE TRIGGER users_trash_gone AFTER DELETE ON users BEGIN
    DELETE FROM trash WHERE kind = 'user' AND ref = OLD.id;
END;
CREATE TRIGGER sysusers_trash_gone AFTER DELETE ON sysusers BEGIN
    DELETE FROM trash WHERE kind = 'owner' AND ref = OLD.id OR kind = 'files' AND json_extract(data, '$.owner') = OLD.name;
END;
DELETE FROM trash WHERE state <> 'opening' AND (
    kind = 'site' AND ref NOT IN (SELECT id FROM sites WHERE trashed = 1)
    OR kind = 'db' AND ref NOT IN (SELECT id FROM databases WHERE trashed = 1)
    OR kind = 'user' AND ref NOT IN (SELECT id FROM users WHERE trashed = 1)
    OR kind = 'owner' AND ref NOT IN (SELECT id FROM sysusers WHERE trashed = 1));
