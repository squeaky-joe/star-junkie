package setup

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/bwmarrin/discordgo"

	"github.com/squeaky-joe/star-junkie/internal/commands"
	"github.com/squeaky-joe/star-junkie/internal/db"
)

// postEmbed renders a layout post, turning "#{name}" placeholders into channel mentions.
func postEmbed(p Post, mention map[string]string) *discordgo.MessageEmbed {
	pairs := make([]string, 0, len(mention)*2)
	for name, m := range mention {
		pairs = append(pairs, "#{"+name+"}", m)
	}
	return &discordgo.MessageEmbed{Title: p.Title, Description: strings.NewReplacer(pairs...).Replace(p.Body), Color: embedColor}
}

// welcomePost finds the #welcome post in the layout.
func welcomePost() (Post, bool) {
	for _, cat := range Categories {
		for _, ch := range cat.Channels {
			if ch.Name == "welcome" && ch.Post != nil {
				return *ch.Post, true
			}
		}
	}
	return Post{}, false
}

const (
	welcomeChannelKey = "welcome.post.channel"
	welcomeMessageKey = "welcome.post.message"
)

// RegisterWelcome adds /welcome post: it posts the welcome message, or updates it in place if it is already there.
func RegisterWelcome(r *commands.Registry, d commands.Deps) {
	perm := int64(discordgo.PermissionManageGuild)
	r.Add(commands.Command{
		Def: &discordgo.ApplicationCommand{
			Name: "welcome", Description: "The welcome message", Contexts: commands.GuildOnly, DefaultMemberPermissions: &perm,
			Options: []*discordgo.ApplicationCommandOption{{
				Type: discordgo.ApplicationCommandOptionSubCommand, Name: "post",
				Description: "Post the welcome message, or update it in place if it's already posted (Manage Server)",
				Options: []*discordgo.ApplicationCommandOption{{
					Type: discordgo.ApplicationCommandOptionChannel, Name: "channel", Description: "Where to post it (default: #welcome)",
					ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildText, discordgo.ChannelTypeGuildNews},
				}},
			}},
		},
		Handle: func(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
			postWelcome(ctx, s, i, d)
		},
	})
}

func postWelcome(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate, d commands.Deps) {
	if i.Member == nil || i.Member.Permissions&(discordgo.PermissionManageGuild|discordgo.PermissionAdministrator) == 0 {
		_ = commands.Ephemeral(s, i, "You need Manage Server for that.")
		return
	}
	post, ok := welcomePost()
	if !ok {
		_ = commands.Ephemeral(s, i, "There's no welcome message in the layout.")
		return
	}
	oldCh, _ := db.GetConfig(ctx, d.DB, i.GuildID, welcomeChannelKey)
	oldMsg, _ := db.GetConfig(ctx, d.DB, i.GuildID, welcomeMessageKey)

	ch := ""
	if opts := i.ApplicationCommandData().Options[0].Options; len(opts) > 0 {
		if c := opts[0].ChannelValue(s); c != nil {
			ch = c.ID
		}
	}
	if ch == "" {
		ch = oldCh
	}
	if ch == "" {
		ch = commands.ChannelID(ctx, d, i.GuildID, "welcome")
	}
	if ch == "" {
		_ = commands.Ephemeral(s, i, "I don't know where #welcome is. Pick a channel: `/welcome post channel:#welcome`.")
		return
	}
	_ = commands.DeferEphemeral(s, i)

	// "#{rules}" etc. become real channel mentions; anything /setup didn't record stays as plain text.
	mention := map[string]string{}
	for _, name := range []string{"rules", "get-roles", "introductions", "welcome", "announcements"} {
		if id := commands.ChannelID(ctx, d, i.GuildID, name); id != "" {
			mention[name] = "<#" + id + ">"
		} else {
			mention[name] = "#" + name
		}
	}
	embeds := []*discordgo.MessageEmbed{postEmbed(post, mention)}

	// Reuse the message we posted before; failing that, adopt the one /setup made.
	msgID := ""
	if oldCh == ch {
		msgID = oldMsg
	} else if oldCh != "" && oldMsg != "" {
		_ = s.ChannelMessageDelete(oldCh, oldMsg) // moved channels: remove the old post
	}
	if msgID == "" {
		msgID = findOwnPost(s, ch, post.Title)
	}
	if msgID != "" {
		if _, err := s.ChannelMessageEditComplex(&discordgo.MessageEdit{Channel: ch, ID: msgID, Embeds: &embeds}); err != nil {
			if !isUnknownMessage(err) {
				d.Log.Warn("welcome edit", "err", err)
				reply(s, i, "Couldn't update the welcome message. Check I can see and post in <#"+ch+">.")
				return
			}
			msgID = "" // it was deleted: post a new one
		}
	}
	verb := "Updated"
	if msgID == "" {
		verb = "Posted"
		m, err := s.ChannelMessageSendComplex(ch, &discordgo.MessageSend{Embeds: embeds, AllowedMentions: &discordgo.MessageAllowedMentions{}})
		if err != nil {
			d.Log.Warn("welcome post", "err", err)
			reply(s, i, "Couldn't post there. Check I can View Channel, Send Messages and Embed Links in <#"+ch+">.")
			return
		}
		msgID = m.ID
	}
	_ = db.SetConfig(ctx, d.DB, i.GuildID, welcomeChannelKey, ch)
	_ = db.SetConfig(ctx, d.DB, i.GuildID, welcomeMessageKey, msgID)
	reply(s, i, fmt.Sprintf("%s the welcome message: https://discord.com/channels/%s/%s/%s", verb, i.GuildID, ch, msgID))
}

// findOwnPost looks through a channel's recent messages for the bot's own embed with this title.
func findOwnPost(s *discordgo.Session, channelID, title string) string {
	msgs, err := s.ChannelMessages(channelID, 50, "", "", "")
	if err != nil || s.State == nil || s.State.User == nil {
		return ""
	}
	for _, m := range msgs {
		if m.Author != nil && m.Author.ID == s.State.User.ID && len(m.Embeds) > 0 && m.Embeds[0].Title == title {
			return m.ID
		}
	}
	return ""
}

func isUnknownMessage(err error) bool {
	var re *discordgo.RESTError
	return errors.As(err, &re) && re.Message != nil && re.Message.Code == discordgo.ErrCodeUnknownMessage
}

func reply(s *discordgo.Session, i *discordgo.InteractionCreate, msg string) {
	_, _ = s.FollowupMessageCreate(i.Interaction, true, &discordgo.WebhookParams{Content: msg})
}
