package events

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/squeaky-joe/star-junkie/internal/commands"
	"github.com/squeaky-joe/star-junkie/internal/db"
)

func mustLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	l, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestNextOccurrenceWeeklyAcrossDST(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	anchor := time.Date(2026, 3, 1, 20, 0, 0, 0, ny) // Sunday 20:00 EST, DST starts Mar 8
	next, ok := nextOccurrence(anchor, repeatWeekly, ny, anchor)
	if !ok {
		t.Fatal("not ok")
	}
	if h, m, _ := next.In(ny).Clock(); h != 20 || m != 0 {
		t.Errorf("wall clock drifted: %v", next.In(ny))
	}
	want := time.Date(2026, 3, 9, 0, 0, 0, 0, time.UTC) // 20:00 EDT = 00:00 UTC next day
	if _, _, d := next.UTC().Date(); d != 9 || next.UTC().Hour() != 0 {
		t.Errorf("got %v want %v", next.UTC(), want)
	}
	if next.Sub(anchor) != 7*24*time.Hour-time.Hour {
		t.Errorf("week across spring-forward should be 167h, got %v", next.Sub(anchor))
	}
}

func TestNextOccurrenceBiweeklyFallBack(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	anchor := time.Date(2026, 10, 25, 19, 30, 0, 0, ny) // DST ends Nov 1
	next, _ := nextOccurrence(anchor, repeatBiweekly, ny, anchor)
	if !next.Equal(time.Date(2026, 11, 8, 19, 30, 0, 0, ny)) {
		t.Errorf("got %v", next.In(ny))
	}
	if next.Sub(anchor) != 14*24*time.Hour+time.Hour {
		t.Errorf("fall back should add an hour, got %v", next.Sub(anchor))
	}
}

func TestNextOccurrenceMonthlyClamps(t *testing.T) {
	utc := time.UTC
	anchor := time.Date(2026, 1, 31, 18, 0, 0, 0, utc)
	want := []time.Time{
		time.Date(2026, 2, 28, 18, 0, 0, 0, utc),
		time.Date(2026, 3, 31, 18, 0, 0, 0, utc), // no drift after a short month
		time.Date(2026, 4, 30, 18, 0, 0, 0, utc),
	}
	after := anchor
	for _, w := range want {
		got, ok := nextOccurrence(anchor, repeatMonthly, utc, after)
		if !ok || !got.Equal(w) {
			t.Fatalf("got %v want %v", got, w)
		}
		after = got
	}
	// December rolls into the next year.
	got, _ := nextOccurrence(time.Date(2026, 12, 15, 9, 0, 0, 0, utc), repeatMonthly, utc, time.Date(2026, 12, 15, 9, 0, 0, 0, utc))
	if !got.Equal(time.Date(2027, 1, 15, 9, 0, 0, 0, utc)) {
		t.Errorf("year rollover: %v", got)
	}
}

func TestNextOccurrenceSkipsMissed(t *testing.T) {
	utc := time.UTC
	anchor := time.Date(2026, 1, 1, 12, 0, 0, 0, utc)
	now := time.Date(2026, 2, 20, 0, 0, 0, 0, utc) // bot was off for weeks
	got, _ := nextOccurrence(anchor, repeatWeekly, utc, now)
	if !got.After(now) || got.Sub(now) > 7*24*time.Hour || got.Weekday() != anchor.Weekday() {
		t.Errorf("got %v", got)
	}
	if _, ok := nextOccurrence(anchor, "", utc, now); ok {
		t.Error("empty repeat should not recur")
	}
}

func TestParseOffsets(t *testing.T) {
	got, err := parseOffsets("10, 60,10")
	if err != nil || !slices.Equal(got, []int{60, 10}) {
		t.Errorf("got %v %v", got, err)
	}
	if got, err := parseOffsets("off"); err != nil || got != nil {
		t.Errorf("off: %v %v", got, err)
	}
	for _, bad := range []string{"", "abc", "0", "1441", "1,2,3,4,5,6"} {
		if _, err := parseOffsets(bad); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
	if formatOffsets([]int{60, 10}) != "60,10" || formatOffsets(nil) != "off" {
		t.Error("formatOffsets")
	}
}

func TestDueOffsets(t *testing.T) {
	start := time.Date(2026, 6, 1, 20, 0, 0, 0, time.UTC)
	offs := []int{60, 10}
	cases := []struct {
		name     string
		before   time.Duration // now = start - before
		sent     map[int]bool
		wantSend int
		wantMark []int
	}{
		{"too early", 2 * time.Hour, nil, 0, nil},
		{"hour mark", 59 * time.Minute, nil, 60, []int{60}},
		{"hour already sent", 30 * time.Minute, map[int]bool{60: true}, 0, nil},
		{"ten mark", 9 * time.Minute, map[int]bool{60: true}, 10, []int{10}},
		{"downtime: only closest announced, both marked", 5 * time.Minute, nil, 10, []int{60, 10}},
		{"all sent", time.Minute, map[int]bool{60: true, 10: true}, 0, nil},
		{"after start", -time.Minute, nil, 0, nil},
	}
	for _, c := range cases {
		send, mark := dueOffsets(start, start.Add(-c.before), offs, c.sent)
		if send != c.wantSend || !slices.Equal(mark, c.wantMark) {
			t.Errorf("%s: send=%d mark=%v, want %d %v", c.name, send, mark, c.wantSend, c.wantMark)
		}
	}
}

func TestRenderEmbedRSVPs(t *testing.T) {
	ev := event{ID: 7, Title: "Cargo run", Start: time.Unix(1_800_000_000, 0), Repeat: repeatWeekly, Status: "active"}
	e := renderEmbed(ev, map[string][]string{"going": {"1", "2"}, "maybe": {"3"}})
	if len(e.Fields) != 3 {
		t.Fatalf("fields: %d", len(e.Fields))
	}
	if !strings.Contains(e.Fields[0].Name, "(2)") || e.Fields[0].Value != "<@1> <@2>" {
		t.Errorf("going: %+v", e.Fields[0])
	}
	if !strings.Contains(e.Fields[1].Name, "(1)") || e.Fields[1].Value != "<@3>" {
		t.Errorf("maybe: %+v", e.Fields[1])
	}
	if !strings.Contains(e.Fields[2].Name, "(0)") || e.Fields[2].Value != "—" {
		t.Errorf("no: %+v", e.Fields[2])
	}
	if !strings.Contains(e.Description, "Repeats every week") {
		t.Errorf("desc: %q", e.Description)
	}
	ev.Status = "cancelled"
	if c := renderEmbed(ev, nil); !strings.HasPrefix(c.Title, "❌ Cancelled") || len(c.Fields) != 0 {
		t.Errorf("cancelled: %+v", c)
	}
	many := make([]string, 30)
	for i := range many {
		many[i] = "9"
	}
	if f := renderEmbed(ev, map[string][]string{"going": many}); ev.Status == "active" && !strings.Contains(f.Fields[0].Value, "+5 more") {
		t.Error("overflow")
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

func TestInsertEventAndReminderClaims(t *testing.T) {
	ctx := context.Background()
	d := testDeps(t)
	now := time.Date(2026, 6, 1, 19, 30, 0, 0, time.UTC)

	// Starts in 30 min: the 60-minute reminder is already past, the 10-minute one isn't.
	ev := event{GuildID: "g", Title: "Run", Start: now.Add(30 * time.Minute), ChannelID: "c", Creator: "u", Status: "active",
		Repeat: repeatWeekly, RepeatTZ: "UTC", RepeatAnchor: now.Add(30 * time.Minute).Unix()}
	if err := insertEvent(ctx, d, &ev, now); err != nil {
		t.Fatal(err)
	}
	if ev.ID == 0 {
		t.Fatal("no id")
	}
	got, err := loadEvent(ctx, d, "g", ev.ID)
	if err != nil || got.Repeat != repeatWeekly || got.RepeatTZ != "UTC" || got.RepeatAnchor != ev.RepeatAnchor {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	sent := sentOffsets(ctx, d, ev.ID)
	if !sent[60] || sent[10] {
		t.Errorf("sent after insert: %v", sent)
	}
	// A restart (a second claim of the same reminder) must not win again.
	if ok, _ := claimReminder(ctx, d, ev.ID, 10, now); !ok {
		t.Error("first claim should win")
	}
	if ok, _ := claimReminder(ctx, d, ev.ID, 10, now); ok {
		t.Error("second claim must lose")
	}

	// Custom config changes the offsets used.
	if err := db.SetConfig(ctx, d.DB, "g", cfgReminders, "30,5"); err != nil {
		t.Fatal(err)
	}
	if o := guildOffsets(ctx, d, "g"); !slices.Equal(o, []int{30, 5}) {
		t.Errorf("offsets: %v", o)
	}
	if o := guildOffsets(ctx, d, "other"); !slices.Equal(o, []int{60, 10}) {
		t.Errorf("default offsets: %v", o)
	}
}

func TestRSVPsGrouped(t *testing.T) {
	ctx := context.Background()
	d := testDeps(t)
	ev := event{GuildID: "g", Title: "Run", Start: time.Now().Add(time.Hour), ChannelID: "c", Creator: "u"}
	if err := insertEvent(ctx, d, &ev, time.Now()); err != nil {
		t.Fatal(err)
	}
	for i, st := range []string{"going", "maybe", "going", "no"} {
		_, err := d.DB.ExecContext(ctx, `INSERT INTO event_rsvps (event_id, user_id, status, updated_at) VALUES (?, ?, ?, ?)`, ev.ID, string(rune('a'+i)), st, i)
		if err != nil {
			t.Fatal(err)
		}
	}
	r := rsvps(ctx, d, ev.ID)
	if !slices.Equal(r["going"], []string{"a", "c"}) || !slices.Equal(r["maybe"], []string{"b"}) || !slices.Equal(r["no"], []string{"d"}) {
		t.Errorf("rsvps: %v", r)
	}
}
