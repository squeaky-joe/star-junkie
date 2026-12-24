package ops

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/squeaky-joe/star-junkie/internal/db"
)

func testOp() Op {
	return Op{ID: 1, Title: "Hauling", Creator: "host", Status: StatusOpen, Ships: []Ship{{ID: 10, Name: "Cutlass", Seats: []Seat{
		{ID: 1, ShipID: 10, Role: "Pilot"}, {ID: 2, ShipID: 10, Role: "Gunner"}, {ID: 3, ShipID: 10, Role: "Gunner", UserID: "bob"},
	}}}}
}

func TestPlanClaim(t *testing.T) {
	o := testOp()
	if rel, cl, err := planClaim(o, 1, "al"); err != nil || rel != 0 || cl != 1 {
		t.Errorf("claim open: %d %d %v", rel, cl, err)
	}
	if _, _, err := planClaim(o, 3, "al"); !errors.Is(err, errTaken) {
		t.Errorf("taken: %v", err)
	}
	if rel, cl, err := planClaim(o, 3, "bob"); err != nil || rel != 3 || cl != 0 {
		t.Errorf("toggle off: %d %d %v", rel, cl, err)
	}
	if rel, cl, err := planClaim(o, 1, "bob"); err != nil || rel != 3 || cl != 1 {
		t.Errorf("move: %d %d %v", rel, cl, err)
	}
	if _, _, err := planClaim(o, 99, "al"); !errors.Is(err, errNoSeat) {
		t.Errorf("missing: %v", err)
	}
	o.Status = StatusClosed
	if _, _, err := planClaim(o, 1, "al"); !errors.Is(err, errNotOpen) {
		t.Errorf("closed: %v", err)
	}
	if _, err := planLeave(o, "bob"); !errors.Is(err, errNotOpen) {
		t.Errorf("leave closed: %v", err)
	}
	o.Status = StatusOpen
	if id, err := planLeave(o, "bob"); err != nil || id != 3 {
		t.Errorf("leave: %d %v", id, err)
	}
	if _, err := planLeave(o, "al"); !errors.Is(err, errNoneHeld) {
		t.Errorf("leave none: %v", err)
	}
}

func TestValidateSpecs(t *testing.T) {
	if n, err := validateSpecs([]SeatSpec{{"Pilot", 1}, {"Gunner", 2}}); err != nil || n != 3 {
		t.Errorf("%d %v", n, err)
	}
	if _, err := validateSpecs(nil); err == nil {
		t.Error("empty should fail")
	}
	if _, err := validateSpecs([]SeatSpec{{"Pilot", 20}, {"Marine", 6}}); err == nil {
		t.Error("26 seats should fail")
	}
}

func TestEmbedAndComponents(t *testing.T) {
	o := testOp()
	e := Embed(o)
	if len(e.Fields) != 1 || !strings.Contains(e.Fields[0].Value, "**Gunner 1** — *open*") || !strings.Contains(e.Fields[0].Value, "**Gunner 2** — <@bob>") || !strings.Contains(e.Fields[0].Value, "**Pilot** — *open*") {
		t.Errorf("fields: %q", e.Fields[0].Value)
	}
	if !strings.Contains(e.Footer.Text, "1/3") {
		t.Errorf("footer: %q", e.Footer.Text)
	}
	if got := len(Components(o)); got != 2 { // select + leave button
		t.Errorf("components: %d", got)
	}
	// Four full ships stay within 5 rows, 25 options and 100-char IDs.
	big := Op{ID: 1 << 62, Status: StatusOpen}
	for k := range MaxShips {
		sh := Ship{ID: int64(1<<62 + k), Name: strings.Repeat("x", 60)}
		for j := range MaxSeatsPerShip {
			sh.Seats = append(sh.Seats, Seat{ID: int64(j + 1), Role: "Marine", UserID: "123456789012345678"})
		}
		big.Ships = append(big.Ships, sh)
	}
	rows := Components(big)
	if len(rows) > 5 {
		t.Errorf("rows: %d", len(rows))
	}
	if n := len(Embed(big).Fields); n != MaxShips {
		t.Errorf("fields: %d", n)
	}
	for _, f := range Embed(big).Fields {
		if len(f.Value) > 1024 {
			t.Errorf("field too long: %d", len(f.Value))
		}
	}
	if len(seatMenuID(1<<62, 1<<62)) > 100 {
		t.Error("custom id too long")
	}
	o.Status = StatusCancelled
	if len(Components(o)) != 0 || !strings.Contains(Embed(o).Title, "Cancelled") {
		t.Error("cancelled op should have no components and say so")
	}
}

func TestParseWhen(t *testing.T) {
	now := time.Date(2026, 12, 1, 21, 0, 0, 0, time.UTC)
	if got, err := parseWhen("2026-12-05", "8pm", time.UTC, now); err != nil || !got.Equal(time.Date(2026, 12, 5, 20, 0, 0, 0, time.UTC)) {
		t.Errorf("%v %v", got, err)
	}
	if got, _ := parseWhen("", "20:00", time.UTC, now); !got.Equal(time.Date(2026, 12, 2, 20, 0, 0, 0, time.UTC)) {
		t.Errorf("next occurrence: %v", got)
	}
	if got, err := parseWhen("", "", time.UTC, now); err != nil || !got.IsZero() {
		t.Errorf("none: %v %v", got, err)
	}
	if _, err := parseWhen("12/05", "", time.UTC, now); err == nil {
		t.Error("bad date")
	}
	if _, err := parseWhen("", "noonish", time.UTC, now); err == nil {
		t.Error("bad time")
	}
}

func TestStore(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	id, err := createOp(ctx, d, Op{GuildID: "g", ChannelID: "c", Title: "Run", Creator: "host"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := addShip(ctx, d, "g", id, "Cutlass", nil); err == nil {
		t.Error("no seats should fail")
	}
	o, err := addShip(ctx, d, "g", id, "Cutlass", []SeatSpec{{"Pilot", 1}, {"Gunner", 2}})
	if err != nil || len(o.Ships) != 1 || len(o.Ships[0].Seats) != 3 {
		t.Fatalf("addShip: %+v %v", o, err)
	}
	if _, err := getOp(ctx, d, "other-guild", id); !errors.Is(err, errNoOp) {
		t.Errorf("guild scoping: %v", err)
	}
	seats := o.Ships[0].Seats

	if o, err = claimSeat(ctx, d, "g", id, seats[0].ID, "al"); err != nil || o.Ships[0].Seats[0].UserID != "al" {
		t.Fatalf("claim: %v", err)
	}
	if _, err = claimSeat(ctx, d, "g", id, seats[0].ID, "bob"); !errors.Is(err, errTaken) {
		t.Errorf("double claim: %v", err)
	}
	// al moves: old seat frees up.
	if o, err = claimSeat(ctx, d, "g", id, seats[1].ID, "al"); err != nil || o.Ships[0].Seats[0].UserID != "" || o.Ships[0].Seats[1].UserID != "al" {
		t.Fatalf("move: %+v %v", o, err)
	}
	if o, err = claimSeat(ctx, d, "g", id, seats[1].ID, "al"); err != nil || o.Ships[0].Seats[1].UserID != "" {
		t.Fatalf("toggle: %v", err)
	}
	if _, err = leaveSeat(ctx, d, "g", id, "al"); !errors.Is(err, errNoneHeld) {
		t.Errorf("leave none: %v", err)
	}

	// Many people race for one seat: exactly one wins.
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for k := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := claimSeat(ctx, d, "g", id, seats[2].ID, "u"+string(rune('a'+k))); err == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Errorf("winners = %d", wins)
	}

	for k := 2; k <= MaxShips; k++ {
		if _, err := addShip(ctx, d, "g", id, "Ship", []SeatSpec{{"Pilot", 1}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := addShip(ctx, d, "g", id, "One too many", []SeatSpec{{"Pilot", 1}}); !errors.Is(err, errTooMany) {
		t.Errorf("ship cap: %v", err)
	}
	if o, err = removeShip(ctx, d, "g", id, 1); err != nil || len(o.Ships) != MaxShips-1 || o.Ships[0].Name != "Ship" {
		t.Errorf("removeShip: %v", err)
	}
	if _, err = removeShip(ctx, d, "g", id, 9); !errors.Is(err, errNoSuchNum) {
		t.Errorf("bad number: %v", err)
	}

	if ops, err := listOps(ctx, d, "g", "ru", 10); err != nil || len(ops) != 1 {
		t.Errorf("listOps: %v %v", ops, err)
	}
	if err := setStatus(ctx, d, "g", id, StatusClosed); err != nil {
		t.Fatal(err)
	}
	if _, err = claimSeat(ctx, d, "g", id, seats[2].ID, "late"); !errors.Is(err, errNotOpen) {
		t.Errorf("closed claim: %v", err)
	}
	if _, err := addShip(ctx, d, "g", id, "Late", []SeatSpec{{"Pilot", 1}}); !errors.Is(err, errNotOpen) {
		t.Errorf("closed addShip: %v", err)
	}
	if ops, _ := listOps(ctx, d, "g", "", 10); len(ops) != 0 {
		t.Errorf("closed ops should not be listed: %v", ops)
	}
}
