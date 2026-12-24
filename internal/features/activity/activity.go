// Package activity tracks per-member voice time, message counts and event attendance,
// and suggests (never applies) promotions to staff. Message content is never stored.
package activity

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/squeaky-joe/star-junkie/internal/commands"
)

type tracker struct {
	ctx context.Context
	s   *discordgo.Session
	d   commands.Deps
}

// Register adds /activity and /rank, the voice/message handlers and the once-a-minute voice flush.
func Register(ctx context.Context, r *commands.Registry, s *discordgo.Session, d commands.Deps) {
	t := &tracker{ctx: ctx, s: s, d: d}
	staff := int64(discordgo.PermissionManageRoles)
	sub := discordgo.ApplicationCommandOptionSubCommand
	member := &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionUser, Name: "member", Description: "Member to look up (default: you)"}
	num := func(name, desc string) *discordgo.ApplicationCommandOption {
		min := float64(0)
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionInteger, Name: name, Description: desc, MinValue: &min}
	}
	r.Add(commands.Command{
		Def: &discordgo.ApplicationCommand{
			Name: "activity", Description: "Org activity: voice time, messages, event attendance", Contexts: commands.GuildOnly,
			Options: []*discordgo.ApplicationCommandOption{
				{Type: sub, Name: "me", Description: "Show activity for you or another member", Options: []*discordgo.ApplicationCommandOption{member}},
				{Type: sub, Name: "leaderboard", Description: "Most active members", Options: []*discordgo.ApplicationCommandOption{
					{Type: discordgo.ApplicationCommandOptionString, Name: "period", Description: "Time span (default: week)", Choices: []*discordgo.ApplicationCommandOptionChoice{
						{Name: "Last 7 days", Value: "week"}, {Name: "Last 30 days", Value: "month"}, {Name: "All time", Value: "all"}}},
					{Type: discordgo.ApplicationCommandOptionString, Name: "sort", Description: "Rank by (default: voice)", Choices: []*discordgo.ApplicationCommandOptionChoice{
						{Name: "Voice time", Value: "voice"}, {Name: "Messages", Value: "messages"}}},
				}},
				{Type: discordgo.ApplicationCommandOptionSubCommandGroup, Name: "config", Description: "Staff: tune tracking and promotion thresholds", Options: []*discordgo.ApplicationCommandOption{
					{Type: sub, Name: "show", Description: "Show the current settings"},
					{Type: sub, Name: "thresholds", Description: "Set what a member needs for a rank (0 = not required)", Options: []*discordgo.ApplicationCommandOption{
						{Type: discordgo.ApplicationCommandOptionString, Name: "rank", Description: "Rank being promoted to", Required: true, Choices: []*discordgo.ApplicationCommandOptionChoice{
							{Name: "Star Junkie", Value: "junkie"}, {Name: "Co-Pilot", Value: "copilot"}}},
						num("voice-hours", "Hours in voice"), num("messages", "Messages sent"), num("events", "Events attended (RSVP going)"),
					}},
					{Type: sub, Name: "window", Description: "Days thresholds are measured over (0 = all time, default 30)", Options: []*discordgo.ApplicationCommandOption{
						{Type: discordgo.ApplicationCommandOptionInteger, Name: "days", Description: "Number of days", Required: true, MinValue: ptr(0.0), MaxValue: 365}}},
					{Type: sub, Name: "exclude-channel", Description: "Toggle a channel in or out of tracking", Options: []*discordgo.ApplicationCommandOption{
						{Type: discordgo.ApplicationCommandOptionChannel, Name: "channel", Description: "Voice or text channel", Required: true}}},
					{Type: sub, Name: "exclude-staff", Description: "Stop (or resume) tracking staff", Options: []*discordgo.ApplicationCommandOption{
						{Type: discordgo.ApplicationCommandOptionBoolean, Name: "enabled", Description: "True = staff earn no activity", Required: true}}},
				}},
			},
		},
		Handle: t.handleActivity,
	})
	r.Add(commands.Command{
		Def: &discordgo.ApplicationCommand{
			Name: "rank", Description: "Rank promotion suggestions", Contexts: commands.GuildOnly, DefaultMemberPermissions: &staff,
			Options: []*discordgo.ApplicationCommandOption{{Type: sub, Name: "suggest", Description: "Members who meet the thresholds for their next rank"}},
		},
		Handle: t.handleRank,
	})

	s.AddHandler(func(_ *discordgo.Session, m *discordgo.MessageCreate) { t.onMessage(m) })
	s.AddHandler(func(_ *discordgo.Session, v *discordgo.VoiceStateUpdate) { t.onVoice(v) })
	s.AddHandler(func(_ *discordgo.Session, g *discordgo.GuildCreate) { t.resync(g.Guild) })
	go t.flushLoop()
}

func ptr[T any](v T) *T { return &v }

// ---- tracking ----

func (t *tracker) isStaffMember(guildID string, roles []string) bool {
	for _, key := range []string{"copilot", "founder"} {
		if id := commands.RoleID(t.ctx, t.d, guildID, key); id != "" && slices.Contains(roles, id) {
			return true
		}
	}
	return false
}

func (t *tracker) skip(cfg Config, guildID, channelID string, m *discordgo.Member) bool {
	if cfg.Excluded[channelID] {
		return true
	}
	if g, err := t.s.State.Guild(guildID); err == nil && g.AfkChannelID == channelID && channelID != "" {
		return true
	}
	return cfg.ExcludeStaff && m != nil && t.isStaffMember(guildID, m.Roles)
}

func (t *tracker) onMessage(m *discordgo.MessageCreate) {
	if m.GuildID == "" || m.Author == nil || m.Author.Bot {
		return
	}
	cfg := loadConfig(t.ctx, t.d, m.GuildID)
	if t.skip(cfg, m.GuildID, m.ChannelID, m.Member) {
		return
	}
	if err := addDaily(t.ctx, t.d, m.GuildID, m.Author.ID, time.Now().UTC().Format(dayFmt), 0, 1); err != nil {
		t.d.Log.Error("activity message", "err", err)
	}
}

func (t *tracker) onVoice(v *discordgo.VoiceStateUpdate) {
	if v.GuildID == "" || v.UserID == t.s.State.User.ID {
		return
	}
	if v.Member != nil && v.Member.User != nil && v.Member.User.Bot {
		return // other bots (music, etc.) don't earn activity
	}
	now := time.Now()
	cur, open := getSession(t.ctx, t.d, v.GuildID, v.UserID)
	if open && cur.ChannelID == v.ChannelID {
		return // mute/deafen/stream change, same channel
	}
	if open {
		if err := closeSession(t.ctx, t.d, cur, now); err != nil {
			t.d.Log.Error("activity close session", "err", err)
		}
	}
	if v.ChannelID == "" {
		return
	}
	if t.skip(loadConfig(t.ctx, t.d, v.GuildID), v.GuildID, v.ChannelID, v.Member) {
		return
	}
	if err := openSession(t.ctx, t.d, v.GuildID, v.UserID, v.ChannelID, now); err != nil {
		t.d.Log.Error("activity open session", "err", err)
	}
}

// resync runs on every GuildCreate (startup/reconnect). Time up to last_seen is already credited,
// so stale sessions are simply dropped and rebuilt from who is in voice right now.
func (t *tracker) resync(g *discordgo.Guild) {
	now := time.Now()
	cfg := loadConfig(t.ctx, t.d, g.ID)
	if _, err := t.d.DB.ExecContext(t.ctx, `DELETE FROM voice_sessions WHERE guild_id = ?`, g.ID); err != nil {
		t.d.Log.Error("activity resync", "err", err)
		return
	}
	for _, vs := range g.VoiceStates {
		if vs.ChannelID == "" || vs.UserID == t.s.State.User.ID {
			continue
		}
		m, _ := t.s.State.Member(g.ID, vs.UserID)
		if m != nil && m.User != nil && m.User.Bot {
			continue
		}
		if t.skip(cfg, g.ID, vs.ChannelID, m) {
			continue
		}
		if err := openSession(t.ctx, t.d, g.ID, vs.UserID, vs.ChannelID, now); err != nil {
			t.d.Log.Error("activity resync open", "err", err)
		}
	}
}

func (t *tracker) flushLoop() {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-t.ctx.Done():
			// Shutdown: credit what we can; the open sessions are dropped by resync on next start.
			_ = flushSessions(context.Background(), t.d, time.Now())
			return
		case <-tick.C:
			if err := flushSessions(t.ctx, t.d, time.Now()); err != nil {
				t.d.Log.Error("activity flush", "err", err)
			}
		}
	}
}

// ---- commands ----

func (t *tracker) handleActivity(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
	sc := i.ApplicationCommandData().Options[0]
	switch sc.Name {
	case "me":
		t.me(ctx, s, i, sc)
	case "leaderboard":
		t.leaderboard(ctx, s, i, sc)
	case "config":
		if !commands.IsStaff(ctx, t.d, i) {
			_ = commands.Ephemeral(s, i, "Only staff can change activity settings.")
			return
		}
		t.config(ctx, s, i, sc.Options[0])
	}
}

func embed(s *discordgo.Session, i *discordgo.InteractionCreate, e *discordgo.MessageEmbed, ephemeral bool) {
	e.Color = commands.ColorTeal
	var flags discordgo.MessageFlags
	if ephemeral {
		flags = discordgo.MessageFlagsEphemeral
	}
	_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Embeds: []*discordgo.MessageEmbed{e}, Flags: flags, AllowedMentions: &discordgo.MessageAllowedMentions{}},
	})
}

func (t *tracker) me(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate, sc *discordgo.ApplicationCommandInteractionDataOption) {
	uid := i.Member.User.ID
	if o, ok := commands.OptMap(sc.Options)["member"]; ok {
		uid = o.UserValue(s).ID
	}
	now := time.Now()
	e := &discordgo.MessageEmbed{Title: "Activity", Description: "<@" + uid + ">"}
	for _, p := range []string{"week", "month", "all"} {
		since, label, _ := Period(p, now)
		all, err := AllStats(ctx, t.d, i.GuildID, since, now)
		if err != nil {
			t.d.Log.Error("activity stats", "err", err)
			_ = commands.Ephemeral(s, i, "Couldn't load activity right now.")
			return
		}
		st := all[uid]
		if st == nil {
			st = &Stats{}
		}
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: strings.ToUpper(label[:1]) + label[1:],
			Value: fmt.Sprintf("🎙️ %s\n💬 %d messages\n🗓️ %d events", FormatDuration(st.VoiceSecs), st.Messages, st.Events), Inline: true})
	}
	embed(s, i, e, false)
}

func (t *tracker) leaderboard(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate, sc *discordgo.ApplicationCommandInteractionDataOption) {
	o := commands.OptMap(sc.Options)
	period, sortBy := "week", "voice"
	if v, ok := o["period"]; ok {
		period = v.StringValue()
	}
	if v, ok := o["sort"]; ok {
		sortBy = v.StringValue()
	}
	now := time.Now()
	since, label, ok := Period(period, now)
	if !ok {
		_ = commands.Ephemeral(s, i, "Period must be week, month or all.")
		return
	}
	all, err := AllStats(ctx, t.d, i.GuildID, since, now)
	if err != nil {
		t.d.Log.Error("activity leaderboard", "err", err)
		_ = commands.Ephemeral(s, i, "Couldn't load the leaderboard right now.")
		return
	}
	ids := make([]string, 0, len(all))
	for u, st := range all {
		if st.VoiceSecs > 0 || st.Messages > 0 {
			ids = append(ids, u)
		}
	}
	key := func(u string) int64 {
		if sortBy == "messages" {
			return all[u].Messages
		}
		return all[u].VoiceSecs
	}
	sort.Slice(ids, func(a, b int) bool {
		if key(ids[a]) != key(ids[b]) {
			return key(ids[a]) > key(ids[b])
		}
		return ids[a] < ids[b]
	})
	if len(ids) > 10 {
		ids = ids[:10]
	}
	var b strings.Builder
	for n, u := range ids {
		fmt.Fprintf(&b, "**%d.** <@%s> — 🎙️ %s · 💬 %d\n", n+1, u, FormatDuration(all[u].VoiceSecs), all[u].Messages)
	}
	if b.Len() == 0 {
		b.WriteString("Nothing recorded yet.")
	}
	embed(s, i, &discordgo.MessageEmbed{Title: "Activity leaderboard — " + label, Description: b.String()}, false)
}

func (t *tracker) handleRank(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
	if !commands.IsStaff(ctx, t.d, i) {
		_ = commands.Ephemeral(s, i, "Only staff can see rank suggestions.")
		return
	}
	_ = commands.DeferEphemeral(s, i)
	reply := func(msg string, e ...*discordgo.MessageEmbed) {
		_, _ = s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &msg, Embeds: &e})
	}
	cfg := loadConfig(ctx, t.d, i.GuildID)
	now := time.Now()
	stats, err := AllStats(ctx, t.d, i.GuildID, WindowStart(cfg.WindowDays, now), now)
	if err != nil {
		t.d.Log.Error("rank suggest stats", "err", err)
		reply("Couldn't load activity right now.")
		return
	}
	roleIDs := map[string]string{}
	for _, k := range Ladder {
		roleIDs[k] = commands.RoleID(ctx, t.d, i.GuildID, k)
	}
	byRank := map[string][]string{}
	after := ""
	for {
		ms, err := s.GuildMembers(i.GuildID, after, 1000, discordgo.WithContext(ctx))
		if err != nil {
			t.d.Log.Error("rank suggest members", "err", err)
			reply("Couldn't list members.")
			return
		}
		for _, m := range ms {
			after = m.User.ID
			if m.User.Bot {
				continue
			}
			held := map[string]bool{}
			for k, id := range roleIDs {
				if id != "" && slices.Contains(m.Roles, id) {
					held[k] = true
				}
			}
			next := NextRank(held)
			if next == "" {
				continue
			}
			st := stats[m.User.ID]
			if st == nil {
				st = &Stats{}
			}
			if met, _ := Evaluate(*st, cfg.Rank[next]); met {
				byRank[next] = append(byRank[next], fmt.Sprintf("<@%s> — 🎙️ %s · 💬 %d · 🗓️ %d", m.User.ID, FormatDuration(st.VoiceSecs), st.Messages, st.Events))
			}
		}
		if len(ms) < 1000 {
			break
		}
	}
	window := "all time"
	if cfg.WindowDays > 0 {
		window = fmt.Sprintf("last %d days", cfg.WindowDays)
	}
	e := &discordgo.MessageEmbed{Title: "Promotion suggestions", Color: commands.ColorOrange,
		Footer: &discordgo.MessageEmbedFooter{Text: "Measured over " + window + ". Suggestions only: nothing is changed automatically."}}
	for _, k := range Ladder[1:] {
		if len(byRank[k]) == 0 {
			continue
		}
		list := byRank[k]
		extra := ""
		if len(list) > 15 {
			extra, list = fmt.Sprintf("\n…and %d more", len(list)-15), list[:15]
		}
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "→ " + rankNames[k], Value: strings.Join(list, "\n") + extra})
	}
	if len(e.Fields) == 0 {
		e.Description = "Nobody meets the thresholds right now."
	}
	reply("", e)
}

func (t *tracker) config(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate, sc *discordgo.ApplicationCommandInteractionDataOption) {
	o := commands.OptMap(sc.Options)
	g := i.GuildID
	fail := func(err error) {
		t.d.Log.Error("activity config", "err", err)
		_ = commands.Ephemeral(s, i, "Couldn't save that.")
	}
	switch sc.Name {
	case "thresholds":
		rank := o["rank"].StringValue()
		for opt, key := range map[string]string{"voice-hours": "voice_hours", "messages": "messages", "events": "events"} {
			if v, ok := o[opt]; ok {
				if err := saveConfig(ctx, t.d, g, "th."+rank+"."+key, strconv.FormatInt(v.IntValue(), 10)); err != nil {
					fail(err)
					return
				}
			}
		}
	case "window":
		if err := saveConfig(ctx, t.d, g, "window_days", strconv.FormatInt(o["days"].IntValue(), 10)); err != nil {
			fail(err)
			return
		}
	case "exclude-channel":
		id := o["channel"].ChannelValue(s).ID
		cfg := loadConfig(ctx, t.d, g)
		cfg.Excluded[id] = !cfg.Excluded[id]
		if err := saveConfig(ctx, t.d, g, "excluded", joinIDs(cfg.Excluded)); err != nil {
			fail(err)
			return
		}
	case "exclude-staff":
		v := "0"
		if o["enabled"].BoolValue() {
			v = "1"
		}
		if err := saveConfig(ctx, t.d, g, "exclude_staff", v); err != nil {
			fail(err)
			return
		}
	}
	cfg := loadConfig(ctx, t.d, g)
	var b strings.Builder
	for _, k := range Ladder[1:] {
		th := cfg.Rank[k]
		fmt.Fprintf(&b, "**→ %s:** %dh voice · %d messages · %d events\n", rankNames[k], th.VoiceHours, th.Messages, th.Events)
	}
	win := "all time"
	if cfg.WindowDays > 0 {
		win = fmt.Sprintf("last %d days", cfg.WindowDays)
	}
	fmt.Fprintf(&b, "\nMeasured over: %s\nExclude staff: %v\nExcluded channels: ", win, cfg.ExcludeStaff)
	if len(cfg.Excluded) == 0 {
		b.WriteString("none")
	}
	for _, id := range strings.Split(joinIDs(cfg.Excluded), ",") {
		if id != "" {
			b.WriteString("<#" + id + "> ")
		}
	}
	b.WriteString("\n(The AFK channel is always excluded. 0 = not required.)")
	embed(s, i, &discordgo.MessageEmbed{Title: "Activity settings", Description: b.String()}, true)
}
