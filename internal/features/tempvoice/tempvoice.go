// Package tempvoice: join the "create" voice channel and get your own channel, moved into it, with a settings panel.
// Name, user limit and lock are remembered per person (voice_settings) and reapplied next time.
package tempvoice

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/squeaky-joe/star-junkie/internal/commands"
)

const hubKey = "voice-create" // guild_config "channel.voice-create", same place /setup keeps its channels

type settings struct {
	Name   string
	Limit  int
	Locked bool
}

type tv struct {
	ctx context.Context
	s   *discordgo.Session
	d   commands.Deps
	mu  sync.Mutex // one channel creation at a time, so a double-join can't make two
}

// Register adds /voice setup, the panel buttons/modals, and the voice event handlers.
func Register(ctx context.Context, r *commands.Registry, s *discordgo.Session, d commands.Deps) {
	t := &tv{ctx: ctx, s: s, d: d}
	noDM := false
	perm := int64(discordgo.PermissionManageChannels)
	r.Add(commands.Command{
		Def: &discordgo.ApplicationCommand{
			Name: "voice", Description: "Temporary voice channels", DMPermission: &noDM, DefaultMemberPermissions: &perm,
			Options: []*discordgo.ApplicationCommandOption{{
				Type: discordgo.ApplicationCommandOptionSubCommand, Name: "setup",
				Description: "Pick (or create) the voice channel people join to get their own channel",
				Options: []*discordgo.ApplicationCommandOption{{
					Type: discordgo.ApplicationCommandOptionChannel, Name: "channel", Description: "Existing voice channel to use (default: make a new one)",
					ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildVoice},
				}},
			}},
		},
		Handle: t.setup,
	})
	r.Component("vc", t.component)

	s.AddHandler(func(_ *discordgo.Session, v *discordgo.VoiceStateUpdate) { t.onVoice(v) })
	s.AddHandler(func(_ *discordgo.Session, g *discordgo.GuildCreate) { t.sweep(g.Guild) })
	s.AddHandler(func(_ *discordgo.Session, c *discordgo.ChannelDelete) {
		_, _ = d.DB.ExecContext(ctx, `DELETE FROM temp_voice WHERE channel_id = ?`, c.ID)
	})
}

// ---- pure helpers ----

// cleanName squeezes whitespace and checks Discord's 1-100 character channel name limit.
func cleanName(in string) (string, bool) {
	n := strings.Join(strings.Fields(in), " ")
	return n, n != "" && len([]rune(n)) <= 100
}

// parseLimit reads a user limit: 0 means unlimited, 99 is Discord's maximum.
func parseLimit(in string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(in))
	if err != nil || n < 0 || n > 99 {
		return 0, errors.New("Give me a number from 0 to 99 (0 means no limit).")
	}
	return n, nil
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func locked(ch *discordgo.Channel) bool {
	for _, o := range ch.PermissionOverwrites {
		if o.ID == ch.GuildID && o.Type == discordgo.PermissionOverwriteTypeRole {
			return o.Deny&discordgo.PermissionVoiceConnect != 0
		}
	}
	return false
}

func panel(ch *discordgo.Channel, owner string) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	lim, access, lockLabel := "No limit", "🔓 Open to everyone", "Lock"
	if ch.UserLimit > 0 {
		lim = strconv.Itoa(ch.UserLimit)
	}
	if locked(ch) {
		access, lockLabel = "🔒 Locked, nobody new can join", "Unlock"
	}
	id := func(a string) string { return "vc:" + a + ":" + ch.ID }
	return &discordgo.MessageEmbed{
			Title:       "🎙️ " + ch.Name,
			Description: "Owner: <@" + owner + ">\nUse the buttons below to change this channel. Your settings are remembered for next time.",
			Color:       commands.ColorTeal,
			Fields: []*discordgo.MessageEmbedField{
				{Name: "User limit", Value: lim, Inline: true},
				{Name: "Access", Value: access, Inline: true},
			},
		}, []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "Rename", Style: discordgo.PrimaryButton, CustomID: id("rename")},
			discordgo.Button{Label: "User limit", Style: discordgo.PrimaryButton, CustomID: id("limit")},
			discordgo.Button{Label: lockLabel, Style: discordgo.SecondaryButton, CustomID: id("lock")},
			discordgo.Button{Label: "Claim", Style: discordgo.SecondaryButton, CustomID: id("claim")},
		}}}
}

// ---- DB ----

func (t *tv) load(ctx context.Context, guildID, userID string) settings {
	var st settings
	var l int
	_ = t.d.DB.QueryRowContext(ctx, `SELECT name, user_limit, locked FROM voice_settings WHERE guild_id = ? AND user_id = ?`, guildID, userID).Scan(&st.Name, &st.Limit, &l)
	st.Locked = l == 1
	return st
}

func (t *tv) save(ctx context.Context, guildID, userID string, st settings) {
	l := 0
	if st.Locked {
		l = 1
	}
	if _, err := t.d.DB.ExecContext(ctx, `INSERT INTO voice_settings (guild_id, user_id, name, user_limit, locked) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(guild_id, user_id) DO UPDATE SET name = excluded.name, user_limit = excluded.user_limit, locked = excluded.locked`,
		guildID, userID, st.Name, st.Limit, l); err != nil {
		t.d.Log.Error("save voice settings", "err", err)
	}
}

func (t *tv) owner(ctx context.Context, guildID, chID string) (string, bool) {
	var o string
	err := t.d.DB.QueryRowContext(ctx, `SELECT owner_id FROM temp_voice WHERE channel_id = ? AND guild_id = ?`, chID, guildID).Scan(&o)
	return o, err == nil
}

// ---- Discord helpers ----

// patch edits a channel with a raw body: discordgo's ChannelEdit drops user_limit = 0 (omitempty), which is how "no limit" is sent.
func (t *tv) patch(ctx context.Context, chID string, body map[string]any) error {
	_, err := t.s.RequestWithBucketID("PATCH", discordgo.EndpointChannel(chID), body, discordgo.EndpointChannel(chID), discordgo.WithContext(ctx))
	return err
}

func (t *tv) setLocked(ctx context.Context, ch *discordgo.Channel, lock bool) error {
	var allow, deny int64
	for _, o := range ch.PermissionOverwrites { // keep whatever else is set for @everyone (e.g. copied from the category)
		if o.ID == ch.GuildID && o.Type == discordgo.PermissionOverwriteTypeRole {
			allow, deny = o.Allow, o.Deny
		}
	}
	allow &^= discordgo.PermissionVoiceConnect
	deny &^= discordgo.PermissionVoiceConnect
	if lock {
		deny |= discordgo.PermissionVoiceConnect
	}
	return t.s.ChannelPermissionSet(ch.ID, ch.GuildID, discordgo.PermissionOverwriteTypeRole, allow, deny, discordgo.WithContext(ctx))
}

// grantOwner lets the owner back in even when the channel is locked.
func (t *tv) grantOwner(ctx context.Context, chID, owner string) error {
	return t.s.ChannelPermissionSet(chID, owner, discordgo.PermissionOverwriteTypeMember, discordgo.PermissionVoiceConnect, 0, discordgo.WithContext(ctx))
}

// occupants counts who's in a voice channel; -1 means the guild isn't cached, so callers never delete on a guess.
func (t *tv) occupants(guildID, chID string) (n int) {
	g, err := t.s.State.Guild(guildID)
	if err != nil {
		return -1
	}
	for _, vs := range g.VoiceStates {
		if vs.ChannelID == chID {
			n++
		}
	}
	return n
}

func (t *tv) inChannel(guildID, chID, userID string) bool {
	vs, err := t.s.State.VoiceState(guildID, userID)
	return err == nil && vs.ChannelID == chID
}

func (t *tv) drop(ctx context.Context, chID string) {
	if _, err := t.s.ChannelDelete(chID, discordgo.WithContext(ctx)); err != nil {
		t.d.Log.Warn("delete temp voice channel", "channel", chID, "err", err)
	}
	_, _ = t.d.DB.ExecContext(ctx, `DELETE FROM temp_voice WHERE channel_id = ?`, chID)
}

// ---- voice events ----

func (t *tv) onVoice(v *discordgo.VoiceStateUpdate) {
	before := ""
	if v.BeforeUpdate != nil {
		before = v.BeforeUpdate.ChannelID
	}
	if before == v.ChannelID { // mute, deafen, stream... not a join or leave
		return
	}
	if before != "" {
		t.cleanup(v.GuildID, before)
	}
	if v.ChannelID != "" && v.ChannelID == commands.ChannelID(t.ctx, t.d, v.GuildID, hubKey) {
		t.create(v)
	}
}

// cleanup deletes a temp channel once its last person leaves.
func (t *tv) cleanup(guildID, chID string) {
	if _, ok := t.owner(t.ctx, guildID, chID); ok && t.occupants(guildID, chID) == 0 {
		t.drop(t.ctx, chID)
	}
}

// sweep runs when a guild loads (including after a restart): forget channels deleted while we were away, delete empty ones.
func (t *tv) sweep(g *discordgo.Guild) {
	rows, err := t.d.DB.QueryContext(t.ctx, `SELECT channel_id FROM temp_voice WHERE guild_id = ?`, g.ID)
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() { // collect first: the DB has one connection
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	exists, used := map[string]bool{}, map[string]bool{}
	for _, c := range g.Channels {
		exists[c.ID] = true
	}
	for _, vs := range g.VoiceStates {
		used[vs.ChannelID] = true
	}
	for _, id := range ids {
		switch {
		case !exists[id]:
			_, _ = t.d.DB.ExecContext(t.ctx, `DELETE FROM temp_voice WHERE channel_id = ?`, id)
		case !used[id]:
			t.drop(t.ctx, id)
		}
	}
}

func (t *tv) create(v *discordgo.VoiceStateUpdate) {
	t.mu.Lock()
	defer t.mu.Unlock()
	ctx, s, uid := t.ctx, t.s, v.UserID
	move := func(chID string) error {
		return s.GuildMemberMove(v.GuildID, uid, &chID, discordgo.WithContext(ctx))
	}

	// Already own one? Go back to it instead of making another.
	var existing string
	if t.d.DB.QueryRowContext(ctx, `SELECT channel_id FROM temp_voice WHERE guild_id = ? AND owner_id = ?`, v.GuildID, uid).Scan(&existing) == nil {
		if move(existing) == nil {
			return
		}
		_, _ = t.d.DB.ExecContext(ctx, `DELETE FROM temp_voice WHERE channel_id = ?`, existing) // it's gone
	}

	st := t.load(ctx, v.GuildID, uid)
	name := st.Name
	if name == "" {
		who := "Someone"
		m := v.Member
		if m == nil {
			m, _ = s.State.Member(v.GuildID, uid)
		}
		if m != nil {
			who = m.DisplayName()
		}
		name = who + "'s channel"
	}
	data := discordgo.GuildChannelCreateData{Name: truncate(name, 100), Type: discordgo.ChannelTypeGuildVoice, UserLimit: st.Limit}
	if hub, err := s.State.Channel(v.ChannelID); err == nil {
		data.ParentID = hub.ParentID // same category as the create channel
	}
	ch, err := s.GuildChannelCreateComplex(v.GuildID, data, discordgo.WithContext(ctx))
	if err != nil {
		t.d.Log.Error("create temp voice channel", "err", err)
		return
	}
	if _, err := t.d.DB.ExecContext(ctx, `INSERT INTO temp_voice (channel_id, guild_id, owner_id, created_at) VALUES (?, ?, ?, ?)`,
		ch.ID, v.GuildID, uid, time.Now().Unix()); err != nil {
		t.d.Log.Error("save temp voice channel", "err", err)
		_, _ = s.ChannelDelete(ch.ID, discordgo.WithContext(ctx))
		return
	}
	if err := t.grantOwner(ctx, ch.ID, uid); err != nil {
		t.d.Log.Warn("grant owner connect", "err", err)
	}
	if st.Locked {
		if err := t.setLocked(ctx, ch, true); err != nil {
			t.d.Log.Warn("lock new channel", "err", err)
		}
	}
	if err := move(ch.ID); err != nil { // they left already, or the bot lacks Move Members
		t.d.Log.Warn("move to temp voice channel", "err", err)
		t.drop(ctx, ch.ID)
		return
	}
	if fresh, err := s.Channel(ch.ID, discordgo.WithContext(ctx)); err == nil {
		ch = fresh
	}
	e, comps := panel(ch, uid)
	msg, err := s.ChannelMessageSendComplex(ch.ID, &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{e}, Components: comps, AllowedMentions: &discordgo.MessageAllowedMentions{},
	}, discordgo.WithContext(ctx))
	if err != nil {
		t.d.Log.Warn("post voice panel", "err", err) // channel still works, just no panel
		return
	}
	_, _ = t.d.DB.ExecContext(ctx, `UPDATE temp_voice SET panel_id = ? WHERE channel_id = ?`, msg.ID, ch.ID)
}

// refresh re-renders the panel from the channel's real state.
func (t *tv) refresh(ctx context.Context, chID string) {
	var owner, panelID string
	if t.d.DB.QueryRowContext(ctx, `SELECT owner_id, panel_id FROM temp_voice WHERE channel_id = ?`, chID).Scan(&owner, &panelID) != nil || panelID == "" {
		return
	}
	ch, err := t.s.Channel(chID, discordgo.WithContext(ctx))
	if err != nil {
		return
	}
	e, comps := panel(ch, owner)
	embeds := []*discordgo.MessageEmbed{e}
	if _, err := t.s.ChannelMessageEditComplex(&discordgo.MessageEdit{ID: panelID, Channel: chID, Embeds: &embeds, Components: &comps}, discordgo.WithContext(ctx)); err != nil {
		t.d.Log.Warn("refresh voice panel", "err", err)
	}
}

// ---- /voice setup ----

func (t *tv) setup(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
	if !commands.IsStaff(ctx, t.d, i) {
		_ = commands.Ephemeral(s, i, "Only staff can set that up 🔒")
		return
	}
	if err := commands.DeferEphemeral(s, i); err != nil {
		return
	}
	reply := func(msg string) { finish(s, i, msg) }

	var hubID string
	if o := commands.OptMap(i.ApplicationCommandData().Options[0].Options)["channel"]; o != nil {
		hubID = o.ChannelValue(s).ID
	} else {
		cat, err := s.GuildChannelCreateComplex(i.GuildID, discordgo.GuildChannelCreateData{Name: "Temp Voice", Type: discordgo.ChannelTypeGuildCategory}, discordgo.WithContext(ctx))
		if err != nil {
			reply("I couldn't create a category. Do I have Manage Channels?")
			return
		}
		hub, err := s.GuildChannelCreateComplex(i.GuildID, discordgo.GuildChannelCreateData{Name: "➕ Create VC", Type: discordgo.ChannelTypeGuildVoice, ParentID: cat.ID}, discordgo.WithContext(ctx))
		if err != nil {
			reply("I made the category but not the channel. Do I have Manage Channels?")
			return
		}
		hubID = hub.ID
	}
	if _, err := t.d.DB.ExecContext(ctx, `INSERT INTO guild_config (guild_id, key, value) VALUES (?, ?, ?)
		ON CONFLICT(guild_id, key) DO UPDATE SET value = excluded.value`, i.GuildID, "channel."+hubKey, hubID); err != nil {
		t.d.Log.Error("save voice hub", "err", err)
		reply("Couldn't save that, try again.")
		return
	}
	reply(fmt.Sprintf("Done! Joining <#%s> now gives people their own channel. I need **Manage Channels** and **Move Members** for that.", hubID))
}

// ---- panel buttons and modals ----

func finish(s *discordgo.Session, i *discordgo.InteractionCreate, msg string) {
	_, _ = s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &msg})
}

func modalValue(i *discordgo.InteractionCreate, id string) string {
	for _, row := range i.ModalSubmitData().Components {
		if ar, ok := row.(*discordgo.ActionsRow); ok {
			for _, c := range ar.Components {
				if ti, ok := c.(*discordgo.TextInput); ok && ti.CustomID == id {
					return ti.Value
				}
			}
		}
	}
	return ""
}

func (t *tv) askModal(s *discordgo.Session, i *discordgo.InteractionCreate, action, chID, title, label string, max int, prefill string) {
	err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseModal,
		Data: &discordgo.InteractionResponseData{
			CustomID: "vc:" + action + "-m:" + chID, Title: title,
			Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
				discordgo.TextInput{CustomID: "v", Label: label, Style: discordgo.TextInputShort, Required: true, MaxLength: max, Value: prefill},
			}}},
		},
	})
	if err != nil {
		t.d.Log.Error("open voice modal", "err", err)
	}
}

func (t *tv) component(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
	if i.Member == nil {
		return
	}
	var id string
	if i.Type == discordgo.InteractionModalSubmit {
		id = i.ModalSubmitData().CustomID
	} else {
		id = i.MessageComponentData().CustomID
	}
	parts := strings.Split(id, ":")
	if len(parts) != 3 {
		return
	}
	action, chID := parts[1], parts[2]
	owner, ok := t.owner(ctx, i.GuildID, chID)
	if !ok {
		_ = commands.Ephemeral(s, i, "This channel isn't a temporary one anymore.")
		return
	}
	if action == "claim" {
		t.claim(ctx, s, i, chID, owner)
		return
	}
	if i.Member.User.ID != owner && !commands.IsStaff(ctx, t.d, i) {
		_ = commands.Ephemeral(s, i, "Only <@"+owner+"> can change this channel 🔒")
		return
	}

	cur, _ := s.State.Channel(chID) // only used to prefill the modals; nil is fine
	switch action {
	case "rename":
		prefill := ""
		if cur != nil {
			prefill = cur.Name
		}
		t.askModal(s, i, "rename", chID, "Rename your channel", "New name", 100, prefill)
	case "limit":
		prefill := ""
		if cur != nil {
			prefill = strconv.Itoa(cur.UserLimit)
		}
		t.askModal(s, i, "limit", chID, "Set a user limit", "Max people (0 = no limit)", 2, prefill)
	case "lock":
		t.change(ctx, s, i, chID, owner, func(st *settings, ch *discordgo.Channel) (string, error) {
			st.Locked = !locked(ch)
			if err := t.setLocked(ctx, ch, st.Locked); err != nil {
				return "", err
			}
			if st.Locked {
				return "Locked 🔒 Only people already in here (and you) can join.", nil
			}
			return "Unlocked 🔓 Anyone can join again.", nil
		})
	case "rename-m":
		name, ok := cleanName(modalValue(i, "v"))
		if !ok {
			_ = commands.Ephemeral(s, i, "Names need 1 to 100 characters.")
			return
		}
		t.change(ctx, s, i, chID, owner, func(st *settings, _ *discordgo.Channel) (string, error) {
			st.Name = name
			return "Renamed to **" + name + "** ✅", t.patch(ctx, chID, map[string]any{"name": name})
		})
	case "limit-m":
		n, err := parseLimit(modalValue(i, "v"))
		if err != nil {
			_ = commands.Ephemeral(s, i, err.Error())
			return
		}
		t.change(ctx, s, i, chID, owner, func(st *settings, _ *discordgo.Channel) (string, error) {
			st.Limit = n
			if n == 0 {
				return "Limit removed ✅", t.patch(ctx, chID, map[string]any{"user_limit": 0})
			}
			return fmt.Sprintf("Limit set to %d ✅", n), t.patch(ctx, chID, map[string]any{"user_limit": n})
		})
	}
}

// change defers (channel edits can be rate limited), runs fn against the owner's settings, saves them and refreshes the panel.
func (t *tv) change(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate, chID, owner string, fn func(*settings, *discordgo.Channel) (string, error)) {
	if err := commands.DeferEphemeral(s, i); err != nil {
		return
	}
	ch, err := s.Channel(chID, discordgo.WithContext(ctx))
	if err != nil {
		finish(s, i, "I can't find that channel anymore.")
		return
	}
	st := t.load(ctx, i.GuildID, owner)
	msg, err := fn(&st, ch)
	if err != nil {
		t.d.Log.Warn("voice change", "err", err)
		finish(s, i, "Discord wouldn't let me do that. (Channel renames are limited to 2 every 10 minutes.)")
		return
	}
	t.save(ctx, i.GuildID, owner, st)
	t.refresh(ctx, chID)
	finish(s, i, msg)
}

// claim hands an abandoned channel to someone who's in it.
func (t *tv) claim(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate, chID, owner string) {
	user := i.Member.User.ID
	switch {
	case user == owner:
		_ = commands.Ephemeral(s, i, "You already own this channel 🙂")
		return
	case !t.inChannel(i.GuildID, chID, user):
		_ = commands.Ephemeral(s, i, "Join the channel first, then claim it.")
		return
	case t.inChannel(i.GuildID, chID, owner):
		_ = commands.Ephemeral(s, i, "<@"+owner+"> is still here, so it isn't up for grabs.")
		return
	}
	if err := commands.DeferEphemeral(s, i); err != nil {
		return
	}
	if _, err := t.d.DB.ExecContext(ctx, `UPDATE temp_voice SET owner_id = ? WHERE channel_id = ?`, user, chID); err != nil {
		finish(s, i, "Couldn't claim it, try again.")
		return
	}
	if err := t.grantOwner(ctx, chID, user); err != nil {
		t.d.Log.Warn("grant new owner", "err", err)
	}
	_ = s.ChannelPermissionDelete(chID, owner, discordgo.WithContext(ctx)) // old owner is just a regular member now
	t.refresh(ctx, chID)
	finish(s, i, "It's yours now 🎙️")
}
