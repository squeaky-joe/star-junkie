package events

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Repeat values stored in events.repeat ("" = one-off).
const (
	repeatWeekly   = "weekly"
	repeatBiweekly = "biweekly"
	repeatMonthly  = "monthly"
)

const (
	defaultOffsets = "60,10" // minutes before start
	maxOffsetMin   = 24 * 60
	maxOffsets     = 5
)

func validRepeat(r string) bool {
	return r == repeatWeekly || r == repeatBiweekly || r == repeatMonthly
}

func repeatLabel(r string) string {
	switch r {
	case repeatWeekly:
		return "every week"
	case repeatBiweekly:
		return "every 2 weeks"
	case repeatMonthly:
		return "every month"
	}
	return ""
}

// nthOccurrence is occurrence k (0 = the anchor itself) of a series, keeping the
// wall-clock time in loc, so a 20:00 event stays at 20:00 across DST changes.
// Monthly events keep the anchor's day, clamped to short months (Jan 31 -> Feb 28 -> Mar 31).
func nthOccurrence(anchor time.Time, repeat string, loc *time.Location, k int) time.Time {
	a := anchor.In(loc)
	y, mo, d := a.Date()
	h, mi, _ := a.Clock()
	switch repeat {
	case repeatWeekly:
		return time.Date(y, mo, d+7*k, h, mi, 0, 0, loc)
	case repeatBiweekly:
		return time.Date(y, mo, d+14*k, h, mi, 0, 0, loc)
	case repeatMonthly:
		last := time.Date(y, mo+time.Month(k)+1, 0, 0, 0, 0, 0, loc) // last day of the target month
		day := min(d, last.Day())
		return time.Date(last.Year(), last.Month(), day, h, mi, 0, 0, loc)
	}
	return a
}

// nextOccurrence returns the first occurrence of the series strictly after `after`.
// ok is false for unknown repeat values.
func nextOccurrence(anchor time.Time, repeat string, loc *time.Location, after time.Time) (time.Time, bool) {
	if !validRepeat(repeat) {
		return time.Time{}, false
	}
	for k := 1; k < 10000; k++ {
		if t := nthOccurrence(anchor, repeat, loc, k); t.After(after) {
			return t, true
		}
	}
	return time.Time{}, false
}

// parseOffsets reads "60,10" (minutes before start) into a sorted, de-duplicated list, largest first.
// "off" or "none" means no reminders before the start ping.
func parseOffsets(s string) ([]int, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "off" || s == "none" {
		return nil, nil
	}
	var out []int
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > maxOffsetMin {
			return nil, fmt.Errorf("reminder times are minutes between 1 and %d, like 60,10 (or off)", maxOffsetMin)
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("give reminder times in minutes, like 60,10 (or off)")
	}
	if len(out) > maxOffsets {
		return nil, fmt.Errorf("at most %d reminder times", maxOffsets)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(out)))
	return out, nil
}

func formatOffsets(o []int) string {
	if len(o) == 0 {
		return "off"
	}
	parts := make([]string, len(o))
	for i, n := range o {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ",")
}

// dueOffsets picks which pre-start reminder to send. Every offset whose moment has arrived
// and that isn't already sent goes in mark (so it never fires later); only the closest one
// (send, in minutes) is actually announced. send is 0 when nothing is due.
func dueOffsets(start, now time.Time, offsets []int, sent map[int]bool) (send int, mark []int) {
	if !now.Before(start) {
		return 0, nil
	}
	until := start.Sub(now)
	for _, o := range offsets {
		if sent[o] || until > time.Duration(o)*time.Minute {
			continue
		}
		mark = append(mark, o)
		if send == 0 || o < send {
			send = o
		}
	}
	return send, mark
}
