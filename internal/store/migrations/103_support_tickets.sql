-- Requests to SOVA's support, written on the "Support" page. The token proves
-- to the product site that a request is this panel's; number is the site's, 0
-- until it has the request.
CREATE TABLE support_tickets (
    id          INTEGER PRIMARY KEY,
    token       TEXT    NOT NULL UNIQUE,
    number      INTEGER NOT NULL DEFAULT 0,
    user_id     INTEGER REFERENCES users(id) ON DELETE SET NULL,
    login       TEXT    NOT NULL,
    kind        TEXT    NOT NULL,
    area        TEXT    NOT NULL DEFAULT '',
    area_name   TEXT    NOT NULL DEFAULT '',
    subject     TEXT    NOT NULL,
    diag        TEXT    NOT NULL DEFAULT '',
    status      TEXT    NOT NULL DEFAULT 'new', -- new | active | closed
    closing     INTEGER NOT NULL DEFAULT 0,     -- closed here, the site does not know yet
    notify_tg   INTEGER NOT NULL DEFAULT 0,
    notify_mail INTEGER NOT NULL DEFAULT 0,
    unread      INTEGER NOT NULL DEFAULT 0,
    last_remote INTEGER NOT NULL DEFAULT 0,     -- the last answer taken from the site
    error       TEXT    NOT NULL DEFAULT '',    -- why the last sending failed
    created_at  INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at  INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE TABLE support_messages (
    id         INTEGER PRIMARY KEY,
    ticket_id  INTEGER NOT NULL REFERENCES support_tickets(id) ON DELETE CASCADE,
    key        TEXT    NOT NULL UNIQUE,
    side       TEXT    NOT NULL, -- me | support
    login      TEXT    NOT NULL DEFAULT '',
    body       TEXT    NOT NULL,
    state      TEXT    NOT NULL DEFAULT 'sent', -- sending | sent | refused
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX support_messages_ticket ON support_messages(ticket_id, id);
CREATE INDEX support_messages_state ON support_messages(state) WHERE state = 'sending';
CREATE TABLE support_files (
    id         INTEGER PRIMARY KEY,
    message_id INTEGER NOT NULL REFERENCES support_messages(id) ON DELETE CASCADE,
    remote_id  INTEGER NOT NULL DEFAULT 0,
    name       TEXT    NOT NULL,
    size       INTEGER NOT NULL,
    data       BLOB -- NULL: still on the site, taken when somebody opens it
);
CREATE INDEX support_files_message ON support_files(message_id);
