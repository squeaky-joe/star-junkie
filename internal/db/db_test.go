package db

import (
	"context"
	"path/filepath"
	"testing"
)

// Opens a fresh DB (running every migration), checks the tables exist, and that re-opening is a no-op.
func TestOpenMigrates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "bot.db")
	for range 2 {
		d, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, tbl := range []string{
			"guild_config",
			"mod_actions",
			"applications",
			"events",
			"event_rsvps",
			"event_reminders",
			"lfc_posts",
			"lfc_members",
			"voice_settings",
			"temp_voice",
			"activity_daily",
			"voice_sessions",
			"hangar_ships",
			"ops",
			"ops_ships",
			"ops_seats",
		} {
			var n int
			if err := d.QueryRow(`SELECT COUNT(*) FROM ` + tbl).Scan(&n); err != nil {
				t.Errorf("table %s: %v", tbl, err)
			}
		}
		ctx := context.Background()
		if err := SetConfig(ctx, d, "g", "k", "v1"); err != nil {
			t.Fatal(err)
		}
		if err := SetConfig(ctx, d, "g", "k", "v2"); err != nil {
			t.Fatal(err)
		}
		if v, _ := GetConfig(ctx, d, "g", "k"); v != "v2" {
			t.Errorf("GetConfig = %q", v)
		}
		if v, _ := GetConfig(ctx, d, "g", "missing"); v != "" {
			t.Errorf("missing key = %q", v)
		}
		d.Close()
	}
}

// 011 adds recurring columns with "not recurring" defaults and backfills the old 1-hour reminder flag.
func TestEventExtrasMigration(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(`INSERT INTO events (guild_id, title, start_unix, creator_id, created_at, reminded_1h) VALUES ('g', 'old', 1, 'u', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	var repeat, tz string
	var anchor, next int64
	if err := d.QueryRow(`SELECT repeat, repeat_tz, repeat_anchor, next_created FROM events`).Scan(&repeat, &tz, &anchor, &next); err != nil {
		t.Fatal(err)
	}
	if repeat != "" || tz != "" || anchor != 0 || next != 0 {
		t.Errorf("defaults: %q %q %d %d", repeat, tz, anchor, next)
	}
	// Deleting the event cascades its reminder rows.
	if _, err := d.Exec(`INSERT INTO event_reminders (event_id, offset_min, sent_at) VALUES (1, 60, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM events`); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = d.QueryRow(`SELECT COUNT(*) FROM event_reminders`).Scan(&n)
	if n != 0 {
		t.Errorf("reminders not cascaded: %d", n)
	}
}
