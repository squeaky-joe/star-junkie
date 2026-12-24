package activity

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/squeaky-joe/star-junkie/internal/commands"
	"github.com/squeaky-joe/star-junkie/internal/db"
)

func ts(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestPeriod(t *testing.T) {
	now := ts("2026-12-24T15:00:00Z")
	for p, want := range map[string]string{"week": "2026-12-18", "month": "2026-11-25", "all": ""} {
		got, _, ok := Period(p, now)
		if !ok || got != want {
			t.Errorf("Period(%s) = %q,%v want %q", p, got, ok, want)
		}
	}
	if _, _, ok := Period("year", now); ok {
		t.Error("year should be invalid")
	}
	if got := WindowStart(30, now); got != "2026-11-25" {
		t.Errorf("WindowStart = %q", got)
	}
	if WindowStart(0, now) != "" {
		t.Error("0 days = all time")
	}
}

func TestEvaluate(t *testing.T) {
	th := Thresholds{VoiceHours: 2, Messages: 10, Events: 1}
	if met, _ := Evaluate(Stats{VoiceSecs: 7200, Messages: 10, Events: 1}, th); !met {
		t.Error("exact thresholds should pass")
	}
	met, miss := Evaluate(Stats{VoiceSecs: 3600, Messages: 4, Events: 1}, th)
	if met || len(miss) != 2 {
		t.Errorf("met=%v missing=%v", met, miss)
	}
	if met, _ := Evaluate(Stats{VoiceSecs: 99999}, Thresholds{}); met {
		t.Error("unconfigured thresholds must suggest nobody")
	}
	if met, _ := Evaluate(Stats{Messages: 5}, Thresholds{Messages: 5}); !met {
		t.Error("0 fields are not required")
	}
}

func TestNextRank(t *testing.T) {
	cases := []struct {
		held map[string]bool
		want string
	}{
		{map[string]bool{"guest": true}, "junkie"},
		{map[string]bool{"junkie": true}, "copilot"},
		{map[string]bool{"junkie": true, "guest": true}, "copilot"},
		{map[string]bool{"copilot": true}, ""},
		{map[string]bool{"founder": true}, ""},
		{map[string]bool{}, ""},
	}
	for _, c := range cases {
		if got := NextRank(c.held); got != c.want {
			t.Errorf("NextRank(%v) = %q want %q", c.held, got, c.want)
		}
	}
}

func TestCloseOut(t *testing.T) {
	sum := func(d []DaySecs) (n int64) {
		for _, x := range d {
			n += x.Secs
		}
		return
	}
	got := CloseOut(ts("2026-12-24T10:00:00Z"), ts("2026-12-24T10:01:00Z"))
	if len(got) != 1 || got[0].Secs != 60 || got[0].Day != "2026-12-24" {
		t.Errorf("simple: %v", got)
	}
	// Crossing midnight splits across days.
	got = CloseOut(ts("2026-12-24T23:59:00Z"), ts("2026-12-25T00:01:00Z"))
	if len(got) != 2 || got[0].Secs != 60 || got[1].Secs != 60 || got[1].Day != "2026-12-25" {
		t.Errorf("midnight: %v", got)
	}
	// Long gap (bot was down) is capped.
	if n := sum(CloseOut(ts("2026-12-24T10:00:00Z"), ts("2026-12-24T18:00:00Z"))); n != int64(maxCredit/time.Second) {
		t.Errorf("cap: %d", n)
	}
	if CloseOut(ts("2026-12-24T10:00:00Z"), ts("2026-12-24T09:00:00Z")) != nil {
		t.Error("backwards clock should credit nothing")
	}
}

func TestIDs(t *testing.T) {
	m := parseIDs("b, a,,c")
	m["b"] = false
	if got := joinIDs(m); got != "a,c" {
		t.Errorf("joinIDs = %q", got)
	}
}

func testDeps(t *testing.T) commands.Deps {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return commands.Deps{DB: d, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func TestStore(t *testing.T) {
	ctx := context.Background()
	d := testDeps(t)
	now := ts("2026-12-24T12:00:00Z")

	_ = addDaily(ctx, d, "g", "u1", "2026-12-24", 0, 1)
	_ = addDaily(ctx, d, "g", "u1", "2026-12-24", 0, 1)
	_ = addDaily(ctx, d, "g", "u1", "2026-01-01", 3600, 5)
	_ = addDaily(ctx, d, "g", "u2", "2026-12-23", 120, 0)

	// session: open, flush, close
	if err := openSession(ctx, d, "g", "u2", "vc", now.Add(-3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := flushSessions(ctx, d, now.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	s, ok := getSession(ctx, d, "g", "u2")
	if !ok || !s.LastSeen.Equal(now.Add(-2*time.Minute)) {
		t.Fatalf("session after flush: %+v %v", s, ok)
	}
	if err := closeSession(ctx, d, s, now); err != nil {
		t.Fatal(err)
	}
	if _, ok := getSession(ctx, d, "g", "u2"); ok {
		t.Error("session should be gone")
	}

	// events: u1 going to a past active event, u2 going to a future one
	_, err := d.DB.ExecContext(ctx, `INSERT INTO events (id, guild_id, title, start_unix, creator_id, created_at) VALUES (1,'g','a',?,'x',0),(2,'g','b',?,'x',0)`,
		now.Add(-time.Hour).Unix(), now.Add(time.Hour).Unix())
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.DB.ExecContext(ctx, `INSERT INTO event_rsvps (event_id,user_id,status,updated_at) VALUES (1,'u1','going',0),(2,'u2','going',0),(1,'u2','maybe',0)`)
	if err != nil {
		t.Fatal(err)
	}

	week, _, _ := Period("week", now)
	st, err := AllStats(ctx, d, "g", week, now)
	if err != nil {
		t.Fatal(err)
	}
	if st["u1"].Messages != 2 || st["u1"].VoiceSecs != 0 || st["u1"].Events != 1 {
		t.Errorf("u1 week: %+v", st["u1"])
	}
	if st["u2"].VoiceSecs != 120+60+120 || st["u2"].Events != 0 {
		t.Errorf("u2 week: %+v", st["u2"])
	}
	all, _ := AllStats(ctx, d, "g", "", now)
	if all["u1"].VoiceSecs != 3600 || all["u1"].Messages != 7 {
		t.Errorf("u1 all: %+v", all["u1"])
	}

	// config round trip with defaults
	cfg := loadConfig(ctx, d, "g")
	if cfg.WindowDays != 30 || cfg.Rank["junkie"] != DefaultThresholds("junkie") {
		t.Errorf("defaults: %+v", cfg)
	}
	_ = saveConfig(ctx, d, "g", "th.junkie.messages", "99")
	_ = saveConfig(ctx, d, "g", "excluded", "c1,c2")
	cfg = loadConfig(ctx, d, "g")
	if cfg.Rank["junkie"].Messages != 99 || !cfg.Excluded["c2"] {
		t.Errorf("saved: %+v", cfg)
	}
}
