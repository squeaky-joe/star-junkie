// Package bot wires config, the Discord session, and feature registration together.
package bot

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/squeaky-joe/star-junkie/internal/commands"
	"github.com/squeaky-joe/star-junkie/internal/config"
	"github.com/squeaky-joe/star-junkie/internal/features/activity"
	"github.com/squeaky-joe/star-junkie/internal/features/applications"
	"github.com/squeaky-joe/star-junkie/internal/features/events"
	"github.com/squeaky-joe/star-junkie/internal/features/fun"
	"github.com/squeaky-joe/star-junkie/internal/features/hangar"
	"github.com/squeaky-joe/star-junkie/internal/features/moderation"
	"github.com/squeaky-joe/star-junkie/internal/features/music"
	"github.com/squeaky-joe/star-junkie/internal/features/news"
	"github.com/squeaky-joe/star-junkie/internal/features/onboarding"
	"github.com/squeaky-joe/star-junkie/internal/features/ops"
	"github.com/squeaky-joe/star-junkie/internal/features/setup"
	"github.com/squeaky-joe/star-junkie/internal/features/tempvoice"
	"github.com/squeaky-joe/star-junkie/internal/features/wiki"
)

// Run connects, registers commands, and blocks until ctx is cancelled.
func Run(ctx context.Context, cfg config.Config, db *sql.DB, log *slog.Logger) error {
	s, err := discordgo.New("Bot " + cfg.Token)
	if err != nil {
		return err
	}
	// Add intents per feature as they land (see README). GuildMembers is privileged.
	// GuildMembers and MessageContent are privileged: enable them in the developer portal.
	s.Identify.Intents = discordgo.IntentsGuilds | discordgo.IntentsGuildMembers |
		discordgo.IntentsGuildMessages | discordgo.IntentsMessageContent | discordgo.IntentsGuildBans |
		discordgo.IntentsGuildVoiceStates // music: find the caller's voice channel, forward the bot's own voice state
	s.State.MaxMessageCount = 1000 // per channel; lets delete/edit logs show the old text

	reg := commands.NewRegistry()
	deps := commands.Deps{DB: db, Log: log, ContentDir: cfg.ContentDir, ShipAPI: cfg.ShipAPI}
	setup.Register(reg, deps)
	setup.RegisterWelcome(reg, deps)
	onboarding.Register(reg, deps)
	applications.Register(reg, deps)
	events.Register(reg, deps)
	fun.Register(reg, deps)
	ops.Register(reg, deps)
	wiki.Register(ctx, reg, deps)
	hangar.Register(ctx, reg, s, deps, wiki.ShipNames)
	moderation.Register(reg, deps)
	moderation.AddHandlers(ctx, s, deps)
	onboarding.AddHandlers(ctx, s, deps)
	tempvoice.Register(ctx, reg, s, deps)
	activity.Register(ctx, reg, s, deps)
	news.Register(ctx, reg, s, deps)

	s.AddHandler(func(s *discordgo.Session, i *discordgo.InteractionCreate) {
		hctx, cancel := context.WithTimeout(ctx, 14*time.Minute) // interaction tokens last 15 min
		defer cancel()
		reg.Dispatch(hctx, s, i)
	})
	s.AddHandler(func(s *discordgo.Session, r *discordgo.Ready) {
		log.Info("connected", "user", r.User.Username, "guilds", len(r.Guilds))
	})

	if err := s.Open(); err != nil {
		return fmt.Errorf("open session: %w", err)
	}
	defer s.Close()

	music.Register(ctx, reg, s, deps, cfg) // after Open: needs the bot's user ID; before the command upload below

	// Empty GuildID = global commands (can take a while to propagate); set GUILD_ID in dev.
	if _, err := s.ApplicationCommandBulkOverwrite(s.State.User.ID, cfg.GuildID, reg.Defs()); err != nil {
		return fmt.Errorf("register commands: %w", err)
	}
	events.StartReminders(ctx, s, deps)
	log.Info("commands registered", "count", len(reg.Defs()), "guild", cfg.GuildID)

	<-ctx.Done()
	log.Info("shutting down")
	return nil
}
