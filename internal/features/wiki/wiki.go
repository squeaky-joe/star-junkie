// Package wiki adds /wiki <thing> <name> for the in-game data in the Star Citizen Wiki API
// (ships, items, weapons, armor, food, commodities, blueprints, missions, locations, planets,
// systems, lore, manufacturers), with live autocomplete. Ships live in ships.go and ship_api.go.
package wiki

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/squeaky-joe/star-junkie/internal/commands"
)

const credit = "Data: Star Citizen Wiki (star-citizen.wiki)"

type field struct{ label, path string } // path is dotted: "manufacturer.name"

// resource is one /wiki subcommand. filter is the query parameter that name-searches the endpoint
// (it differs per endpoint; see https://api.star-citizen.wiki/api/openapi).
type resource struct {
	sub, label, path, filter string
	fields                   []field
}

var resources = []resource{
	{"item", "In-game item", "items", "query", []field{{"Type", "type_label"}, {"Sub-type", "sub_type_label"}, {"Class", "classification_label"}, {"Size", "size"}, {"Grade", "grade"}, {"Mass", "mass"}, {"Rarity", "rarity"}, {"Craftable", "is_craftable"}}},
	{"weapon", "FPS weapon", "weapons", "query", []field{{"Type", "personal_weapon.type"}, {"Damage class", "personal_weapon.class"}, {"Magazine", "personal_weapon.magazine_size"}, {"Size", "size"}, {"Mass", "mass"}, {"Rarity", "rarity"}, {"Craftable", "is_craftable"}}},
	{"armor", "Armor and clothing", "armor", "query", []field{{"Slot", "classification_label"}, {"Size", "size"}, {"Mass", "mass"}, {"Rarity", "rarity"}, {"Craftable", "is_craftable"}}},
	{"food", "Food and drink", "food", "query", []field{{"Kind", "sub_type_label"}, {"Hunger", "food.nutrition.hunger"}, {"Mass", "mass"}}},
	{"commodity", "Commodity", "commodities", "query", []field{{"Group", "commodity_groups"}, {"Tier", "tier"}, {"Density (g/cc)", "density_g_per_cc"}, {"Box sizes (SCU)", "box_sizes_scu"}, {"Mineable", "is_mineable"}, {"Where", "locations"}}},
	{"blueprint", "Crafting blueprint", "blueprints", "query", []field{{"Makes", "output_name"}, {"Craft time", "craft_time_label"}, {"Ingredients", "ingredients"}, {"Unlocked by default", "is_available_by_default"}, {"Missions that unlock it", "unlocking_missions_count"}}},
	{"mission", "Mission", "missions", "title", []field{{"Giver", "mission_giver"}, {"Legality", "legality_label"}, {"Combat", "has_combat"}, {"Hauling", "has_hauling"}, {"Cooldown", "cooldown_label"}, {"Systems", "star_systems"}}},
	{"location", "Location", "locations", "query", []field{{"System", "system"}, {"Parent", "parent.name"}, {"Type", "type.name"}, {"Jurisdiction", "jurisdiction"}, {"Affiliation", "affiliation"}, {"Missions here", "mission_count"}}},
	{"planet", "Planet, moon or star", "celestial-objects", "name", []field{{"Designation", "designation"}, {"Type", "type"}, {"Kind", "sub_type.name"}, {"Affiliation", "affiliation.name"}, {"Habitable", "habitable"}, {"Size (km)", "size"}, {"Orbit period", "orbit_period"}, {"Population", "sensor.population"}, {"Economy", "sensor.economy"}, {"Danger", "sensor.danger"}}},
	{"system", "Star system", "starsystems", "name", []field{{"Type", "type"}, {"Affiliation", "affiliation.name"}, {"Stars", "aggregated.stars"}, {"Planets", "aggregated.planets"}, {"Population", "aggregated.population"}, {"Economy", "aggregated.economy"}, {"Danger", "aggregated.danger"}}},
	{"lore", "Galactapedia article", "galactapedia", "title", []field{{"Category", "category"}, {"Tags", "tag"}}},
	{"manufacturer", "Manufacturer", "manufacturers", "name", []field{{"Code", "code"}}},
}

// ---- tolerant reading of loosely typed JSON ----

func get(m map[string]any, path string) any {
	var cur any = m
	for _, k := range strings.Split(path, ".") {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[k]
	}
	return cur
}

// format turns any JSON value into short display text; "" means "don't show it".
func format(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case float64:
		if t == 0 {
			return ""
		}
		if t == math.Trunc(t) && math.Abs(t) >= 1000 {
			return group(int64(t))
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		if t {
			return "Yes"
		}
	case []any:
		var parts []string
		for _, e := range t {
			if s := format(e); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ", ")
	case map[string]any:
		for _, k := range []string{"name", "title", "display_name", "label"} {
			if s := format(t[k]); s != "" {
				return s
			}
		}
	}
	return ""
}

// group writes 12345 as "12,345".
func group(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		s = "-" + s
	}
	return s
}

// text reads a string or a {"en_EN": "..."} translation map.
func text(v any) string {
	if m, ok := v.(map[string]any); ok {
		for _, k := range []string{"en_EN", "en"} {
			if s, ok := m[k].(string); ok && s != "" {
				return s
			}
		}
		return ""
	}
	s, _ := v.(string)
	return s
}

func nameOf(m map[string]any) string {
	for _, k := range []string{"name", "title", "output_name", "display_name"} {
		if s := format(m[k]); s != "" {
			return s
		}
	}
	return ""
}

func shorten(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n])) + "…"
	}
	return s
}

// ---- API client with a small cache (the API rate-limits to 60 requests/min, autocomplete is chatty) ----

type entry struct {
	at   time.Time
	data []map[string]any
}

type client struct {
	base string
	http *http.Client
	mu   sync.Mutex
	memo map[string]entry
}

const cacheTTL = 10 * time.Minute

// list name-searches one endpoint and returns up to 25 raw records.
func (c *client) list(ctx context.Context, r resource, q string) ([]map[string]any, error) {
	key := r.path + "|" + strings.ToLower(q)
	c.mu.Lock()
	e, ok := c.memo[key]
	c.mu.Unlock()
	if ok && time.Since(e.at) < cacheTTL {
		return e.data, nil
	}
	var body struct {
		Data []map[string]any `json:"data"`
	}
	v := url.Values{"page[size]": {"25"}, "filter[" + r.filter + "]": {q}}
	if err := c.getJSON(ctx, "/api/"+r.path+"?"+v.Encode(), &body); err != nil {
		return nil, err
	}
	c.mu.Lock()
	if len(c.memo) > 300 { // ponytail: wholesale reset, switch to LRU only if the hit rate ever matters
		c.memo = map[string]entry{}
	}
	c.memo[key] = entry{time.Now(), body.Data}
	c.mu.Unlock()
	return body.Data, nil
}

func (c *client) getJSON(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "discord-org-bot/1.0 (non-commercial)")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("wiki API returned %s", resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out)
}

// ---- embeds ----

// accent colors the embed by kind: gear teal, money and work orange, places and lore cream.
func accent(sub string) int {
	switch sub {
	case "commodity", "blueprint", "mission":
		return commands.ColorOrange
	case "location", "planet", "system", "lore", "manufacturer":
		return commands.ColorCream
	}
	return commands.ColorTeal
}

func httpsURL(v any) string {
	if u, _ := v.(string); strings.HasPrefix(u, "https://") {
		return u
	}
	return ""
}

// reward joins a mission's min/max payout into "12,000 – 20,000 aUEC".
func reward(m map[string]any) string {
	lo, hi := format(m["reward_min"]), format(m["reward_max"])
	cur := format(m["reward_currency"])
	if cur == "" {
		cur = "aUEC"
	}
	switch {
	case lo == "" && hi == "":
		return ""
	case lo == "" || lo == hi:
		return strings.TrimSpace(hi+lo) + " " + cur
	case hi == "":
		return lo + " " + cur
	}
	return lo + " – " + hi + " " + cur
}

func embed(r resource, m map[string]any) *discordgo.MessageEmbed {
	e := &discordgo.MessageEmbed{
		Title: nameOf(m), URL: httpsURL(m["web_url"]), Color: accent(r.sub),
		Footer: &discordgo.MessageEmbedFooter{Text: r.label + " · " + credit},
	}
	if maker := format(get(m, "manufacturer.name")); maker != "" && r.sub != "manufacturer" {
		e.Author = &discordgo.MessageEmbedAuthor{Name: maker}
	}
	if t, err := time.Parse(time.RFC3339, format(m["updated_at"])); err == nil {
		e.Timestamp = t.UTC().Format(time.RFC3339) // shown by Discord as "last updated"
	}
	desc := text(m["description"])
	if desc == "" {
		desc = text(m["translations"])
	}
	e.Description = shorten(desc, 400)
	add := func(name, v string) {
		if v != "" && len(e.Fields) < 25 {
			// Short values sit three to a row; long lists (ingredients, locations, tags) get the full width.
			e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: name, Value: shorten(v, 200), Inline: len([]rune(v)) <= 40})
		}
	}
	if r.sub == "mission" {
		add("Reward", reward(m))
	}
	for _, f := range r.fields {
		add(f.label, format(get(m, f.path)))
	}
	if imgs, ok := m["images"].([]any); ok && len(imgs) > 0 {
		if im, ok := imgs[0].(map[string]any); ok {
			if u := httpsURL(im["thumbnail_url"]); u != "" {
				e.Image = &discordgo.MessageEmbedImage{URL: u}
			}
		}
	}
	return e
}

// pick prefers an exact (case-insensitive) name match, then a name containing the query
// (the API's fuzzy ranking can put unrelated rows first), else the first result.
func pick(rows []map[string]any, q string) map[string]any {
	for _, m := range rows {
		if strings.EqualFold(nameOf(m), q) {
			return m
		}
	}
	for _, m := range rows {
		if strings.Contains(strings.ToLower(nameOf(m)), strings.ToLower(q)) {
			return m
		}
	}
	if len(rows) > 0 {
		return rows[0]
	}
	return nil
}

// ---- command wiring ----

// ctx bounds the background ship-data refresh. With SHIP_API_URL=off only /wiki ship remains
// (served from content/ships.json); every other subcommand needs the API.
func Register(ctx context.Context, r *commands.Registry, d commands.Deps) {
	ships := newShipSource(ctx, d)
	shared.Store(&ships)
	apiOn := d.ShipAPI != ""
	c := &client{base: strings.TrimRight(d.ShipAPI, "/"), http: &http.Client{Timeout: 20 * time.Second}, memo: map[string]entry{}}
	byName := map[string]resource{}
	minQ := 2
	def := &discordgo.ApplicationCommand{Name: "wiki", Description: "Look up Star Citizen ships and in-game data", Contexts: commands.GuildOnly}
	def.Options = append(def.Options, &discordgo.ApplicationCommandOption{
		Type: discordgo.ApplicationCommandOptionSubCommand, Name: "ship", Description: "Ship",
		Options: []*discordgo.ApplicationCommandOption{{
			Type: discordgo.ApplicationCommandOptionString, Name: "name", Description: "Start typing a ship name",
			Required: true, Autocomplete: true, MaxLength: 60,
		}},
	})
	if apiOn {
		for _, res := range resources {
			byName[res.sub] = res
			def.Options = append(def.Options, &discordgo.ApplicationCommandOption{
				Type: discordgo.ApplicationCommandOptionSubCommand, Name: res.sub, Description: res.label,
				Options: []*discordgo.ApplicationCommandOption{{
					Type: discordgo.ApplicationCommandOptionString, Name: "name", Description: "Start typing a name",
					Required: true, Autocomplete: true, MaxLength: 80,
				}},
			})
		}
		def.Options = append(def.Options, &discordgo.ApplicationCommandOption{
			Type: discordgo.ApplicationCommandOptionSubCommand, Name: "search", Description: "Search items, ships, locations, commodities, blueprints and missions at once",
			Options: []*discordgo.ApplicationCommandOption{{
				Type: discordgo.ApplicationCommandOptionString, Name: "query", Description: "At least 2 characters", Required: true, MinLength: &minQ, MaxLength: 80,
			}},
		})
	}

	r.Add(commands.Command{
		Def: def,
		Handle: func(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
			sub := i.ApplicationCommandData().Options[0]
			q := strings.TrimSpace(sub.Options[0].StringValue())
			if sub.Name == "ship" {
				shipReply(ctx, s, i, d, ships, q)
				return
			}
			// Wiki lookups can outlast Discord's 3-second window, so acknowledge first.
			if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredChannelMessageWithSource}); err != nil {
				return
			}
			reply := func(e *discordgo.MessageEmbed, msg string) {
				edit := &discordgo.WebhookEdit{AllowedMentions: &discordgo.MessageAllowedMentions{}}
				if e != nil {
					edit.Embeds = &[]*discordgo.MessageEmbed{e}
				} else {
					edit.Content = &msg
				}
				_, _ = s.InteractionResponseEdit(i.Interaction, edit)
			}
			if sub.Name == "search" {
				e, err := c.search(ctx, q)
				switch {
				case err != nil:
					d.Log.Warn("wiki search", "err", err)
					reply(nil, "The Wiki API isn't answering right now. Try again in a minute.")
				case e == nil:
					reply(nil, fmt.Sprintf("Nothing found for %q.", q))
				default:
					reply(e, "")
				}
				return
			}
			res := byName[sub.Name]
			rows, err := c.list(ctx, res, q)
			if err != nil {
				d.Log.Warn("wiki lookup", "thing", res.sub, "err", err)
				reply(nil, "The Wiki API isn't answering right now. Try again in a minute.")
				return
			}
			m := pick(rows, q)
			if m == nil {
				reply(nil, fmt.Sprintf("I couldn't find a %s called %q.", res.sub, q))
				return
			}
			reply(embed(res, m), "")
		},
		Autocomplete: func(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
			var choices []*discordgo.ApplicationCommandOptionChoice
			sub := i.ApplicationCommandData().Options[0]
			if sub.Name == "ship" && len(sub.Options) > 0 {
				names, _ := ships.Suggest(ctx, sub.Options[0].StringValue(), 25)
				for _, n := range names {
					choices = append(choices, &discordgo.ApplicationCommandOptionChoice{Name: n, Value: n})
				}
			} else if res, ok := byName[sub.Name]; ok && len(sub.Options) > 0 {
				if q := strings.TrimSpace(sub.Options[0].StringValue()); len(q) >= 2 { // short queries match half the database
					actx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond) // Discord drops answers after 3s
					rows, _ := c.list(actx, res, q)
					cancel()
					seen := map[string]bool{}
					for _, m := range rows {
						n := nameOf(m)
						if r := []rune(n); len(r) > 100 {
							n = string(r[:100])
						}
						if n != "" && !seen[n] && len(choices) < 25 {
							seen[n] = true
							choices = append(choices, &discordgo.ApplicationCommandOptionChoice{Name: n, Value: n})
						}
					}
				}
			}
			_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
				Type: discordgo.InteractionApplicationCommandAutocompleteResult,
				Data: &discordgo.InteractionResponseData{Choices: choices},
			})
		},
	})
}

// search uses /api/search, which groups hits by type (5 per group).
func (c *client) search(ctx context.Context, q string) (*discordgo.MessageEmbed, error) {
	var body struct {
		Data []struct {
			Label   string `json:"label"`
			Results []struct {
				Name  string `json:"name"`
				Extra string `json:"extra_label"`
				Type  string `json:"item_type_label"`
			} `json:"results"`
		} `json:"data"`
	}
	if err := c.getJSON(ctx, "/api/search?"+url.Values{"filter[query]": {q}}.Encode(), &body); err != nil {
		return nil, err
	}
	e := &discordgo.MessageEmbed{Title: "Search: " + q, Color: commands.ColorTeal, Footer: &discordgo.MessageEmbedFooter{Text: credit}}
	for _, g := range body.Data {
		var lines []string
		for _, r := range g.Results {
			line := "• " + r.Name
			extra := r.Type
			if extra == "" {
				extra = r.Extra
			}
			if extra != "" {
				line += " (" + extra + ")"
			}
			lines = append(lines, line)
		}
		if len(lines) > 0 && len(e.Fields) < 25 {
			e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: g.Label, Value: strings.Join(lines, "\n")}) // 5 short lines per group, well under the 1024 cap
		}
	}
	if len(e.Fields) == 0 {
		return nil, nil
	}
	return e, nil
}
