package wiki

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/squeaky-joe/star-junkie/internal/commands"
)

func TestListPickEmbed(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path != "/api/celestial-objects" || r.URL.Query().Get("filter[name]") != "Hurston" {
			t.Errorf("unexpected request %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"data":[
			{"name":"Access","type":"STATION"},
			{"name":"Hurston","type":"PLANET","habitable":true,"size":11853,"sensor":{"danger":4},"web_url":"https://x/hurston","updated_at":"2026-01-02T03:04:05Z",
			 "affiliation":{"name":"UEE"},"description":{"en_EN":"A wealth of ore."},"jumppoints":null}]}`))
	}))
	defer srv.Close()

	c := &client{base: srv.URL, http: srv.Client(), memo: map[string]entry{}}
	res := resources[8] // planet
	if res.sub != "planet" {
		t.Fatalf("resources reordered: %s", res.sub)
	}
	rows, err := c.list(context.Background(), res, "Hurston")
	if err != nil {
		t.Fatal(err)
	}
	m := pick(rows, "hurston") // exact match beats the first row
	if nameOf(m) != "Hurston" {
		t.Fatalf("picked %q", nameOf(m))
	}
	if nameOf(pick(rows, "hurst")) != "Hurston" { // partial name beats an unrelated first row
		t.Fatal("partial match not preferred")
	}
	e := embed(res, m)
	got := map[string]string{}
	for _, f := range e.Fields {
		got[f.Name] = f.Value
	}
	if got["Affiliation"] != "UEE" || got["Habitable"] != "Yes" || got["Size (km)"] != "11,853" || got["Danger"] != "4" || e.Description != "A wealth of ore." {
		t.Fatalf("bad embed: %v / %q", got, e.Description)
	}
	if e.URL != "https://x/hurston" || e.Color != commands.ColorCream || e.Timestamp != "2026-01-02T03:04:05Z" {
		t.Fatalf("bad frame: %q %x %q", e.URL, e.Color, e.Timestamp)
	}
	if _, err := c.list(context.Background(), res, "HURSTON"); err != nil || hits != 1 {
		t.Fatalf("second lookup should be cached (hits=%d, err=%v)", hits, err)
	}
}

func TestRichEmbed(t *testing.T) {
	var mission, item resource
	for _, r := range resources {
		switch r.sub {
		case "mission":
			mission = r
		case "item":
			item = r
		}
	}
	e := embed(mission, map[string]any{"title": "Haul", "reward_min": 12000.0, "reward_max": 20000.0, "reward_currency": "aUEC"})
	if e.Color != commands.ColorOrange || len(e.Fields) == 0 || e.Fields[0].Name != "Reward" || e.Fields[0].Value != "12,000 – 20,000 aUEC" {
		t.Fatalf("mission reward: %+v", e.Fields)
	}
	e = embed(item, map[string]any{
		"name": "Helmet", "manufacturer": map[string]any{"name": "Behring"}, "mass": 1500.0, "classification_label": strings.Repeat("long ", 12),
		"images": []any{map[string]any{"thumbnail_url": "https://img/x.webp"}},
	})
	if e.Author == nil || e.Author.Name != "Behring" || e.Image == nil || e.Image.URL != "https://img/x.webp" {
		t.Fatalf("author/image: %+v %+v", e.Author, e.Image)
	}
	for _, f := range e.Fields {
		if f.Name == "Mass" && f.Value != "1,500" {
			t.Errorf("mass %q", f.Value)
		}
		if f.Name == "Class" && f.Inline {
			t.Error("long value should be full width")
		}
	}
}
