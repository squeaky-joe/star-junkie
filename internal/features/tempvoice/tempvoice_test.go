package tempvoice

import (
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{"  Raid   Room ": "Raid Room", "ok": "ok"} {
		if got, ok := cleanName(in); !ok || got != want {
			t.Errorf("cleanName(%q) = %q, %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "   ", strings.Repeat("x", 101)} {
		if _, ok := cleanName(in); ok {
			t.Errorf("cleanName(%q) should be rejected", in)
		}
	}
}

func TestParseLimit(t *testing.T) {
	for in, want := range map[string]int{"0": 0, " 5 ": 5, "99": 99} {
		if got, err := parseLimit(in); err != nil || got != want {
			t.Errorf("parseLimit(%q) = %d, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "-1", "100", "abc", "2.5"} {
		if _, err := parseLimit(in); err == nil {
			t.Errorf("parseLimit(%q) should fail", in)
		}
	}
}

func TestLocked(t *testing.T) {
	ch := &discordgo.Channel{GuildID: "g"}
	if locked(ch) {
		t.Error("no overwrites should be unlocked")
	}
	ch.PermissionOverwrites = []*discordgo.PermissionOverwrite{{ID: "g", Type: discordgo.PermissionOverwriteTypeRole, Deny: discordgo.PermissionVoiceConnect}}
	if !locked(ch) {
		t.Error("@everyone Connect deny should be locked")
	}
}
