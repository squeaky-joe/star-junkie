-- Event extras: recurring events and configurable, restart-safe reminders.
-- Columns only have defaults that mean "not recurring", so existing rows are untouched.
ALTER TABLE events ADD COLUMN repeat        TEXT    NOT NULL DEFAULT ''; -- '', weekly, biweekly, monthly
ALTER TABLE events ADD COLUMN repeat_tz     TEXT    NOT NULL DEFAULT ''; -- IANA zone the series keeps its wall-clock time in
ALTER TABLE events ADD COLUMN repeat_anchor INTEGER NOT NULL DEFAULT 0;   -- unix start of the first occurrence (stops monthly drift)
ALTER TABLE events ADD COLUMN next_created  INTEGER NOT NULL DEFAULT 0;   -- 1 once the following occurrence exists

-- One row per reminder already sent (offset_min = minutes before start), so a restart never re-sends.
CREATE TABLE event_reminders (
    event_id   INTEGER NOT NULL REFERENCES events (id) ON DELETE CASCADE,
    offset_min INTEGER NOT NULL,
    sent_at    INTEGER NOT NULL,
    PRIMARY KEY (event_id, offset_min)
);

-- The old fixed 1-hour reminder counts as the 60-minute one.
INSERT INTO event_reminders (event_id, offset_min, sent_at)
SELECT id, 60, created_at FROM events WHERE reminded_1h = 1;
