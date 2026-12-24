// Package ops is the crew planner for operations: one message per op, seats grouped by ship,
// members claim and release seats with select menus.
package ops

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/squeaky-joe/star-junkie/internal/commands"
)

// Limits that keep one op inside Discord's message limits:
// 5 action rows = up to 4 ship selects + 1 button row; 25 options per select.
const (
	MaxShips        = 4
	MaxSeatsPerShip = 25
)

// Seat roles in the order they're shown.
var Roles = []string{"Pilot", "Co-pilot", "Gunner", "Engineer", "Medic", "Marine", "Other"}

const (
	StatusOpen      = "open"
	StatusClosed    = "closed"
	StatusCancelled = "cancelled"
)

type Seat struct {
	ID, ShipID int64
	Role       string
	Pos        int
	UserID     string // "" = open
}

type Ship struct {
	ID    int64
	Name  string
	Seats []Seat
}

type Op struct {
	ID                                            int64
	GuildID, ChannelID, MessageID, Title, Creator string
	Start                                         int64 // unix seconds, 0 = no set time
	Status                                        string
	Ships                                         []Ship
}

var (
	errNoSeat   = errors.New("that seat no longer exists")
	errTaken    = errors.New("someone else already has that seat")
	errNotOpen  = errors.New("signups are closed for this op")
	errNoneHeld = errors.New("you don't have a seat in this op")
)

// SeatSpec asks for Count seats of Role on a new ship.
type SeatSpec struct {
	Role  string
	Count int
}

// validateSpecs checks a ship's requested seats and returns the total.
func validateSpecs(specs []SeatSpec) (int, error) {
	total := 0
	for _, sp := range specs {
		if sp.Count < 0 {
			return 0, errors.New("seat counts can't be negative")
		}
		total += sp.Count
	}
	switch {
	case total == 0:
		return 0, errors.New("give the ship at least one seat")
	case total > MaxSeatsPerShip:
		return 0, fmt.Errorf("a ship can have at most %d seats", MaxSeatsPerShip)
	}
	return total, nil
}

func (o Op) seat(id int64) (Seat, bool) {
	for _, sh := range o.Ships {
		for _, se := range sh.Seats {
			if se.ID == id {
				return se, true
			}
		}
	}
	return Seat{}, false
}

// held returns the seat uid holds in this op, if any.
func (o Op) held(uid string) (Seat, bool) {
	for _, sh := range o.Ships {
		for _, se := range sh.Seats {
			if se.UserID == uid {
				return se, true
			}
		}
	}
	return Seat{}, false
}

// planClaim decides what picking a seat does. Picking your own seat releases it; picking an open seat
// claims it and releases whichever seat you held before (so a member holds one seat per op).
// release/claim are seat IDs, 0 = nothing.
func planClaim(o Op, seatID int64, uid string) (release, claim int64, err error) {
	if o.Status != StatusOpen {
		return 0, 0, errNotOpen
	}
	se, ok := o.seat(seatID)
	if !ok {
		return 0, 0, errNoSeat
	}
	switch se.UserID {
	case uid:
		return se.ID, 0, nil
	case "":
		if old, has := o.held(uid); has {
			release = old.ID
		}
		return release, se.ID, nil
	}
	return 0, 0, errTaken
}

// planLeave is the "leave my seat" button.
func planLeave(o Op, uid string) (int64, error) {
	if o.Status != StatusOpen {
		return 0, errNotOpen
	}
	se, ok := o.held(uid)
	if !ok {
		return 0, errNoneHeld
	}
	return se.ID, nil
}

// seatLabel names a seat; roles that appear more than once on the ship get a number ("Gunner 2").
func seatLabel(sh Ship, se Seat) string {
	n, idx := 0, 0
	for _, o := range sh.Seats {
		if o.Role == se.Role {
			n++
			if o.ID == se.ID {
				idx = n
			}
		}
	}
	if n > 1 {
		return fmt.Sprintf("%s %d", se.Role, idx)
	}
	return se.Role
}

func (o Op) counts() (filled, total int) {
	for _, sh := range o.Ships {
		for _, se := range sh.Seats {
			total++
			if se.UserID != "" {
				filled++
			}
		}
	}
	return
}

func trunc(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// Embed renders the op post.
func Embed(o Op) *discordgo.MessageEmbed {
	filled, total := o.counts()
	desc := "Pick your seat from the menu under each ship. Pick your own seat again to give it up."
	if o.Start > 0 {
		desc = fmt.Sprintf("🕒 <t:%d:F> (<t:%d:R>)\n", o.Start, o.Start) + desc
	}
	desc += "\nHost: <@" + o.Creator + ">"
	e := &discordgo.MessageEmbed{
		Title:       "🛰️ Op: " + trunc(o.Title, 200),
		Description: desc,
		Color:       commands.ColorTeal,
		Footer:      &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("Op #%d • %d/%d seats filled", o.ID, filled, total)},
	}
	switch o.Status {
	case StatusClosed:
		e.Color = commands.ColorOrange
		e.Footer.Text += " • Signups closed"
	case StatusCancelled:
		e.Color = 0x808080
		e.Title = "❌ Cancelled: " + trunc(o.Title, 200)
		e.Footer.Text += " • Cancelled"
	}
	if len(o.Ships) == 0 {
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "No ships yet", Value: "The host can add one with `/ops ship-add`."})
	}
	for n, sh := range o.Ships {
		var b strings.Builder
		for _, se := range sh.Seats {
			who := "*open*"
			if se.UserID != "" {
				who = "<@" + se.UserID + ">"
			}
			fmt.Fprintf(&b, "**%s** — %s\n", seatLabel(sh, se), who)
		}
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{
			Name:  fmt.Sprintf("%d · %s", n+1, trunc(sh.Name, 200)),
			Value: trunc(strings.TrimSpace(b.String()), 1024),
		})
	}
	return e
}

// Custom IDs: "ops:seat:<op>:<ship>" (select, value = seat id) and "ops:leave:<op>".
func seatMenuID(opID, shipID int64) string {
	return "ops:seat:" + strconv.FormatInt(opID, 10) + ":" + strconv.FormatInt(shipID, 10)
}
func leaveID(opID int64) string { return "ops:leave:" + strconv.FormatInt(opID, 10) }

// Components renders one select per ship plus a Leave button. Closed/cancelled ops have none.
func Components(o Op) []discordgo.MessageComponent {
	rows := []discordgo.MessageComponent{}
	if o.Status != StatusOpen {
		return rows
	}
	for n, sh := range o.Ships {
		opts := make([]discordgo.SelectMenuOption, 0, len(sh.Seats))
		for _, se := range sh.Seats {
			desc := "Open"
			if se.UserID != "" {
				desc = "Taken"
			}
			opts = append(opts, discordgo.SelectMenuOption{
				Label: trunc(seatLabel(sh, se), 100), Value: strconv.FormatInt(se.ID, 10), Description: desc,
			})
		}
		if len(opts) == 0 || len(opts) > MaxSeatsPerShip {
			continue
		}
		rows = append(rows, discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{
			CustomID:    seatMenuID(o.ID, sh.ID),
			Placeholder: trunc(fmt.Sprintf("%d · %s: claim or release a seat", n+1, sh.Name), 150),
			Options:     opts,
		}}})
	}
	if len(o.Ships) > 0 {
		rows = append(rows, discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "Leave my seat", Style: discordgo.SecondaryButton, CustomID: leaveID(o.ID)},
		}})
	}
	return rows
}

// parseWhen builds a start time in loc from "YYYY-MM-DD" and a clock like "20:00" or "8pm".
// An empty date means the next occurrence of that clock time.
func parseWhen(date, clock string, loc *time.Location, now time.Time) (time.Time, error) {
	clock = strings.ToLower(strings.TrimSpace(clock))
	date = strings.TrimSpace(date)
	if date == "" && clock == "" {
		return time.Time{}, nil
	}
	h, m := 20, 0
	if clock != "" {
		ok := false
		for _, l := range []string{"15:04", "3:04pm", "3:04 pm", "3pm", "3 pm"} {
			if t, err := time.Parse(l, clock); err == nil {
				h, m, ok = t.Hour(), t.Minute(), true
				break
			}
		}
		if !ok {
			return time.Time{}, errors.New("time should look like 20:00 or 8pm")
		}
	}
	if date == "" {
		t := time.Date(now.In(loc).Year(), now.In(loc).Month(), now.In(loc).Day(), h, m, 0, 0, loc)
		if !t.After(now) {
			t = t.AddDate(0, 0, 1)
		}
		return t, nil
	}
	d, err := time.Parse("2006-01-02", date)
	if err != nil {
		return time.Time{}, errors.New("date should look like 2026-12-05")
	}
	return time.Date(d.Year(), d.Month(), d.Day(), h, m, 0, 0, loc), nil
}
