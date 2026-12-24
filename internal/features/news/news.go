// Package news polls Star Citizen RSS/Atom feeds and posts new items to a per-guild channel.
//
// Env: NEWS_INTERVAL (Go duration, default 15m, minimum 1m), NEWS_SOURCES
// ("key|Name|url;key|Name|url", replaces the defaults; "off" disables polling).
package news

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/squeaky-joe/star-junkie/internal/commands"
)

const (
	defaultInterval = 15 * time.Minute
	minInterval     = time.Minute
	maxPostsPerRun  = 5  // per source per guild per cycle; the rest are marked seen, never flooded
	seedMarker      = "" // news_seen row meaning "this guild/source has been seeded"
)

// Source is one feed.
type Source struct {
	Key, Name, URL string
}

// DefaultSources: RSI comm-links (news, patch notes, engineering posts) and the RSI platform status feed.
func DefaultSources() []Source {
	return []Source{
		{Key: "comm-link", Name: "RSI Comm-Links", URL: "https://robertsspaceindustries.com/comm-link/rss"},
		{Key: "status", Name: "RSI Platform Status", URL: "https://status.robertsspaceindustries.com/index.xml"},
	}
}

// ParseSources reads "key|Name|url;key|Name|url". Bad entries are skipped.
func ParseSources(s string) []Source {
	var out []Source
	for _, part := range strings.Split(s, ";") {
		f := strings.Split(strings.TrimSpace(part), "|")
		if len(f) != 3 {
			continue
		}
		src := Source{Key: strings.ToLower(strings.TrimSpace(f[0])), Name: strings.TrimSpace(f[1]), URL: strings.TrimSpace(f[2])}
		if src.Key == "" || src.Name == "" || !(strings.HasPrefix(src.URL, "https://") || strings.HasPrefix(src.URL, "http://")) {
			continue
		}
		out = append(out, src)
	}
	return out
}

// ParseInterval reads NEWS_INTERVAL; empty or invalid gives the default, tiny values are raised to the minimum.
func ParseInterval(s string) time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(s))
	if err != nil || d <= 0 {
		return defaultInterval
	}
	return max(d, minInterval)
}

// Plan decides what to do for one guild+source: which items to post and which keys to mark seen.
// An unseeded guild/source only records the current items (no flood on first run).
func Plan(items []Item, seen map[string]bool, seeded bool) (post []Item, mark []string) {
	fresh := NewItems(items, seen)
	if !seeded {
		for _, it := range fresh {
			mark = append(mark, it.Key)
		}
		return nil, mark
	}
	for _, it := range fresh {
		mark = append(mark, it.Key)
	}
	if len(fresh) > maxPostsPerRun {
		fresh = fresh[len(fresh)-maxPostsPerRun:] // newest few
	}
	return fresh, mark
}

type srcState struct {
	items []Item
	okAt  time.Time
	err   string
	tried time.Time
}

type feature struct {
	ctx     context.Context
	s       *discordgo.Session
	d       commands.Deps
	f       *Fetcher
	sources []Source
	every   time.Duration

	mu    sync.Mutex
	state map[string]*srcState
}

// Register adds /news and starts the background poller.
func Register(ctx context.Context, r *commands.Registry, s *discordgo.Session, d commands.Deps) {
	n := &feature{ctx: ctx, s: s, d: d, f: NewFetcher(), state: map[string]*srcState{}}
	n.every = ParseInterval(os.Getenv("NEWS_INTERVAL"))
	switch env := strings.TrimSpace(os.Getenv("NEWS_SOURCES")); {
	case env == "off":
	case env != "":
		n.sources = ParseSources(env)
	default:
		n.sources = DefaultSources()
	}
	n.addCommand(r)
	if len(n.sources) > 0 {
		go n.loop()
	}
}

func (n *feature) srcByKey(k string) (Source, bool) {
	for _, s := range n.sources {
		if s.Key == k {
			return s, true
		}
	}
	return Source{}, false
}

func (n *feature) loop() {
	// Short delay so the gateway session is open before the first post.
	select {
	case <-n.ctx.Done():
		return
	case <-time.After(20 * time.Second):
	}
	t := time.NewTicker(n.every)
	defer t.Stop()
	for {
		n.poll()
		select {
		case <-n.ctx.Done():
			return
		case <-t.C:
		}
	}
}

// refresh fetches one source and records the result; a failure keeps the previous items.
func (n *feature) refresh(ctx context.Context, src Source) ([]Item, error) {
	items, err := n.f.Fetch(ctx, src.URL)
	n.mu.Lock()
	defer n.mu.Unlock()
	st := n.state[src.Key]
	if st == nil {
		st = &srcState{}
		n.state[src.Key] = st
	}
	st.tried = time.Now()
	if err != nil {
		st.err = err.Error()
		return st.items, err
	}
	st.items, st.okAt, st.err = items, time.Now(), ""
	return items, nil
}

func (n *feature) poll() {
	for _, src := range n.sources {
		items, err := n.refresh(n.ctx, src)
		if err != nil {
			n.d.Log.Warn("news fetch", "source", src.Key, "err", err)
			continue
		}
		n.publish(src, items)
	}
}

func (n *feature) publish(src Source, items []Item) {
	guilds, err := n.guilds()
	if err != nil {
		n.d.Log.Warn("news guilds", "err", err)
		return
	}
	for guildID, channelID := range guilds {
		if n.disabled(guildID, src.Key) {
			continue
		}
		seen, seeded, err := n.loadSeen(guildID, src.Key)
		if err != nil {
			n.d.Log.Warn("news seen", "err", err)
			continue
		}
		post, mark := Plan(items, seen, seeded)
		if !seeded {
			mark = append(mark, seedMarker)
		}
		failed := false
		for _, it := range post {
			if _, err := n.s.ChannelMessageSendComplex(channelID, &discordgo.MessageSend{
				Embeds:          []*discordgo.MessageEmbed{itemEmbed(src, it)},
				AllowedMentions: &discordgo.MessageAllowedMentions{},
			}, discordgo.WithContext(n.ctx)); err != nil {
				n.d.Log.Warn("news post", "guild", guildID, "err", err)
				failed = true
				break
			}
		}
		if failed {
			continue // unmarked, retried next cycle
		}
		n.markSeen(guildID, src.Key, mark)
	}
}

func itemEmbed(src Source, it Item) *discordgo.MessageEmbed {
	e := &discordgo.MessageEmbed{
		Title:       Shorten(it.Title, 256),
		URL:         it.Link,
		Description: it.Summary,
		Color:       commands.ColorTeal,
		Footer:      &discordgo.MessageEmbedFooter{Text: src.Name},
	}
	if !it.Published.IsZero() {
		e.Timestamp = it.Published.UTC().Format(time.RFC3339)
	}
	if e.Title == "" {
		e.Title = it.Link
	}
	return e
}

// ---- storage ----

func (n *feature) guilds() (map[string]string, error) {
	rows, err := n.d.DB.QueryContext(n.ctx, `SELECT guild_id, channel_id FROM news_config`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var g, c string
		if err := rows.Scan(&g, &c); err != nil {
			return nil, err
		}
		out[g] = c
	}
	return out, rows.Err()
}

func (n *feature) disabled(guildID, source string) bool {
	var c int
	_ = n.d.DB.QueryRowContext(n.ctx, `SELECT COUNT(*) FROM news_disabled WHERE guild_id = ? AND source = ?`, guildID, source).Scan(&c)
	return c > 0
}

func (n *feature) loadSeen(guildID, source string) (map[string]bool, bool, error) {
	rows, err := n.d.DB.QueryContext(n.ctx, `SELECT item_key FROM news_seen WHERE guild_id = ? AND source = ?`, guildID, source)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, false, err
		}
		seen[k] = true
	}
	return seen, seen[seedMarker], rows.Err()
}

func (n *feature) markSeen(guildID, source string, keys []string) {
	for _, k := range keys {
		if _, err := n.d.DB.ExecContext(n.ctx,
			`INSERT OR IGNORE INTO news_seen (guild_id, source, item_key, seen_at) VALUES (?, ?, ?, ?)`,
			guildID, source, k, time.Now().Unix()); err != nil {
			n.d.Log.Warn("news mark seen", "err", err)
		}
	}
}

// ---- commands ----

func (n *feature) addCommand(r *commands.Registry) {
	perm := int64(discordgo.PermissionManageGuild)
	srcChoices := make([]*discordgo.ApplicationCommandOptionChoice, 0, len(n.sources))
	for _, s := range n.sources {
		srcChoices = append(srcChoices, &discordgo.ApplicationCommandOptionChoice{Name: s.Name, Value: s.Key})
	}
	sub := discordgo.ApplicationCommandOptionSubCommand
	opts := []*discordgo.ApplicationCommandOption{
		{Type: sub, Name: "channel", Description: "Set the channel news is posted to (Manage Server)", Options: []*discordgo.ApplicationCommandOption{{
			Type: discordgo.ApplicationCommandOptionChannel, Name: "channel", Description: "Where to post", Required: true,
			ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildText, discordgo.ChannelTypeGuildNews},
		}}},
		{Type: sub, Name: "status", Description: "Show the news channel, sources and last fetch results"},
		{Type: sub, Name: "latest", Description: "Show the latest few news items"},
	}
	if len(srcChoices) > 0 {
		opts = append(opts, &discordgo.ApplicationCommandOption{Type: sub, Name: "toggle", Description: "Turn a news source on or off (Manage Server)",
			Options: []*discordgo.ApplicationCommandOption{{
				Type: discordgo.ApplicationCommandOptionString, Name: "source", Description: "Which source", Required: true, Choices: srcChoices,
			}}})
	}
	r.Add(commands.Command{
		Def: &discordgo.ApplicationCommand{
			Name: "news", Description: "Star Citizen news feed", Contexts: commands.GuildOnly, DefaultMemberPermissions: &perm, Options: opts,
		},
		Handle: n.handle,
	})
}

func canManage(i *discordgo.InteractionCreate) bool {
	return i.Member != nil && i.Member.Permissions&(discordgo.PermissionManageGuild|discordgo.PermissionAdministrator) != 0
}

func (n *feature) handle(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
	sc := i.ApplicationCommandData().Options[0]
	switch sc.Name {
	case "channel":
		if !canManage(i) {
			_ = commands.Ephemeral(s, i, "You need Manage Server for that.")
			return
		}
		ch := sc.Options[0].ChannelValue(s)
		if ch == nil {
			_ = commands.Ephemeral(s, i, "I couldn't read that channel.")
			return
		}
		if _, err := n.d.DB.ExecContext(ctx, `INSERT INTO news_config (guild_id, channel_id) VALUES (?, ?)
			ON CONFLICT(guild_id) DO UPDATE SET channel_id = excluded.channel_id`, i.GuildID, ch.ID); err != nil {
			n.d.Log.Error("news channel", "err", err)
			_ = commands.Ephemeral(s, i, "Couldn't save that, try again.")
			return
		}
		_ = commands.Ephemeral(s, i, fmt.Sprintf("News will be posted in <#%s>. Items already published are skipped; only new ones are posted.", ch.ID))
	case "toggle":
		if !canManage(i) {
			_ = commands.Ephemeral(s, i, "You need Manage Server for that.")
			return
		}
		key := sc.Options[0].StringValue()
		src, ok := n.srcByKey(key)
		if !ok {
			_ = commands.Ephemeral(s, i, "Unknown source.")
			return
		}
		if n.disabled(i.GuildID, key) {
			_, _ = n.d.DB.ExecContext(ctx, `DELETE FROM news_disabled WHERE guild_id = ? AND source = ?`, i.GuildID, key)
			_ = commands.Ephemeral(s, i, fmt.Sprintf("**%s** is now on.", src.Name))
		} else {
			_, _ = n.d.DB.ExecContext(ctx, `INSERT OR IGNORE INTO news_disabled (guild_id, source) VALUES (?, ?)`, i.GuildID, key)
			_ = commands.Ephemeral(s, i, fmt.Sprintf("**%s** is now off.", src.Name))
		}
	case "status":
		n.status(ctx, s, i)
	case "latest":
		n.latest(ctx, s, i)
	}
}

func (n *feature) status(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
	var b strings.Builder
	var ch string
	_ = n.d.DB.QueryRowContext(ctx, `SELECT channel_id FROM news_config WHERE guild_id = ?`, i.GuildID).Scan(&ch)
	if ch == "" {
		b.WriteString("Channel: not set (use `/news channel`)\n")
	} else {
		fmt.Fprintf(&b, "Channel: <#%s>\n", ch)
	}
	fmt.Fprintf(&b, "Checks every %s\n\n", n.every)
	if len(n.sources) == 0 {
		b.WriteString("No sources are configured.")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, src := range n.sources {
		on := "on"
		if n.disabled(i.GuildID, src.Key) {
			on = "off"
		}
		fmt.Fprintf(&b, "**%s** (`%s`): %s, ", src.Name, src.Key, on)
		st := n.state[src.Key]
		switch {
		case st == nil || st.tried.IsZero():
			b.WriteString("not fetched yet\n")
		case st.err != "":
			fmt.Fprintf(&b, "last fetch failed: %s\n", Shorten(st.err, 120))
		default:
			fmt.Fprintf(&b, "%d items, updated <t:%d:R>\n", len(st.items), st.okAt.Unix())
		}
	}
	_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Flags:           discordgo.MessageFlagsEphemeral,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
			Embeds:          []*discordgo.MessageEmbed{{Title: "News feed status", Description: b.String(), Color: commands.ColorTeal}},
		},
	})
}

func (n *feature) latest(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
	if len(n.sources) == 0 {
		_ = commands.Ephemeral(s, i, "No news sources are configured.")
		return
	}
	_ = commands.DeferEphemeral(s, i)
	var embeds []*discordgo.MessageEmbed
	var problems []string
	for _, src := range n.sources {
		if n.disabled(i.GuildID, src.Key) {
			continue
		}
		n.mu.Lock()
		st := n.state[src.Key]
		var items []Item
		if st != nil {
			items = st.items
		}
		n.mu.Unlock()
		if len(items) == 0 {
			var err error
			if items, err = n.refresh(ctx, src); err != nil {
				problems = append(problems, fmt.Sprintf("%s is unreachable right now.", src.Name))
				continue
			}
		}
		for _, it := range items[:min(3, len(items))] {
			embeds = append(embeds, itemEmbed(src, it))
		}
	}
	content := strings.Join(problems, "\n")
	if len(embeds) == 0 && content == "" {
		content = "Nothing to show (all sources are off or empty)."
	}
	embeds = embeds[:min(10, len(embeds))]
	_, _ = s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{
		Content: &content, Embeds: &embeds, AllowedMentions: &discordgo.MessageAllowedMentions{},
	})
}
