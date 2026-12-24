package ops

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/squeaky-joe/star-junkie/internal/commands"
	"github.com/squeaky-joe/star-junkie/internal/db"
)

func canCreate(ctx context.Context, d commands.Deps, i *discordgo.InteractionCreate) bool {
	if commands.IsStaff(ctx, d, i) {
		return true
	}
	j := commands.RoleID(ctx, d, i.GuildID, "junkie")
	return i.Member != nil && j != "" && slices.Contains(i.Member.Roles, j)
}

func canManage(ctx context.Context, d commands.Deps, i *discordgo.InteractionCreate, o Op) bool {
	return commands.IsStaff(ctx, d, i) || (i.Member != nil && i.Member.User.ID == o.Creator)
}

func opOption() *discordgo.ApplicationCommandOption {
	return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionInteger, Name: "op", Description: "Which op (start typing its name)", Required: true, Autocomplete: true}
}

func roleOptionName(role string) string { return strings.ToLower(role) }

func Register(r *commands.Registry, d commands.Deps) {
	sub := func(name, desc string, opts ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: desc, Options: opts}
	}
	str := func(name, desc string, req bool, max int) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: name, Description: desc, Required: req, MaxLength: max}
	}
	zero, one, four := 0.0, 1.0, float64(MaxShips)
	shipAdd := []*discordgo.ApplicationCommandOption{
		opOption(),
		{Type: discordgo.ApplicationCommandOptionString, Name: "ship", Description: "Ship name (start typing)", Required: true, Autocomplete: true, MaxLength: 60},
	}
	for _, role := range Roles {
		shipAdd = append(shipAdd, &discordgo.ApplicationCommandOption{
			Type: discordgo.ApplicationCommandOptionInteger, Name: roleOptionName(role), Description: "How many " + role + " seats",
			MinValue: &zero, MaxValue: MaxSeatsPerShip,
		})
	}
	r.Add(commands.Command{
		Def: &discordgo.ApplicationCommand{
			Name: "ops", Description: "Plan an operation with seat-by-seat crew signup", Contexts: commands.GuildOnly,
			Options: []*discordgo.ApplicationCommandOption{
				sub("create", "Post a new op", str("title", "What's the op?", true, 100), str("date", "Date, like 2026-12-05", false, 10), str("time", "Time, like 20:00 or 8pm (server time zone)", false, 8)),
				sub("ship-add", "Add a ship and its seats to an op", shipAdd...),
				sub("ship-remove", "Remove a ship from an op", opOption(), &discordgo.ApplicationCommandOption{
					Type: discordgo.ApplicationCommandOptionInteger, Name: "number", Description: "Ship number shown in the post", Required: true, MinValue: &one, MaxValue: four}),
				sub("close", "Lock signups (the post stays up)", opOption()),
				sub("cancel", "Cancel an op", opOption()),
			},
		},
		Handle: func(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
			handle(ctx, s, i, d)
		},
		Autocomplete: func(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
			autocomplete(ctx, s, i, d)
		},
	})
	r.Component("ops", func(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
		click(ctx, s, i, d)
	})
}

func autocomplete(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate, d commands.Deps) {
	var choices []*discordgo.ApplicationCommandOptionChoice
	data := i.ApplicationCommandData()
	if len(data.Options) > 0 {
		for _, o := range data.Options[0].Options {
			if !o.Focused {
				continue
			}
			q := strings.TrimSpace(fmt.Sprint(o.Value))
			switch o.Name {
			case "ship":
				for _, n := range wikiShips(ctx, q) {
					choices = append(choices, &discordgo.ApplicationCommandOptionChoice{Name: n, Value: n})
				}
				if q != "" && len(choices) < 25 && !slices.ContainsFunc(choices, func(c *discordgo.ApplicationCommandOptionChoice) bool { return strings.EqualFold(c.Name, q) }) {
					choices = append(choices, &discordgo.ApplicationCommandOptionChoice{Name: trunc(q, 100), Value: trunc(q, 60)}) // any ship, even if the list is stale
				}
			case "op":
				ops, _ := listOps(ctx, d.DB, i.GuildID, q, 25)
				for _, op := range ops {
					choices = append(choices, &discordgo.ApplicationCommandOptionChoice{Name: trunc(fmt.Sprintf("#%d %s", op.ID, op.Title), 100), Value: op.ID})
				}
			}
		}
	}
	_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionApplicationCommandAutocompleteResult,
		Data: &discordgo.InteractionResponseData{Choices: choices},
	})
}

func handle(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate, d commands.Deps) {
	if i.Member == nil {
		return
	}
	sc := i.ApplicationCommandData().Options[0]
	o := commands.OptMap(sc.Options)
	if sc.Name == "create" {
		create(ctx, s, i, d, o)
		return
	}
	opID := o["op"].IntValue()
	op, err := getOp(ctx, d.DB, i.GuildID, opID)
	if err != nil {
		_ = commands.Ephemeral(s, i, opError(d, err, opID))
		return
	}
	if !canManage(ctx, d, i, op) {
		_ = commands.Ephemeral(s, i, "Only the host or a Co-Pilot can change that op 🔒")
		return
	}
	var msg string
	switch sc.Name {
	case "ship-add":
		var specs []SeatSpec
		for _, role := range Roles {
			if v := o[roleOptionName(role)]; v != nil && v.IntValue() > 0 {
				specs = append(specs, SeatSpec{Role: role, Count: int(v.IntValue())})
			}
		}
		name := strings.TrimSpace(o["ship"].StringValue())
		if op, err = addShip(ctx, d.DB, i.GuildID, opID, name, specs); err == nil {
			msg = "Added " + name + " to op #" + strconv.FormatInt(opID, 10) + " 🚀"
		}
	case "ship-remove":
		if op, err = removeShip(ctx, d.DB, i.GuildID, opID, int(o["number"].IntValue())); err == nil {
			msg = "Ship removed."
		}
	case "close":
		if op.Status != StatusOpen {
			err = errNotOpen
		} else if err = setStatus(ctx, d.DB, i.GuildID, opID, StatusClosed); err == nil {
			op.Status, msg = StatusClosed, "Signups closed."
		}
	case "cancel":
		if op.Status == StatusCancelled {
			err = errors.New("that op is already cancelled")
		} else if err = setStatus(ctx, d.DB, i.GuildID, opID, StatusCancelled); err == nil {
			op.Status, msg = StatusCancelled, "Op cancelled."
		}
	}
	if err != nil {
		_ = commands.Ephemeral(s, i, opError(d, err, opID))
		return
	}
	syncMessage(ctx, s, d, op)
	_ = commands.Ephemeral(s, i, msg)
}

func opError(d commands.Deps, err error, id int64) string {
	switch {
	case errors.Is(err, errNoOp):
		return fmt.Sprintf("I can't find op #%d.", id)
	case errors.Is(err, errNotOpen), errors.Is(err, errTooMany), errors.Is(err, errNoSuchNum), errors.Is(err, errTaken),
		errors.Is(err, errNoSeat), errors.Is(err, errNoneHeld):
		return "Can't do that: " + err.Error() + "."
	}
	if strings.HasPrefix(err.Error(), "a ship") || strings.HasPrefix(err.Error(), "give the") || strings.HasPrefix(err.Error(), "seat counts") {
		return "Can't do that: " + err.Error() + "."
	}
	d.Log.Error("ops", "err", err)
	return "Couldn't save that, try again in a bit."
}

func create(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate, d commands.Deps, o map[string]*discordgo.ApplicationCommandInteractionDataOption) {
	if !canCreate(ctx, d, i) {
		_ = commands.Ephemeral(s, i, "Ops are planned by Star Junkies and staff. Apply with /apply to join the crew 🚀")
		return
	}
	get := func(k string) string {
		if v := o[k]; v != nil {
			return strings.TrimSpace(v.StringValue())
		}
		return ""
	}
	loc := time.UTC
	if name, _ := db.GetConfig(ctx, d.DB, i.GuildID, "timezone"); name != "" {
		if l, err := time.LoadLocation(name); err == nil {
			loc = l
		}
	}
	start, err := parseWhen(get("date"), get("time"), loc, time.Now())
	if err != nil {
		_ = commands.Ephemeral(s, i, err.Error())
		return
	}
	if !start.IsZero() && !start.After(time.Now()) {
		_ = commands.Ephemeral(s, i, "That time's already passed. Pick something in the future 🙂")
		return
	}
	op := Op{GuildID: i.GuildID, Title: get("title"), Creator: i.Member.User.ID, Status: StatusOpen}
	if !start.IsZero() {
		op.Start = start.Unix()
	}
	op.ChannelID = commands.ChannelID(ctx, d, i.GuildID, "event-calendar")
	if op.ChannelID == "" {
		op.ChannelID = i.ChannelID
	}
	if op.ID, err = createOp(ctx, d.DB, op); err != nil {
		d.Log.Error("create op", "err", err)
		_ = commands.Ephemeral(s, i, "Couldn't save that, try again in a bit.")
		return
	}
	msg, err := s.ChannelMessageSendComplex(op.ChannelID, &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{Embed(op)}, Components: Components(op), AllowedMentions: &discordgo.MessageAllowedMentions{},
	}, discordgo.WithContext(ctx))
	if err != nil {
		deleteOp(ctx, d.DB, op.ID)
		_ = commands.Ephemeral(s, i, "I couldn't post there. Check my permissions in that channel.")
		return
	}
	if err := setMessage(ctx, d.DB, op.ID, op.ChannelID, msg.ID); err != nil {
		d.Log.Error("save op message", "err", err)
	}
	_ = commands.Ephemeral(s, i, fmt.Sprintf("Op #%d is up in <#%s>. Add ships with `/ops ship-add` 🚀", op.ID, op.ChannelID))
}

func syncMessage(ctx context.Context, s *discordgo.Session, d commands.Deps, op Op) {
	if op.MessageID == "" {
		return
	}
	embeds := []*discordgo.MessageEmbed{Embed(op)}
	comps := Components(op)
	if _, err := s.ChannelMessageEditComplex(&discordgo.MessageEdit{ID: op.MessageID, Channel: op.ChannelID, Embeds: &embeds, Components: &comps}, discordgo.WithContext(ctx)); err != nil {
		d.Log.Warn("sync op message", "op", op.ID, "err", err)
	}
}

func click(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate, d commands.Deps) {
	if i.Member == nil {
		return
	}
	data := i.MessageComponentData()
	parts := strings.Split(data.CustomID, ":")
	if len(parts) < 3 {
		return
	}
	opID, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return
	}
	uid := i.Member.User.ID
	var op Op
	switch parts[1] {
	case "seat":
		if len(data.Values) != 1 {
			return
		}
		seatID, perr := strconv.ParseInt(data.Values[0], 10, 64)
		if perr != nil {
			return
		}
		op, err = claimSeat(ctx, d.DB, i.GuildID, opID, seatID, uid)
	case "leave":
		op, err = leaveSeat(ctx, d.DB, i.GuildID, opID, uid)
	default:
		return
	}
	if err != nil {
		if errors.Is(err, errTaken) {
			// Refresh the post anyway so the stale menu shows who has the seat.
			if cur, gerr := getOp(ctx, d.DB, i.GuildID, opID); gerr == nil {
				_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseUpdateMessage, Data: &discordgo.InteractionResponseData{
					Embeds: []*discordgo.MessageEmbed{Embed(cur)}, Components: Components(cur), AllowedMentions: &discordgo.MessageAllowedMentions{}}})
				_, _ = s.FollowupMessageCreate(i.Interaction, true, &discordgo.WebhookParams{Content: "Someone grabbed that seat first. Pick another!", Flags: discordgo.MessageFlagsEphemeral})
				return
			}
		}
		_ = commands.Ephemeral(s, i, opError(d, err, opID))
		return
	}
	_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{
			Embeds: []*discordgo.MessageEmbed{Embed(op)}, Components: Components(op), AllowedMentions: &discordgo.MessageAllowedMentions{},
		},
	})
}
