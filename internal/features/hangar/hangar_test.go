package hangar

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/squeaky-joe/star-junkie/internal/db"
)

func TestResolveShip(t *testing.T) {
	sugg := []string{"Aegis Avenger Titan", "Aegis Avenger Warlock"}
	if got, ok := resolveShip("aegis avenger titan", sugg); !ok || got != "Aegis Avenger Titan" {
		t.Errorf("exact = %q %v", got, ok)
	}
	if _, ok := resolveShip("avenger", sugg); ok {
		t.Error("ambiguous input should not resolve")
	}
	if got, ok := resolveShip("titan", sugg[:1]); !ok || got != sugg[0] {
		t.Errorf("single containing match = %q %v", got, ok)
	}
	if _, ok := resolveShip("", sugg); ok {
		t.Error("empty should not resolve")
	}
	if _, ok := resolveShip("zzz", nil); ok {
		t.Error("no suggestions should not resolve")
	}
}

func TestCleanNickAndPaging(t *testing.T) {
	if got := cleanNick("  Old   Faithful "); got != "Old Faithful" {
		t.Errorf("cleanNick = %q", got)
	}
	if got := cleanNick(strings.Repeat("x", 50)); len(got) != nickMax {
		t.Errorf("cleanNick length = %d", len(got))
	}
	for n, want := range map[int]int{0: 1, 1: 1, 15: 1, 16: 2, 31: 3} {
		if got := pageCount(n); got != want {
			t.Errorf("pageCount(%d) = %d, want %d", n, got, want)
		}
	}
	if clampPage(-1, 20) != 0 || clampPage(9, 20) != 1 {
		t.Error("clampPage out of range")
	}
}

func TestFleetLinesAndEmbed(t *testing.T) {
	var lines []FleetLine
	for i := range 20 {
		lines = append(lines, FleetLine{Ship: "Ship " + string(rune('A'+i)), Total: 20 - i, Owners: 1})
	}
	if n := strings.Count(fleetLines(lines, 0), "\n"); n != pageSize {
		t.Errorf("page 0 has %d lines", n)
	}
	if n := strings.Count(fleetLines(lines, 5), "\n"); n != 20-pageSize { // clamped to the last page
		t.Errorf("last page has %d lines", n)
	}
	e, comps := fleetEmbed(lines, 0)
	if len(comps) != 1 || len(e.Description) > 4096 {
		t.Errorf("embed comps=%d desc=%d", len(comps), len(e.Description))
	}
	if _, c := fleetEmbed(lines[:3], 0); c != nil {
		t.Error("single page should have no buttons")
	}
	if e, _ := fleetEmbed(nil, 0); !strings.Contains(e.Description, "No ships") {
		t.Error("empty fleet message")
	}
}

func TestJoinCapped(t *testing.T) {
	out := joinCapped([]string{"aaaa", "bbbb", "cccc"}, 11)
	if !strings.Contains(out, "…and 1 more") || strings.Contains(out, "cccc") {
		t.Errorf("joinCapped = %q", out)
	}
	if got := joinCapped([]string{"a", "b"}, 100); got != "a\nb" {
		t.Errorf("joinCapped = %q", got)
	}
}

func TestStore(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ctx := context.Background()

	if n, err := addShip(ctx, d, "g", "u1", "Carrack", 1, "Big Boat"); err != nil || n != 1 {
		t.Fatalf("add = %d, %v", n, err)
	}
	if n, _ := addShip(ctx, d, "g", "u1", "Carrack", 2, ""); n != 3 {
		t.Errorf("stacked qty = %d", n)
	}
	if rows, _ := userShips(ctx, d, "g", "u1"); len(rows) != 1 || rows[0].Nickname != "Big Boat" {
		t.Errorf("empty nickname must keep the old one: %+v", rows)
	}
	if n, _ := addShip(ctx, d, "g", "u1", "Carrack", 500, ""); n != maxQty {
		t.Errorf("cap = %d", n)
	}
	_, _ = addShip(ctx, d, "g", "u2", "Carrack", 2, "")
	_, _ = addShip(ctx, d, "g", "u2", "Cutlass Black", 1, "")
	_, _ = addShip(ctx, d, "other", "u3", "Carrack", 7, "")

	f, _ := fleet(ctx, d, "g")
	if len(f) != 2 || f[0].Ship != "Carrack" || f[0].Total != maxQty+2 || f[0].Owners != 2 {
		t.Errorf("fleet = %+v", f)
	}
	o, _ := owners(ctx, d, "g", "carrack")
	if len(o) != 2 || o[0].UserID != "u1" {
		t.Errorf("owners = %+v", o)
	}

	if left, had, _ := removeShip(ctx, d, "g", "u2", "Carrack", 1); !had || left != 1 {
		t.Errorf("partial remove = %d %v", left, had)
	}
	if left, had, _ := removeShip(ctx, d, "g", "u2", "Carrack", 0); !had || left != 0 {
		t.Errorf("full remove = %d %v", left, had)
	}
	if _, had, _ := removeShip(ctx, d, "g", "u2", "Carrack", 0); had {
		t.Error("removing an unowned ship should report not owned")
	}
	if rows, _ := userShips(ctx, d, "g", "u2"); len(rows) != 1 || rows[0].Ship != "Cutlass Black" {
		t.Errorf("u2 ships = %+v", rows)
	}
}
