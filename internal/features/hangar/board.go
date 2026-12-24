package hangar

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/squeaky-joe/star-junkie/internal/commands"
	"github.com/squeaky-joe/star-junkie/internal/db"
)

// The fleet board is one message in a fixed channel that the bot keeps up to date, so the
// org's fleet is always visible. Settings live in guild_config (no migration needed).
const (
	boardChannelKey = "fleetboard.channel"
	boardMessageKey = "fleetboard.message"
	boardEvery      = 10 * time.Minute // safety refresh; changes also trigger one within boardDebounce
	boardDebounce   = 5 * time.Second
	boardStartDelay = 20 * time.Second // let the gateway session open before the first edit
	boardMax        = 3900             // description budget (Discord allows 4096)
)

type board struct {
	x    *h
	kick chan string // guild IDs whose hangars changed

	mu   sync.Mutex
	last map[string]string // guild -> digest of what is currently posted
}

func newBoard(x *h) *board {
	return &board{x: x, kick: make(chan string, 64), last: map[string]string{}}
}

// poke asks for a refresh of a guild's board soon. It never blocks, and does nothing if the guild has no board.
func (b *board) poke(guildID string) {
	select {
	case b.kick <- guildID:
	default: // the queue is full; the periodic refresh will catch up
	}
}

// ---- pure rendering ----

// boardRows renders fleet totals in a single description, cutting off at limit characters.
// It returns how many ship types did not fit.
func boardRows(lines []FleetLine, limit int) (string, int) {
	var sb strings.Builder
	for n, l := range lines {
		row := fmt.Sprintf("**%d×** %s · %s\n", l.Total, l.Ship, plural(l.Owners, "owner"))
		rest := len(lines) - n
		reserve := 0
		if rest > 1 {
			reserve = 80 // room for the "…and N more" line
		}
		if sb.Len()+len(row)+reserve > limit {
			return sb.String(), rest
		}
		sb.WriteString(row)
	}
	return sb.String(), 0
}

func boardEmbed(lines []FleetLine, updated time.Time) *discordgo.MessageEmbed {
	e := &discordgo.MessageEmbed{Title: "🚀 Org Fleet", Color: commands.ColorOrange, Timestamp: updated.UTC().Format(time.RFC3339)}
	if len(lines) == 0 {
		e.Description = "No ships yet. Add yours with `/hangar add`."
		return e
	}
	total := 0
	for _, l := range lines {
		total += l.Total
	}
	desc, hidden := boardRows(lines, boardMax)
	if hidden > 0 {
		desc += fmt.Sprintf("…and %d more ship types. Use `/fleet` to browse them all.", hidden)
	}
	e.Description = desc
	e.Footer = &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("%d ships, %d types · updates automatically", total, len(lines))}
	return e
}

// boardDigest identifies what an embed shows, ignoring the timestamp, so we only edit on real changes.
func boardDigest(e *discordgo.MessageEmbed) string {
	foot := ""
	if e.Footer != nil {
		foot = e.Footer.Text
	}
	sum := sha256.Sum256([]byte(e.Title + "\x00" + e.Description + "\x00" + foot))
	return hex.EncodeToString(sum[:])
}

// ---- refreshing ----

func (b *board) guilds(ctx context.Context) []string {
	rows, err := b.x.d.DB.QueryContext(ctx, `SELECT guild_id FROM guild_config WHERE key = ? AND value != ''`, boardChannelKey)
	if err != nil {
		b.x.d.Log.Error("fleetboard guilds", "err", err)
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var g string
		if rows.Scan(&g) == nil {
			out = append(out, g)
		}
	}
	return out
}

// refresh brings one guild's board up to date. With force it re-edits even if nothing changed.
func (b *board) refresh(ctx context.Context, guildID string, force bool) error {
	d := b.x.d
	chID, _ := db.GetConfig(ctx, d.DB, guildID, boardChannelKey)
	if chID == "" {
		return nil
	}
	lines, err := fleet(ctx, d.DB, guildID)
	if err != nil {
		return err
	}
	e := boardEmbed(lines, time.Now())
	digest := boardDigest(e)

	b.mu.Lock()
	same := b.last[guildID] == digest
	b.mu.Unlock()
	if same && !force {
		return nil
	}

	embeds := []*discordgo.MessageEmbed{e}
	msgID, _ := db.GetConfig(ctx, d.DB, guildID, boardMessageKey)
	if msgID != "" {
		_, err := b.x.s.ChannelMessageEditComplex(&discordgo.MessageEdit{Channel: chID, ID: msgID, Embeds: &embeds})
		if err == nil {
			b.remember(guildID, digest)
			return nil
		}
		if !isUnknownMessage(err) {
			return err
		}
		// someone deleted the post: fall through and post a fresh one
	}
	m, err := b.x.s.ChannelMessageSendComplex(chID, &discordgo.MessageSend{Embeds: embeds, AllowedMentions: &discordgo.MessageAllowedMentions{}})
	if err != nil {
		return err
	}
	if err := db.SetConfig(ctx, d.DB, guildID, boardMessageKey, m.ID); err != nil {
		return err
	}
	b.remember(guildID, digest)
	return nil
}

func (b *board) remember(guildID, digest string) {
	b.mu.Lock()
	b.last[guildID] = digest
	b.mu.Unlock()
}

func (b *board) forget(guildID string) {
	b.mu.Lock()
	delete(b.last, guildID)
	b.mu.Unlock()
}

func isUnknownMessage(err error) bool {
	var re *discordgo.RESTError
	return errors.As(err, &re) && re.Message != nil && re.Message.Code == discordgo.ErrCodeUnknownMessage
}

func (b *board) refreshAll(ctx context.Context) {
	for _, g := range b.guilds(ctx) {
		if err := b.refresh(ctx, g, false); err != nil {
			b.x.d.Log.Warn("fleetboard refresh", "guild", g, "err", err)
		}
	}
}

// loop runs the periodic refresh and handles pokes with a short debounce, so a burst of /hangar edits is one edit.
func (b *board) loop(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(boardStartDelay):
	}
	t := time.NewTicker(boardEvery)
	defer t.Stop()
	b.refreshAll(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			b.refreshAll(ctx)
		case g := <-b.kick:
			pending := map[string]bool{g: true}
			wait := time.After(boardDebounce)
		drain:
			for {
				select {
				case g2 := <-b.kick:
					pending[g2] = true
				case <-wait:
					break drain
				case <-ctx.Done():
					return
				}
			}
			for g := range pending {
				if err := b.refresh(ctx, g, false); err != nil {
					b.x.d.Log.Warn("fleetboard refresh", "guild", g, "err", err)
				}
			}
		}
	}
}

// ---- /fleetboard ----

func (b *board) addCommand(r *commands.Registry) {
	perm := int64(discordgo.PermissionManageGuild)
	sub := discordgo.ApplicationCommandOptionSubCommand
	r.Add(commands.Command{
		Def: &discordgo.ApplicationCommand{
			Name: "fleetboard", Description: "A fleet post that keeps itself up to date", Contexts: commands.GuildOnly, DefaultMemberPermissions: &perm,
			Options: []*discordgo.ApplicationCommandOption{
				{Type: sub, Name: "set", Description: "Post the fleet board in a channel (Manage Server)", Options: []*discordgo.ApplicationCommandOption{{
					Type: discordgo.ApplicationCommandOptionChannel, Name: "channel", Description: "Where the board lives", Required: true,
					ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildText, discordgo.ChannelTypeGuildNews},
				}}},
				{Type: sub, Name: "refresh", Description: "Update the board now"},
				{Type: sub, Name: "off", Description: "Stop updating and delete the board post (Manage Server)"},
			},
		},
		Handle: b.handle,
	})
}

func canManage(i *discordgo.InteractionCreate) bool {
	return i.Member != nil && i.Member.Permissions&(discordgo.PermissionManageGuild|discordgo.PermissionAdministrator) != 0
}

func (b *board) handle(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
	if !canManage(i) {
		_ = commands.Ephemeral(s, i, "You need Manage Server for that.")
		return
	}
	d := b.x.d
	sc := i.ApplicationCommandData().Options[0]
	oldCh, _ := db.GetConfig(ctx, d.DB, i.GuildID, boardChannelKey)
	oldMsg, _ := db.GetConfig(ctx, d.DB, i.GuildID, boardMessageKey)

	switch sc.Name {
	case "set":
		ch := sc.Options[0].ChannelValue(s)
		if ch == nil {
			_ = commands.Ephemeral(s, i, "I couldn't read that channel.")
			return
		}
		_ = commands.DeferEphemeral(s, i)
		if oldCh != "" && oldCh != ch.ID && oldMsg != "" {
			_ = s.ChannelMessageDelete(oldCh, oldMsg) // moving the board: remove the old post
		}
		if oldCh != ch.ID {
			_ = db.SetConfig(ctx, d.DB, i.GuildID, boardMessageKey, "")
		}
		if err := db.SetConfig(ctx, d.DB, i.GuildID, boardChannelKey, ch.ID); err != nil {
			d.Log.Error("fleetboard set", "err", err)
			followup(s, i, "Couldn't save that, try again.")
			return
		}
		b.forget(i.GuildID)
		if err := b.refresh(ctx, i.GuildID, true); err != nil {
			d.Log.Warn("fleetboard post", "err", err)
			followup(s, i, fmt.Sprintf("Saved <#%s>, but I couldn't post there. Check I can View Channel, Send Messages and Embed Links. I'll keep retrying.", ch.ID))
			return
		}
		followup(s, i, fmt.Sprintf("The fleet board is live in <#%s>. It updates itself every few minutes and whenever someone changes their hangar.", ch.ID))
	case "refresh":
		if oldCh == "" {
			_ = commands.Ephemeral(s, i, "There's no fleet board yet. Use `/fleetboard set`.")
			return
		}
		_ = commands.DeferEphemeral(s, i)
		if err := b.refresh(ctx, i.GuildID, true); err != nil {
			d.Log.Warn("fleetboard refresh", "err", err)
			followup(s, i, "Couldn't update the board. Check I can post in <#"+oldCh+">.")
			return
		}
		followup(s, i, "Updated.")
	case "off":
		if oldCh == "" {
			_ = commands.Ephemeral(s, i, "There's no fleet board to turn off.")
			return
		}
		if oldMsg != "" {
			_ = s.ChannelMessageDelete(oldCh, oldMsg)
		}
		_ = db.SetConfig(ctx, d.DB, i.GuildID, boardChannelKey, "")
		_ = db.SetConfig(ctx, d.DB, i.GuildID, boardMessageKey, "")
		b.forget(i.GuildID)
		_ = commands.Ephemeral(s, i, "The fleet board is off and its post is deleted.")
	}
}

func followup(s *discordgo.Session, i *discordgo.InteractionCreate, msg string) {
	_, _ = s.FollowupMessageCreate(i.Interaction, true, &discordgo.WebhookParams{Content: msg})
}
