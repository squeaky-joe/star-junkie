-- Where each guild wants news posted.
CREATE TABLE news_config (
    guild_id   TEXT PRIMARY KEY,
    channel_id TEXT NOT NULL
);

-- Sources a guild has switched off (everything is on by default).
CREATE TABLE news_disabled (
    guild_id TEXT NOT NULL,
    source   TEXT NOT NULL,
    PRIMARY KEY (guild_id, source)
);

-- Items already handled (posted, or seeded on first sight), so nothing is ever reposted.
CREATE TABLE news_seen (
    guild_id TEXT NOT NULL,
    source   TEXT NOT NULL,
    item_key TEXT NOT NULL,
    seen_at  INTEGER NOT NULL,
    PRIMARY KEY (guild_id, source, item_key)
);
