package wiki

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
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
			{"name":"Hurston","type":"PLANET","habitable":true,"size":11853,"sensor":{"danger":4},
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
	if got["Affiliation"] != "UEE" || got["Habitable"] != "Yes" || got["Size (km)"] != "11853" || got["Danger"] != "4" || e.Description != "A wealth of ore." {
		t.Fatalf("bad embed: %v / %q", got, e.Description)
	}
	if _, err := c.list(context.Background(), res, "HURSTON"); err != nil || hits != 1 {
		t.Fatalf("second lookup should be cached (hits=%d, err=%v)", hits, err)
	}
}
