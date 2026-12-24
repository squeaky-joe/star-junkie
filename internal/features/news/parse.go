package news

import (
	"bytes"
	"encoding/xml"
	"errors"
	"html"
	"io"
	"regexp"
	"strings"
	"time"
)

// Item is one news entry, normalised from RSS or Atom.
type Item struct {
	Key       string // stable de-dupe key: guid/id, else link, else title
	Title     string
	Link      string
	Summary   string // plain text, shortened
	Published time.Time
}

type rssDoc struct {
	Items []struct {
		GUID    string `xml:"guid"`
		Title   string `xml:"title"`
		Link    string `xml:"link"`
		Desc    string `xml:"description"`
		PubDate string `xml:"pubDate"`
	} `xml:"channel>item"`
}

type atomDoc struct {
	Entries []struct {
		ID    string `xml:"id"`
		Title string `xml:"title"`
		Links []struct {
			Href string `xml:"href,attr"`
			Rel  string `xml:"rel,attr"`
		} `xml:"link"`
		Summary   string `xml:"summary"`
		Content   string `xml:"content"`
		Published string `xml:"published"`
		Updated   string `xml:"updated"`
	} `xml:"entry"`
}

var (
	tagRe = regexp.MustCompile(`(?s)<[^>]*>`)
	// Matches the root element name so we can tell RSS from Atom.
	rootRe = regexp.MustCompile(`<(rss|feed|rdf:RDF)[\s>]`)
)

// ParseFeed reads an RSS 2.0 or Atom document. Entries with no title and no link are dropped.
func ParseFeed(body []byte) ([]Item, error) {
	m := rootRe.FindSubmatch(body)
	if m == nil {
		return nil, errors.New("not an RSS or Atom feed")
	}
	var items []Item
	if string(m[1]) == "feed" {
		var d atomDoc
		if err := xmlDecode(body, &d); err != nil {
			return nil, err
		}
		for _, e := range d.Entries {
			link := ""
			for _, l := range e.Links {
				if l.Rel == "" || l.Rel == "alternate" {
					link = l.Href
					break
				}
			}
			sum := e.Summary
			if sum == "" {
				sum = e.Content
			}
			ts := e.Published
			if ts == "" {
				ts = e.Updated
			}
			items = append(items, mk(e.ID, e.Title, link, sum, ts))
		}
	} else {
		var d rssDoc
		if err := xmlDecode(body, &d); err != nil {
			return nil, err
		}
		for _, e := range d.Items {
			items = append(items, mk(e.GUID, e.Title, e.Link, e.Desc, e.PubDate))
		}
	}
	out := items[:0]
	for _, it := range items {
		if it.Title != "" || it.Link != "" {
			out = append(out, it)
		}
	}
	return out, nil
}

func xmlDecode(body []byte, v any) error {
	dec := xml.NewDecoder(bytes.NewReader(body))
	dec.Strict = false
	dec.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	return dec.Decode(v)
}

func mk(id, title, link, summary, ts string) Item {
	it := Item{
		Title:     strings.Join(strings.Fields(html.UnescapeString(title)), " "),
		Link:      strings.TrimSpace(link),
		Summary:   Shorten(StripHTML(summary), 300),
		Published: parseTime(ts),
	}
	switch {
	case strings.TrimSpace(id) != "":
		it.Key = strings.TrimSpace(id)
	case it.Link != "":
		it.Key = it.Link
	default:
		it.Key = it.Title
	}
	return it
}

func parseTime(s string) time.Time {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC1123Z, time.RFC1123, time.RFC3339, time.RFC3339Nano, "Mon, 2 Jan 2006 15:04:05 -0700", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// StripHTML removes tags and decodes entities.
func StripHTML(s string) string {
	s = tagRe.ReplaceAllString(s, " ")
	return strings.Join(strings.Fields(html.UnescapeString(s)), " ")
}

// Shorten cuts s to at most n runes, adding an ellipsis when it cuts.
func Shorten(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

// NewItems returns the items whose key is not in seen, oldest first, de-duplicated by key.
func NewItems(items []Item, seen map[string]bool) []Item {
	var out []Item
	dup := map[string]bool{}
	for _, it := range items {
		if seen[it.Key] || dup[it.Key] {
			continue
		}
		dup[it.Key] = true
		out = append(out, it)
	}
	// Feeds are newest first; post oldest first. Stable on feeds without dates.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}
