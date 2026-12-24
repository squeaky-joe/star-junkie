package news

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

const rssSample = `<?xml version="1.0"?><rss version="2.0"><channel><title>x</title>
<item><title>Alpha &amp; 4.0</title><link>https://rsi.test/a</link><guid>g-a</guid><pubDate>Mon, 02 Jan 2026 15:04:05 +0000</pubDate><description>&lt;p&gt;Hello &lt;b&gt;pilots&lt;/b&gt;&lt;/p&gt;</description></item>
<item><title>Older</title><link>https://rsi.test/b</link></item>
<item></item>
</channel></rss>`

const atomSample = `<feed xmlns="http://www.w3.org/2005/Atom"><entry><id>tag:1</id><title>Outage</title>
<link rel="alternate" href="https://status.test/1"/><updated>2026-01-02T15:04:05Z</updated><content>Down &lt;i&gt;now&lt;/i&gt;</content></entry></feed>`

func TestParseRSS(t *testing.T) {
	items, err := ParseFeed([]byte(rssSample))
	if err != nil || len(items) != 2 {
		t.Fatalf("got %v, %v", items, err)
	}
	a := items[0]
	if a.Key != "g-a" || a.Title != "Alpha & 4.0" || a.Summary != "Hello pilots" || a.Published.IsZero() {
		t.Errorf("bad item: %+v", a)
	}
	if items[1].Key != "https://rsi.test/b" {
		t.Errorf("link should be key fallback: %+v", items[1])
	}
}

func TestParseAtom(t *testing.T) {
	items, err := ParseFeed([]byte(atomSample))
	if err != nil || len(items) != 1 {
		t.Fatalf("got %v, %v", items, err)
	}
	if it := items[0]; it.Key != "tag:1" || it.Link != "https://status.test/1" || it.Summary != "Down now" || it.Published.IsZero() {
		t.Errorf("bad item: %+v", it)
	}
}

func TestParseGarbage(t *testing.T) {
	if _, err := ParseFeed([]byte("<html>nope</html>")); err == nil {
		t.Error("expected error")
	}
}

func TestNewItemsAndPlan(t *testing.T) {
	items := []Item{{Key: "c"}, {Key: "b"}, {Key: "b"}, {Key: "a"}}
	got := NewItems(items, map[string]bool{"a": true})
	if keys(got) == nil || !reflect.DeepEqual(keys(got), []string{"b", "c"}) {
		t.Errorf("NewItems = %v", keys(got))
	}
	post, mark := Plan(items, map[string]bool{}, false)
	if len(post) != 0 || len(mark) != 3 {
		t.Errorf("unseeded plan should only mark: %v %v", post, mark)
	}
	post, _ = Plan(items, map[string]bool{"a": true}, true)
	if !reflect.DeepEqual(keys(post), []string{"b", "c"}) {
		t.Errorf("post = %v", keys(post))
	}
	many := make([]Item, 9)
	for i := range many {
		many[i] = Item{Key: string(rune('z' - i))} // newest first
	}
	post, mark = Plan(many, nil, true)
	if len(post) != maxPostsPerRun || len(mark) != 9 {
		t.Errorf("cap: post %d mark %d", len(post), len(mark))
	}
	if post[len(post)-1].Key != "z" {
		t.Errorf("newest should post last: %v", keys(post))
	}
}

func keys(its []Item) []string {
	var k []string
	for _, i := range its {
		k = append(k, i.Key)
	}
	return k
}

func TestParseHelpers(t *testing.T) {
	if got := ParseInterval(""); got != defaultInterval {
		t.Error(got)
	}
	if got := ParseInterval("5s"); got != minInterval {
		t.Error(got)
	}
	if got := ParseInterval("30m"); got != 30*time.Minute {
		t.Error(got)
	}
	s := ParseSources("a|Alpha|https://x/a; bad ;b|Beta|ftp://x;C|Gamma|http://x/c")
	if len(s) != 2 || s[0].Key != "a" || s[1].Key != "c" {
		t.Errorf("%+v", s)
	}
	if Shorten("abcdef", 4) != "abc…" {
		t.Error(Shorten("abcdef", 4))
	}
}

func TestFetchRetriesThenSucceeds(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) < 3 {
			http.Error(w, "boom", http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(rssSample))
	}))
	defer srv.Close()
	f := &Fetcher{Client: srv.Client(), Backoff: time.Millisecond}
	items, err := f.Fetch(context.Background(), srv.URL)
	if err != nil || len(items) != 2 || n.Load() != 3 {
		t.Fatalf("items %d err %v calls %d", len(items), err, n.Load())
	}
}

func TestFetchNoRetryOn404AndSizeLimit(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		if r.URL.Path == "/big" {
			_, _ = w.Write(make([]byte, maxBody+10))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	f := &Fetcher{Client: srv.Client(), Backoff: time.Millisecond}
	if _, err := f.Fetch(context.Background(), srv.URL+"/x"); err == nil || n.Load() != 1 {
		t.Errorf("404: err %v calls %d", err, n.Load())
	}
	if _, err := f.Fetch(context.Background(), srv.URL+"/big"); err == nil {
		t.Error("expected size error")
	}
}
