-- Remembered per-user settings, reused every time that person makes a channel.
CREATE TABLE voice_settings (
    guild_id   TEXT NOT NULL,
    user_id    TEXT NOT NULL,
    name       TEXT NOT NULL DEFAULT '',  -- '' = "<display name>'s channel"
    user_limit INTEGER NOT NULL DEFAULT 0, -- 0 = unlimited
    locked     INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (guild_id, user_id)
);

-- Channels the bot made and still has to clean up.
CREATE TABLE temp_voice (
    channel_id TEXT PRIMARY KEY,
    guild_id   TEXT NOT NULL,
    owner_id   TEXT NOT NULL,
    panel_id   TEXT NOT NULL DEFAULT '', -- message ID of the settings panel
    created_at INTEGER NOT NULL
);
CREATE INDEX temp_voice_owner ON temp_voice (guild_id, owner_id);
