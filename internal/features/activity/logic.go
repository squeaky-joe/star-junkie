package activity

import (
	"fmt"
	"strings"
	"time"
)

const dayFmt = "2006-01-02"

// maxCredit caps how much time one flush may credit. The ticker runs every minute,
// so anything larger means the bot was down or stalled and the gap shouldn't count.
const maxCredit = 5 * time.Minute

// Stats is one member's totals over a period.
type Stats struct {
	VoiceSecs int64
	Messages  int64
	Events    int64
}

// Thresholds is what a member needs to be suggested for a rank. 0 means "not required".
type Thresholds struct {
	VoiceHours int64
	Messages   int64
	Events     int64
}

// Config is a guild's activity settings.
type Config struct {
	Excluded     map[string]bool // channel IDs that earn nothing
	ExcludeStaff bool
	WindowDays   int // days thresholds are measured over; 0 = all time
	Rank         map[string]Thresholds
}

// Ladder is the rank order, lowest first (role keys from /setup). Founder is never suggested.
var Ladder = []string{"guest", "junkie", "copilot"}

var rankNames = map[string]string{"guest": "Guest", "junkie": "Star Junkie", "copilot": "Co-Pilot", "founder": "Founder"}

// DefaultThresholds are used until staff change them with /activity config.
func DefaultThresholds(target string) Thresholds {
	switch target {
	case "junkie":
		return Thresholds{VoiceHours: 2, Messages: 25}
	case "copilot":
		return Thresholds{VoiceHours: 20, Messages: 200, Events: 3}
	}
	return Thresholds{}
}

// NextRank returns the rank above the highest ladder rank the member holds, or "" if they are at the top / have none.
func NextRank(roleKeys map[string]bool) string {
	cur := -1
	for idx, k := range Ladder {
		if roleKeys[k] {
			cur = idx
		}
	}
	if cur < 0 || cur+1 >= len(Ladder) {
		return ""
	}
	return Ladder[cur+1]
}

// Evaluate reports whether stats meet the thresholds and, if not, what is missing.
// A threshold with every field 0 is never met, so an unconfigured rank suggests nobody.
func Evaluate(s Stats, t Thresholds) (met bool, missing []string) {
	if t == (Thresholds{}) {
		return false, []string{"no thresholds set"}
	}
	if t.VoiceHours > 0 && s.VoiceSecs < t.VoiceHours*3600 {
		missing = append(missing, fmt.Sprintf("%s more voice", FormatDuration(t.VoiceHours*3600-s.VoiceSecs)))
	}
	if t.Messages > 0 && s.Messages < t.Messages {
		missing = append(missing, fmt.Sprintf("%d more messages", t.Messages-s.Messages))
	}
	if t.Events > 0 && s.Events < t.Events {
		missing = append(missing, fmt.Sprintf("%d more events", t.Events-s.Events))
	}
	return len(missing) == 0, missing
}

// FormatDuration renders seconds as "3h 05m" / "12m".
func FormatDuration(secs int64) string {
	if secs < 0 {
		secs = 0
	}
	h, m := secs/3600, secs%3600/60
	if h == 0 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dh %02dm", h, m)
}

// Period resolves "week", "month" or "all" to the first UTC day included ("" = no lower bound) and a label.
func Period(name string, now time.Time) (sinceDay, label string, ok bool) {
	switch name {
	case "week", "":
		return now.UTC().AddDate(0, 0, -6).Format(dayFmt), "last 7 days", true
	case "month":
		return now.UTC().AddDate(0, 0, -29).Format(dayFmt), "last 30 days", true
	case "all":
		return "", "all time", true
	}
	return "", "", false
}

// WindowStart is the first UTC day of a N-day window ending today (N<=0 means all time).
func WindowStart(days int, now time.Time) string {
	if days <= 0 {
		return ""
	}
	return now.UTC().AddDate(0, 0, -(days - 1)).Format(dayFmt)
}

// DayStartUnix converts a "YYYY-MM-DD" day to unix seconds (0 for "").
func DayStartUnix(day string) int64 {
	if day == "" {
		return 0
	}
	t, err := time.Parse(dayFmt, day)
	if err != nil {
		return 0
	}
	return t.Unix()
}

// DaySecs is seconds credited to one UTC day.
type DaySecs struct {
	Day  string
	Secs int64
}

// CloseOut works out how much voice time to credit when flushing a session
// (periodically, on leave, or when closing a stale one): from lastSeen up to now,
// capped at maxCredit so downtime isn't counted, and split at UTC midnights.
func CloseOut(lastSeen, now time.Time) []DaySecs {
	if !now.After(lastSeen) {
		return nil
	}
	end := now
	if end.Sub(lastSeen) > maxCredit {
		end = lastSeen.Add(maxCredit)
	}
	var out []DaySecs
	cur := lastSeen.UTC()
	for cur.Before(end) {
		next := time.Date(cur.Year(), cur.Month(), cur.Day()+1, 0, 0, 0, 0, time.UTC)
		if next.After(end) {
			next = end
		}
		out = append(out, DaySecs{cur.Format(dayFmt), int64(next.Sub(cur) / time.Second)})
		cur = next
	}
	return out
}

func parseIDs(s string) map[string]bool {
	m := map[string]bool{}
	for _, id := range strings.Split(s, ",") {
		if id = strings.TrimSpace(id); id != "" {
			m[id] = true
		}
	}
	return m
}

func joinIDs(m map[string]bool) string {
	ids := make([]string, 0, len(m))
	for id, on := range m {
		if on {
			ids = append(ids, id)
		}
	}
	// stable order so the stored value doesn't churn
	for a := 1; a < len(ids); a++ {
		for b := a; b > 0 && ids[b] < ids[b-1]; b-- {
			ids[b], ids[b-1] = ids[b-1], ids[b]
		}
	}
	return strings.Join(ids, ",")
}
