-- Each member's declared ships: one row per (guild, user, ship) with a quantity.
CREATE TABLE hangar_ships (
    guild_id   TEXT NOT NULL,
    user_id    TEXT NOT NULL,
    ship       TEXT NOT NULL,             -- canonical ship name
    quantity   INTEGER NOT NULL DEFAULT 1,
    nickname   TEXT NOT NULL DEFAULT '',
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (guild_id, user_id, ship)
);
CREATE INDEX hangar_ships_ship ON hangar_ships (guild_id, ship);
