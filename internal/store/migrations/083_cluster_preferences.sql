-- Per-operator Cluster preferences are held by the module. Forget them
-- when the account is deleted or no longer administers this panel.
CREATE TRIGGER cluster_admin_deleted AFTER DELETE ON users WHEN OLD.role = 'admin' BEGIN
    INSERT INTO module_forget (module, user_id, since) VALUES ('cluster', OLD.id, OLD.created_at);
END;
CREATE TRIGGER cluster_admin_demoted AFTER UPDATE OF role ON users WHEN OLD.role = 'admin' AND NEW.role != 'admin' BEGIN
    INSERT INTO module_forget (module, user_id, since) VALUES ('cluster', OLD.id, OLD.created_at);
END;
