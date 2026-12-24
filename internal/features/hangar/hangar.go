// Package hangar: members record the ships they own, and the org can see its combined fleet.
//
//	/hangar add|remove|list   a member's own ships (quantity, optional nickname)
//	/fleet                    org-wide totals per ship, paginated
//	/who-owns <ship>          which members own a ship
package hangar

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/bwmarrin/discordgo"

	"github.com/squeaky-joe/star-junkie/internal/commands"
)

// ShipNames suggests ship names matching a query (wiki.ShipNames).
type ShipNames func(ctx context.Context, q string, limit int) []string

const (
	pageSize = 15
	embedMax = 3800 // stay under the 4096 description limit
	nickMax  = 32
)

type h struct {
	d     commands.Deps
	names ShipNames
	s     *discordgo.Session
	board *board
}

// Register adds /hangar, /fleet, /who-owns and /fleetboard, and starts the board's background refresh.
func Register(ctx context.Context, r *commands.Registry, s *discordgo.Session, d commands.Deps, names ShipNames) {
	x := &h{d: d, names: names, s: s}
	x.board = newBoard(x)
	x.board.addCommand(r)
	go x.board.loop(ctx)
	str := func(name, desc string, req, auto bool) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: name, Description: desc, Required: req, Autocomplete: auto}
	}
	qty := func(desc string) *discordgo.ApplicationCommandOption {
		one := float64(1)
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionInteger, Name: "quantity", Description: desc, MinValue: &one, MaxValue: maxQty}
	}
	sub := func(name, desc string, opts ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: desc, Options: opts}
	}
	nick := str("nickname", "Your name for this ship", false, false)
	nick.MaxLength = nickMax

	r.Add(commands.Command{
		Def: &discordgo.ApplicationCommand{
			Name: "hangar", Description: "Track the ships you own", Contexts: commands.GuildOnly,
			Options: []*discordgo.ApplicationCommandOption{
				sub("add", "Add a ship to your hangar", str("ship", "Start typing a ship name", true, true), qty("How many (default 1)"), nick),
				sub("remove", "Remove a ship from your hangar", str("ship", "Ship to remove", true, true), qty("How many to remove (default: all)")),
				sub("list", "Show a hangar", &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionUser, Name: "member", Description: "Whose hangar (default: yours)"}),
			},
		},
		Handle:       x.hangar,
		Autocomplete: x.autocomplete,
	})
	r.Add(commands.Command{
		Def:    &discordgo.ApplicationCommand{Name: "fleet", Description: "The org's combined fleet", Contexts: commands.GuildOnly},
		Handle: x.fleetCmd,
	})
	r.Add(commands.Command{
		Def: &discordgo.ApplicationCommand{
			Name: "who-owns", Description: "Which members own a ship", Contexts: commands.GuildOnly,
			Options: []*discordgo.ApplicationCommandOption{str("ship", "Start typing a ship name", true, true)},
		},
		Handle:       x.whoOwns,
		Autocomplete: x.autocomplete,
	})
	r.Component("hg", x.component)
}

// ---- pure helpers ----

// resolveShip picks the canonical name from suggestions: an exact (case-insensitive) match,
// or the single suggestion containing the input. A typo can't create a junk ship.
func resolveShip(input string, suggestions []string) (string, bool) {
	in := strings.TrimSpace(input)
	if in == "" {
		return "", false
	}
	for _, s := range suggestions {
		if strings.EqualFold(s, in) {
			return s, true
		}
	}
	if len(suggestions) == 1 && strings.Contains(strings.ToLower(suggestions[0]), strings.ToLower(in)) {
		return suggestions[0], true
	}
	return "", false
}

func cleanNick(in string) string {
	n := strings.Join(strings.Fields(in), " ")
	if r := []rune(n); len(r) > nickMax {
		n = string(r[:nickMax])
	}
	return n
}

func pageCount(n int) int {
	if n <= 0 {
		return 1
	}
	return (n + pageSize - 1) / pageSize
}

func clampPage(p, n int) int {
	return max(0, min(p, pageCount(n)-1))
}

// fleetLines renders one page of fleet totals and stays under embedMax characters.
func fleetLines(lines []FleetLine, page int) string {
	page = clampPage(page, len(lines))
	end := min((page+1)*pageSize, len(lines))
	var b strings.Builder
	for _, l := range lines[page*pageSize : end] {
		row := fmt.Sprintf("**%d×** %s · %s\n", l.Total, l.Ship, plural(l.Owners, "owner"))
		if b.Len()+len(row) > embedMax {
			break
		}
		b.WriteString(row)
	}
	return b.String()
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func hangarLine(r Row) string {
	s := fmt.Sprintf("**%d×** %s", r.Quantity, r.Ship)
	if r.Nickname != "" {
		s += " “" + r.Nickname + "”"
	}
	return s
}

func ownerLine(r Row) string {
	s := "<@" + r.UserID + ">"
	if r.Quantity > 1 {
		s += fmt.Sprintf(" ×%d", r.Quantity)
	}
	if r.Nickname != "" {
		s += " “" + r.Nickname + "”"
	}
	return s
}

// joinCapped joins lines, stopping before limit characters and noting how many were left out.
func joinCapped(lines []string, limit int) string {
	var b strings.Builder
	for i, l := range lines {
		if b.Len()+len(l)+1 > limit {
			fmt.Fprintf(&b, "…and %d more", len(lines)-i)
			break
		}
		b.WriteString(l + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// ---- handlers ----

func (x *h) hangar(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
	sub := i.ApplicationCommandData().Options[0]
	o := commands.OptMap(sub.Options)
	uid := i.Member.User.ID
	fail := func(err error) {
		x.d.Log.Error("hangar", "sub", sub.Name, "err", err)
		_ = commands.Ephemeral(s, i, "Something went wrong saving that. Try again in a moment.")
	}
	switch sub.Name {
	case "add", "remove":
		raw := o["ship"].StringValue()
		ship, ok := resolveShip(raw, x.names(ctx, raw, 25))
		if sub.Name == "remove" && !ok {
			ship, ok = strings.TrimSpace(raw), true // allow removing a ship that has since left the list
		}
		if !ok {
			_ = commands.Ephemeral(s, i, "I don't know a ship called **"+raw+"**. Pick one from the autocomplete list.")
			return
		}
		q := 1
		if v, ok := o["quantity"]; ok {
			q = int(v.IntValue())
		}
		if sub.Name == "add" {
			n := ""
			if v, ok := o["nickname"]; ok {
				n = cleanNick(v.StringValue())
			}
			total, err := addShip(ctx, x.d.DB, i.GuildID, uid, ship, q, n)
			if err != nil {
				fail(err)
				return
			}
			x.board.poke(i.GuildID)
			_ = commands.Ephemeral(s, i, fmt.Sprintf("Added **%s**. You now have **%d** in your hangar.", ship, total))
			return
		}
		if _, ok := o["quantity"]; !ok {
			q = 0 // no quantity = remove them all
		}
		left, had, err := removeShip(ctx, x.d.DB, i.GuildID, uid, ship, q)
		if err == nil && had {
			x.board.poke(i.GuildID)
		}
		switch {
		case err != nil:
			fail(err)
		case !had:
			_ = commands.Ephemeral(s, i, "You don't have **"+ship+"** in your hangar.")
		case left == 0:
			_ = commands.Ephemeral(s, i, "Removed **"+ship+"** from your hangar.")
		default:
			_ = commands.Ephemeral(s, i, fmt.Sprintf("Removed some. You still have **%d× %s**.", left, ship))
		}
	case "list":
		target := i.Member.User
		if v, ok := o["member"]; ok {
			target = v.UserValue(s)
		}
		rows, err := userShips(ctx, x.d.DB, i.GuildID, target.ID)
		if err != nil {
			fail(err)
			return
		}
		e := &discordgo.MessageEmbed{Title: "Hangar", Color: commands.ColorOrange}
		if len(rows) == 0 {
			e.Description = "<@" + target.ID + "> hasn't added any ships yet. `/hangar add` to start."
		} else {
			total := 0
			lines := make([]string, len(rows))
			for k, r := range rows {
				total += r.Quantity
				lines[k] = hangarLine(r)
			}
			e.Description = "<@" + target.ID + ">\n\n" + joinCapped(lines, embedMax)
			e.Footer = &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("%d types, %d ships total", len(rows), total)}
		}
		_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Embeds: []*discordgo.MessageEmbed{e}, Flags: discordgo.MessageFlagsEphemeral, AllowedMentions: &discordgo.MessageAllowedMentions{}},
		})
	}
}

func (x *h) whoOwns(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
	raw := i.ApplicationCommandData().Options[0].StringValue()
	ship, ok := resolveShip(raw, x.names(ctx, raw, 25))
	if !ok {
		ship = strings.TrimSpace(raw) // still check the DB: the ship may have left the list
	}
	rows, err := owners(ctx, x.d.DB, i.GuildID, ship)
	if err != nil {
		x.d.Log.Error("who-owns", "err", err)
		_ = commands.Ephemeral(s, i, "Something went wrong. Try again in a moment.")
		return
	}
	if len(rows) == 0 {
		_ = commands.Ephemeral(s, i, "Nobody has **"+ship+"** in their hangar yet.")
		return
	}
	total := 0
	lines := make([]string, len(rows))
	for k, r := range rows {
		total += r.Quantity
		lines[k] = ownerLine(r)
	}
	e := &discordgo.MessageEmbed{
		Title: rows[0].Ship, Color: commands.ColorOrange, Description: joinCapped(lines, embedMax),
		Footer: &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("%s, %d total", plural(len(rows), "owner"), total)},
	}
	_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Embeds: []*discordgo.MessageEmbed{e}, AllowedMentions: &discordgo.MessageAllowedMentions{}},
	})
}

func fleetEmbed(lines []FleetLine, page int) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	page = clampPage(page, len(lines))
	e := &discordgo.MessageEmbed{Title: "🚀 Org Fleet", Color: commands.ColorOrange}
	if len(lines) == 0 {
		e.Description = "No ships yet. Add yours with `/hangar add`."
		return e, nil
	}
	total := 0
	for _, l := range lines {
		total += l.Total
	}
	e.Description = fleetLines(lines, page)
	e.Footer = &discordgo.MessageEmbedFooter{Text: fmt.Sprintf("%d ships, %d types · page %d/%d", total, len(lines), page+1, pageCount(len(lines)))}
	if pageCount(len(lines)) == 1 {
		return e, nil
	}
	return e, []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "Prev", Style: discordgo.SecondaryButton, CustomID: "hg:fleet:" + strconv.Itoa(page-1), Disabled: page == 0},
		discordgo.Button{Label: "Next", Style: discordgo.SecondaryButton, CustomID: "hg:fleet:" + strconv.Itoa(page+1), Disabled: page >= pageCount(len(lines))-1},
	}}}
}

func (x *h) fleetCmd(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
	lines, err := fleet(ctx, x.d.DB, i.GuildID)
	if err != nil {
		x.d.Log.Error("fleet", "err", err)
		_ = commands.Ephemeral(s, i, "Something went wrong. Try again in a moment.")
		return
	}
	e, comps := fleetEmbed(lines, 0)
	_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Embeds: []*discordgo.MessageEmbed{e}, Components: comps},
	})
}

// component handles the fleet Prev/Next buttons: "hg:fleet:<page>".
func (x *h) component(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
	parts := strings.Split(i.MessageComponentData().CustomID, ":")
	if len(parts) != 3 || parts[1] != "fleet" || i.GuildID == "" {
		return
	}
	page, _ := strconv.Atoi(parts[2])
	lines, err := fleet(ctx, x.d.DB, i.GuildID)
	if err != nil {
		x.d.Log.Error("fleet page", "err", err)
		return
	}
	e, comps := fleetEmbed(lines, page)
	_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{Embeds: []*discordgo.MessageEmbed{e}, Components: comps},
	})
}

func (x *h) autocomplete(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
	data := i.ApplicationCommandData()
	opts := data.Options
	remove := false
	if data.Name == "hangar" && len(opts) > 0 {
		remove = opts[0].Name == "remove"
		opts = opts[0].Options
	}
	var q string
	for _, o := range opts {
		if o.Focused {
			q = o.StringValue()
		}
	}
	var names []string
	if remove { // offer the ships this member actually has
		rows, _ := userShips(ctx, x.d.DB, i.GuildID, i.Member.User.ID)
		needle := strings.ToLower(strings.TrimSpace(q))
		for _, r := range rows {
			if strings.Contains(strings.ToLower(r.Ship), needle) && len(names) < 25 {
				names = append(names, r.Ship)
			}
		}
	} else {
		names = x.names(ctx, q, 25)
	}
	choices := make([]*discordgo.ApplicationCommandOptionChoice, 0, len(names))
	for _, n := range names {
		choices = append(choices, &discordgo.ApplicationCommandOptionChoice{Name: truncate(n, 100), Value: truncate(n, 100)})
	}
	_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionApplicationCommandAutocompleteResult,
		Data: &discordgo.InteractionResponseData{Choices: choices},
	})
}
