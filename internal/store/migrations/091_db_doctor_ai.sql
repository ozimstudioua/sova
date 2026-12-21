-- DB Doctor's AI plan for a database and the latest index changes applied
-- from it, per person, so they can be shown again and undone.
CREATE TABLE db_doctor_ai (
    db_id INTEGER NOT NULL REFERENCES databases(id) ON DELETE CASCADE,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    analysis BLOB,
    changes BLOB,
    PRIMARY KEY (db_id, user_id)
);
