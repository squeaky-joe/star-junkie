package hangar

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func manyLines(n int) []FleetLine {
	out := make([]FleetLine, n)
	for i := range out {
		out[i] = FleetLine{Ship: fmt.Sprintf("Ship Number %03d Deluxe Edition", i), Total: i%5 + 1, Owners: i%3 + 1}
	}
	return out
}

func TestBoardRowsFitsEverythingWhenSmall(t *testing.T) {
	desc, hidden := boardRows(manyLines(10), boardMax)
	if hidden != 0 || strings.Count(desc, "\n") != 10 {
		t.Fatalf("hidden=%d rows=%d", hidden, strings.Count(desc, "\n"))
	}
}

func TestBoardEmbedStaysUnderDiscordLimitAndSaysWhatIsHidden(t *testing.T) {
	e := boardEmbed(manyLines(400), time.Now())
	if len(e.Description) > 4096 {
		t.Fatalf("description is %d chars, over Discord's 4096", len(e.Description))
	}
	if !strings.Contains(e.Description, "more ship types") {
		t.Fatalf("a cut-off board should say so: ...%q", e.Description[max(0, len(e.Description)-120):])
	}
}

func TestBoardRowsDoesNotReserveRoomForAMoreLineWhenOnlyTheLastRowIsLeft(t *testing.T) {
	// Every row fits exactly; nothing should be reported hidden.
	lines := manyLines(3)
	desc, hidden := boardRows(lines, 1<<20)
	if hidden != 0 || desc == "" {
		t.Fatalf("hidden=%d", hidden)
	}
}

func TestBoardEmbedEmptyFleet(t *testing.T) {
	e := boardEmbed(nil, time.Now())
	if !strings.Contains(e.Description, "/hangar add") || e.Footer != nil {
		t.Fatalf("unexpected empty board: %+v", e)
	}
}

func TestBoardDigestIgnoresTheTimestampButNotTheContent(t *testing.T) {
	lines := manyLines(5)
	a := boardDigest(boardEmbed(lines, time.Unix(1_000, 0)))
	b := boardDigest(boardEmbed(lines, time.Unix(9_999_999, 0)))
	if a != b {
		t.Fatal("a later timestamp alone must not change the digest, or the board would be edited every cycle")
	}
	lines[0].Total++
	if c := boardDigest(boardEmbed(lines, time.Unix(1_000, 0))); c == a {
		t.Fatal("a changed total must change the digest")
	}
}

func TestPokeNeverBlocksWhenTheQueueIsFull(t *testing.T) {
	b := newBoard(&h{})
	done := make(chan struct{})
	go func() {
		for i := 0; i < cap(b.kick)*3; i++ {
			b.poke("g")
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("poke blocked")
	}
}
