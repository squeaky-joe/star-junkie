-- Per-member activity, one row per member per UTC day. Counts only: message content is never stored.
CREATE TABLE activity_daily (
    guild_id   TEXT NOT NULL,
    user_id    TEXT NOT NULL,
    day        TEXT NOT NULL, -- YYYY-MM-DD, UTC
    voice_secs INTEGER NOT NULL DEFAULT 0,
    messages   INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (guild_id, user_id, day)
);
CREATE INDEX activity_daily_day ON activity_daily (guild_id, day);

-- Voice sessions in progress. last_seen is bumped (and time credited) every minute,
-- so a crash or restart loses at most about a minute.
CREATE TABLE voice_sessions (
    guild_id   TEXT NOT NULL,
    user_id    TEXT NOT NULL,
    channel_id TEXT NOT NULL,
    started_at INTEGER NOT NULL,
    last_seen  INTEGER NOT NULL,
    PRIMARY KEY (guild_id, user_id)
);
