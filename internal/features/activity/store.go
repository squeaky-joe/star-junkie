package activity

import (
	"context"
	"strconv"
	"time"

	"github.com/squeaky-joe/star-junkie/internal/commands"
	"github.com/squeaky-joe/star-junkie/internal/db"
)

func addDaily(ctx context.Context, d commands.Deps, guildID, userID, day string, voiceSecs, messages int64) error {
	_, err := d.DB.ExecContext(ctx, `INSERT INTO activity_daily (guild_id, user_id, day, voice_secs, messages) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(guild_id, user_id, day) DO UPDATE SET voice_secs = voice_secs + excluded.voice_secs, messages = messages + excluded.messages`,
		guildID, userID, day, voiceSecs, messages)
	return err
}

// creditVoice adds CloseOut(lastSeen, now) to the daily rows.
func creditVoice(ctx context.Context, d commands.Deps, guildID, userID string, lastSeen, now time.Time) error {
	for _, seg := range CloseOut(lastSeen, now) {
		if err := addDaily(ctx, d, guildID, userID, seg.Day, seg.Secs, 0); err != nil {
			return err
		}
	}
	return nil
}

type session struct {
	GuildID, UserID, ChannelID string
	LastSeen                   time.Time
}

func openSession(ctx context.Context, d commands.Deps, guildID, userID, channelID string, now time.Time) error {
	_, err := d.DB.ExecContext(ctx, `INSERT INTO voice_sessions (guild_id, user_id, channel_id, started_at, last_seen) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(guild_id, user_id) DO UPDATE SET channel_id = excluded.channel_id, started_at = excluded.started_at, last_seen = excluded.last_seen`,
		guildID, userID, channelID, now.Unix(), now.Unix())
	return err
}

func getSession(ctx context.Context, d commands.Deps, guildID, userID string) (session, bool) {
	s := session{GuildID: guildID, UserID: userID}
	var ls int64
	err := d.DB.QueryRowContext(ctx, `SELECT channel_id, last_seen FROM voice_sessions WHERE guild_id = ? AND user_id = ?`, guildID, userID).Scan(&s.ChannelID, &ls)
	s.LastSeen = time.Unix(ls, 0)
	return s, err == nil
}

// closeSession credits the remaining time and removes the session.
func closeSession(ctx context.Context, d commands.Deps, s session, now time.Time) error {
	if err := creditVoice(ctx, d, s.GuildID, s.UserID, s.LastSeen, now); err != nil {
		return err
	}
	_, err := d.DB.ExecContext(ctx, `DELETE FROM voice_sessions WHERE guild_id = ? AND user_id = ?`, s.GuildID, s.UserID)
	return err
}

func allSessions(ctx context.Context, d commands.Deps) ([]session, error) {
	rows, err := d.DB.QueryContext(ctx, `SELECT guild_id, user_id, channel_id, last_seen FROM voice_sessions`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []session
	for rows.Next() {
		var s session
		var ls int64
		if err := rows.Scan(&s.GuildID, &s.UserID, &s.ChannelID, &ls); err != nil {
			return nil, err
		}
		s.LastSeen = time.Unix(ls, 0)
		out = append(out, s)
	}
	return out, rows.Err()
}

// flushSessions credits time since last_seen for every open session and bumps last_seen to now.
func flushSessions(ctx context.Context, d commands.Deps, now time.Time) error {
	ss, err := allSessions(ctx, d)
	if err != nil {
		return err
	}
	for _, s := range ss {
		if err := creditVoice(ctx, d, s.GuildID, s.UserID, s.LastSeen, now); err != nil {
			return err
		}
		if _, err := d.DB.ExecContext(ctx, `UPDATE voice_sessions SET last_seen = ? WHERE guild_id = ? AND user_id = ?`, now.Unix(), s.GuildID, s.UserID); err != nil {
			return err
		}
	}
	return nil
}

// AllStats returns totals per member since sinceDay ("" = all time), including event attendance
// (a "going" RSVP on an active event that has already started).
func AllStats(ctx context.Context, d commands.Deps, guildID, sinceDay string, now time.Time) (map[string]*Stats, error) {
	out := map[string]*Stats{}
	get := func(u string) *Stats {
		if out[u] == nil {
			out[u] = &Stats{}
		}
		return out[u]
	}
	rows, err := d.DB.QueryContext(ctx, `SELECT user_id, SUM(voice_secs), SUM(messages) FROM activity_daily WHERE guild_id = ? AND day >= ? GROUP BY user_id`, guildID, sinceDay)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var u string
		var v, m int64
		if err := rows.Scan(&u, &v, &m); err != nil {
			rows.Close()
			return nil, err
		}
		st := get(u)
		st.VoiceSecs, st.Messages = v, m
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	erows, err := d.DB.QueryContext(ctx, `SELECT r.user_id, COUNT(*) FROM event_rsvps r JOIN events e ON e.id = r.event_id
		WHERE e.guild_id = ? AND r.status = 'going' AND e.status = 'active' AND e.start_unix <= ? AND e.start_unix >= ? GROUP BY r.user_id`,
		guildID, now.Unix(), DayStartUnix(sinceDay))
	if err != nil {
		return nil, err
	}
	defer erows.Close()
	for erows.Next() {
		var u string
		var n int64
		if err := erows.Scan(&u, &n); err != nil {
			return nil, err
		}
		get(u).Events = n
	}
	return out, erows.Err()
}

// ---- config (guild_config keys "activity.*") ----

func loadConfig(ctx context.Context, d commands.Deps, guildID string) Config {
	g := func(k string) string { v, _ := db.GetConfig(ctx, d.DB, guildID, "activity."+k); return v }
	n := func(k string, def int64) int64 {
		if v := g(k); v != "" {
			if x, err := strconv.ParseInt(v, 10, 64); err == nil && x >= 0 {
				return x
			}
		}
		return def
	}
	c := Config{Excluded: parseIDs(g("excluded")), ExcludeStaff: g("exclude_staff") == "1", WindowDays: int(n("window_days", 30)), Rank: map[string]Thresholds{}}
	for _, r := range Ladder[1:] {
		def := DefaultThresholds(r)
		c.Rank[r] = Thresholds{VoiceHours: n("th."+r+".voice_hours", def.VoiceHours), Messages: n("th."+r+".messages", def.Messages), Events: n("th."+r+".events", def.Events)}
	}
	return c
}

func saveConfig(ctx context.Context, d commands.Deps, guildID, key, val string) error {
	return db.SetConfig(ctx, d.DB, guildID, "activity."+key, val)
}
