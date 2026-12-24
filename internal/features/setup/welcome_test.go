package setup

import (
	"strings"
	"testing"

	"github.com/squeaky-joe/star-junkie/internal/commands"
)

func TestWelcomePostIsInTheLayoutAndPointsAtTheOrgAndApply(t *testing.T) {
	p, ok := welcomePost()
	if !ok {
		t.Fatal("no welcome post in the layout")
	}
	for _, want := range []string{commands.OrgURL, "/apply"} {
		if !strings.Contains(p.Body, want) {
			t.Errorf("welcome body is missing %q", want)
		}
	}
}

func TestPostEmbedFillsChannelPlaceholders(t *testing.T) {
	p, _ := welcomePost()
	e := postEmbed(p, map[string]string{"rules": "<#1>", "get-roles": "<#2>", "introductions": "<#3>"})
	if strings.Contains(e.Description, "#{") {
		t.Fatalf("placeholders left in: %s", e.Description)
	}
	for _, want := range []string{"<#1>", "<#2>", "<#3>"} {
		if !strings.Contains(e.Description, want) {
			t.Errorf("missing mention %s", want)
		}
	}
	if e.Title != p.Title {
		t.Errorf("title = %q", e.Title)
	}
}
