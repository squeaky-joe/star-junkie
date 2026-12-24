CREATE TABLE ops (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    guild_id   TEXT NOT NULL,
    channel_id TEXT NOT NULL DEFAULT '',
    message_id TEXT NOT NULL DEFAULT '',
    title      TEXT NOT NULL,
    start_unix INTEGER NOT NULL DEFAULT 0, -- 0 = no set time
    creator_id TEXT NOT NULL,
    status     TEXT NOT NULL DEFAULT 'open', -- open, closed, cancelled
    created_at INTEGER NOT NULL
);
CREATE INDEX ops_guild_status ON ops (guild_id, status);

CREATE TABLE ops_ships (
    id       INTEGER PRIMARY KEY AUTOINCREMENT,
    ops_id   INTEGER NOT NULL REFERENCES ops (id) ON DELETE CASCADE,
    name     TEXT NOT NULL,
    position INTEGER NOT NULL
);

CREATE TABLE ops_seats (
    id       INTEGER PRIMARY KEY AUTOINCREMENT,
    ops_id   INTEGER NOT NULL REFERENCES ops (id) ON DELETE CASCADE,
    ship_id  INTEGER NOT NULL REFERENCES ops_ships (id) ON DELETE CASCADE,
    role     TEXT NOT NULL,
    position INTEGER NOT NULL,
    user_id  TEXT NOT NULL DEFAULT '' -- '' = open
);
-- A member holds at most one seat per op; the database enforces it even if the code slips.
CREATE UNIQUE INDEX ops_seats_one_per_user ON ops_seats (ops_id, user_id) WHERE user_id != '';
