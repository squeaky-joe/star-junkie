// Package music plays audio through a Lavalink node (/play, /skip, /pause, /stop, /queue).
// It is optional: with no LAVALINK_ADDRESS configured, Register does nothing.
package music

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/disgoorg/disgolink/v3/disgolink"
	"github.com/disgoorg/disgolink/v3/lavalink"
	"github.com/disgoorg/snowflake/v2"

	"github.com/squeaky-joe/star-junkie/internal/commands"
	"github.com/squeaky-joe/star-junkie/internal/config"
)

const maxQueue = 100 // per guild, so one person can't load a playlist forever

// queue is one guild's playback state. Only the tracks waiting; the playing one is on the Lavalink player.
type queue struct {
	mu   sync.Mutex
	next []lavalink.Track
}

type music struct {
	ctx  context.Context
	s    *discordgo.Session
	d    commands.Deps
	lc   disgolink.Client
	mu   sync.Mutex
	list map[snowflake.ID]*queue
}

// Register adds the music commands and starts connecting to Lavalink. Call after s.Open (needs the bot's user ID).
func Register(ctx context.Context, reg *commands.Registry, s *discordgo.Session, d commands.Deps, cfg config.Config) {
	if cfg.LavalinkAddress == "" {
		return
	}
	uid, err := snowflake.Parse(s.State.User.ID)
	if err != nil {
		d.Log.Error("music: bad bot user id", "err", err)
		return
	}
	m := &music{ctx: ctx, s: s, d: d, list: map[snowflake.ID]*queue{}}
	m.lc = disgolink.New(uid,
		disgolink.WithListenerFunc(m.onTrackEnd),
		disgolink.WithListenerFunc(m.onTrackException),
		disgolink.WithListenerFunc(m.onTrackStuck),
	)

	// Lavalink only needs to know about the bot's own voice state, and the server it should stream to.
	s.AddHandler(func(_ *discordgo.Session, v *discordgo.VoiceStateUpdate) {
		if v.UserID != s.State.User.ID {
			return
		}
		g, _ := snowflake.Parse(v.GuildID)
		var ch *snowflake.ID
		if v.ChannelID != "" {
			c, _ := snowflake.Parse(v.ChannelID)
			ch = &c
		}
		m.lc.OnVoiceStateUpdate(ctx, g, ch, v.SessionID)
	})
	s.AddHandler(func(_ *discordgo.Session, v *discordgo.VoiceServerUpdate) {
		g, _ := snowflake.Parse(v.GuildID)
		m.lc.OnVoiceServerUpdate(ctx, g, v.Token, v.Endpoint)
	})

	// Connect in the background so the bot still starts if Lavalink is booting. Once connected the node auto-reconnects.
	go func() {
		for ctx.Err() == nil {
			_, err := m.lc.AddNode(ctx, disgolink.NodeConfig{
				Name: "main", Address: cfg.LavalinkAddress, Password: cfg.LavalinkPassword, Secure: cfg.LavalinkSecure,
			})
			if err == nil {
				d.Log.Info("lavalink connected", "address", cfg.LavalinkAddress)
				return
			}
			d.Log.Warn("lavalink not reachable, retrying", "address", cfg.LavalinkAddress, "err", err)
			select {
			case <-ctx.Done():
			case <-time.After(10 * time.Second):
			}
		}
	}()

	reg.Add(commands.Command{Def: &discordgo.ApplicationCommand{
		Name: "play", Description: "Play a song or add it to the queue",
		Options: []*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionString, Name: "query", Description: "Song name or a link (YouTube, SoundCloud, Bandcamp...)", Required: true},
		},
	}, Handle: m.play})
	reg.Add(commands.Command{Def: &discordgo.ApplicationCommand{Name: "skip", Description: "Skip the current song"}, Handle: m.skip})
	reg.Add(commands.Command{Def: &discordgo.ApplicationCommand{Name: "pause", Description: "Pause or resume the music"}, Handle: m.pause})
	reg.Add(commands.Command{Def: &discordgo.ApplicationCommand{Name: "stop", Description: "Stop the music, clear the queue and leave voice"}, Handle: m.stop})
	reg.Add(commands.Command{Def: &discordgo.ApplicationCommand{Name: "queue", Description: "Show what's playing and what's next"}, Handle: m.show})
}

func (m *music) queue(g snowflake.ID) *queue {
	m.mu.Lock()
	defer m.mu.Unlock()
	q := m.list[g]
	if q == nil {
		q = &queue{}
		m.list[g] = q
	}
	return q
}

// userChannel is the voice channel the invoking member is in, or "".
func (m *music) userChannel(i *discordgo.InteractionCreate) string {
	if i.Member == nil {
		return ""
	}
	vs, err := m.s.State.VoiceState(i.GuildID, i.Member.User.ID)
	if err != nil || vs == nil {
		return ""
	}
	return vs.ChannelID
}

// control is the shared preamble for /skip /pause /stop: the member must be in the same channel as the bot.
// Returns the player, or nil after replying.
func (m *music) control(s *discordgo.Session, i *discordgo.InteractionCreate) disgolink.Player {
	g, _ := snowflake.Parse(i.GuildID)
	p := m.lc.ExistingPlayer(g)
	if p == nil || p.ChannelID() == nil {
		_ = commands.Ephemeral(s, i, "Nothing is playing right now.")
		return nil
	}
	if p.ChannelID().String() != m.userChannel(i) {
		_ = commands.Ephemeral(s, i, "Join the voice channel I'm in first.")
		return nil
	}
	return p
}

func (m *music) play(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
	vc := m.userChannel(i)
	if vc == "" {
		_ = commands.Ephemeral(s, i, "Join a voice channel first, then try again.")
		return
	}
	g, _ := snowflake.Parse(i.GuildID)
	if p := m.lc.ExistingPlayer(g); p != nil && p.ChannelID() != nil && p.ChannelID().String() != vc {
		_ = commands.Ephemeral(s, i, "I'm already playing in another voice channel.")
		return
	}
	node := m.lc.BestNode()
	if node == nil {
		_ = commands.Ephemeral(s, i, "The music server isn't connected right now. Try again in a minute.")
		return
	}
	if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredChannelMessageWithSource}); err != nil {
		return
	}
	reply := func(msg string) {
		_, _ = s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &msg, AllowedMentions: &discordgo.MessageAllowedMentions{}})
	}

	query := strings.TrimSpace(i.ApplicationCommandData().Options[0].StringValue())
	if !strings.HasPrefix(query, "http://") && !strings.HasPrefix(query, "https://") {
		query = lavalink.SearchTypeYouTube.Apply(query)
	}

	var tracks []lavalink.Track
	summary := ""
	node.LoadTracksHandler(ctx, query, disgolink.NewResultHandler(
		func(t lavalink.Track) { tracks = []lavalink.Track{t}; summary = "**" + t.Info.Title + "**" },
		func(p lavalink.Playlist) {
			tracks = p.Tracks
			summary = fmt.Sprintf("**%d tracks** from **%s**", len(p.Tracks), p.Info.Name)
		},
		func(r []lavalink.Track) {
			if len(r) > 0 { // a search: take the top hit
				tracks = r[:1]
				summary = "**" + r[0].Info.Title + "**"
			}
		},
		func() {},
		func(err error) { m.d.Log.Warn("lavalink load failed", "query", query, "err", err) },
	))
	if len(tracks) == 0 {
		reply("Couldn't find anything for that.")
		return
	}

	q := m.queue(g)
	q.mu.Lock()
	if room := maxQueue - len(q.next); len(tracks) > room {
		tracks = tracks[:max(room, 0)]
	}
	q.next = append(q.next, tracks...)
	q.mu.Unlock()
	if len(tracks) == 0 {
		reply("The queue is full.")
		return
	}

	p := m.lc.Player(g)
	if p.Track() == nil {
		if err := s.ChannelVoiceJoinManual(i.GuildID, vc, false, true); err != nil { // deafened: saves bandwidth, nobody needs the bot's ears
			reply("Couldn't join your voice channel: " + err.Error())
			return
		}
		m.advance(ctx, p)
		reply("▶️ Now playing " + summary)
		return
	}
	reply("➕ Queued " + summary)
}

// advance starts the next queued track, or leaves voice if there's none.
func (m *music) advance(ctx context.Context, p disgolink.Player) {
	q := m.queue(p.GuildID())
	q.mu.Lock()
	var t lavalink.Track
	ok := len(q.next) > 0
	if ok {
		t, q.next = q.next[0], q.next[1:]
	}
	q.mu.Unlock()

	if !ok {
		_ = m.s.ChannelVoiceJoinManual(p.GuildID().String(), "", false, false)
		_ = p.Destroy(ctx)
		return
	}
	if err := p.Update(ctx, lavalink.WithTrack(t)); err != nil {
		m.d.Log.Warn("lavalink play", "err", err)
	}
}

func (m *music) onTrackEnd(p disgolink.Player, e lavalink.TrackEndEvent) {
	if e.Reason.MayStartNext() {
		m.advance(m.ctx, p)
	}
}

func (m *music) onTrackException(p disgolink.Player, e lavalink.TrackExceptionEvent) {
	m.d.Log.Warn("lavalink track exception", "track", e.Track.Info.Title, "err", e.Exception.Message)
	// A failed track also sends TrackEnd(loadFailed), which MayStartNext, so the queue moves on by itself.
}

func (m *music) onTrackStuck(p disgolink.Player, e lavalink.TrackStuckEvent) {
	m.d.Log.Warn("lavalink track stuck", "track", e.Track.Info.Title)
	m.advance(m.ctx, p)
}

func (m *music) skip(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
	p := m.control(s, i)
	if p == nil {
		return
	}
	// Replacing the track fires TrackEnd(replaced), which doesn't auto-advance, so no double skip.
	_ = commands.Ephemeral(s, i, "⏭️ Skipped.")
	m.advance(ctx, p)
}

func (m *music) pause(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
	p := m.control(s, i)
	if p == nil {
		return
	}
	pause := !p.Paused()
	if err := p.Update(ctx, lavalink.WithPaused(pause)); err != nil {
		_ = commands.Ephemeral(s, i, "Couldn't do that: "+err.Error())
		return
	}
	if pause {
		_ = commands.Public(s, i, "⏸️ Paused.")
	} else {
		_ = commands.Public(s, i, "▶️ Resumed.")
	}
}

func (m *music) stop(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
	p := m.control(s, i)
	if p == nil {
		return
	}
	q := m.queue(p.GuildID())
	q.mu.Lock()
	q.next = nil
	q.mu.Unlock()
	m.advance(ctx, p) // empty queue: leaves voice and destroys the player
	_ = commands.Public(s, i, "⏹️ Stopped and cleared the queue.")
}

func (m *music) show(_ context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
	g, _ := snowflake.Parse(i.GuildID)
	p := m.lc.ExistingPlayer(g)
	if p == nil || p.Track() == nil {
		_ = commands.Ephemeral(s, i, "Nothing is playing right now.")
		return
	}
	var b strings.Builder
	t := p.Track()
	fmt.Fprintf(&b, "**Now playing:** %s (%s)\n", t.Info.Title, t.Info.Length)
	q := m.queue(g)
	q.mu.Lock()
	for n, t := range q.next {
		if n == 10 {
			fmt.Fprintf(&b, "…and %d more", len(q.next)-10)
			break
		}
		fmt.Fprintf(&b, "%d. %s\n", n+1, t.Info.Title)
	}
	q.mu.Unlock()
	_ = commands.Ephemeral(s, i, b.String())
}
