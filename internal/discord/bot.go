package discord

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo"
	dbot "github.com/disgoorg/disgo/bot"
	dc "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Lil-Strudel/streusel-bot/internal/agent"
	"github.com/Lil-Strudel/streusel-bot/internal/authz"
	"github.com/Lil-Strudel/streusel-bot/internal/books"
	"github.com/Lil-Strudel/streusel-bot/internal/budget"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/httpx"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/seerr"
	"github.com/Lil-Strudel/streusel-bot/internal/media"
	"github.com/Lil-Strudel/streusel-bot/internal/store"
	"github.com/Lil-Strudel/streusel-bot/internal/telemetry"
	"github.com/Lil-Strudel/streusel-bot/internal/tools"
)

type snowflakeID = snowflake.ID

func mustID(s string) snowflake.ID {
	id, _ := snowflake.Parse(s)
	return id
}

// SeerrUsers is what linking needs from Seerr.
type SeerrUsers interface {
	Users(ctx context.Context) ([]seerr.User, error)
	DiscordID(ctx context.Context, userID int) (string, error)
}

type Config struct {
	Token             string
	GuildID           string
	RequestsChannelID string
	AdminID           string
}

type Bot struct {
	Config   Config
	Registry *tools.Registry
	Agent    *agent.Agent
	Resolver *authz.Resolver
	Store    store.Store
	Budget   *budget.Budget
	Confirm  *authz.Confirmations
	Deps     tools.Deps
	Books    *books.Service
	Media    *media.Service
	Seerr    SeerrUsers
	Tracker  *Tracker
	Log      *slog.Logger
	// Unsatisfied counts the private torrents not yet seeded long enough, for the admin's
	// offer of private-tracker releases. Nil leaves the count out.
	Unsatisfied func(ctx context.Context) (int, error)

	client   *dbot.Client
	choices  choiceStore
	turns    turnLocks
	ownRoles roleCache
	// libraryRun lets one /admin library-fix run at a time.
	libraryRun sync.Mutex
	up         bool
	upMu       sync.Mutex
}

// Open connects to Discord, registers the slash commands in the server and starts handling
// events. Only outbound connections are used: the gateway is a websocket the bot opens.
func (b *Bot) Open(ctx context.Context) error {
	r := handler.New()
	r.Use(b.recoverer)
	r.SlashCommand("/request", b.onRequest)
	r.Autocomplete("/request", b.onRequestAutocomplete)
	r.SlashCommand("/status", b.onStatus)
	r.SlashCommand("/link", b.onLink)
	r.SlashCommand("/forget", b.onForget)
	r.SlashCommand("/budget", b.onBudget)
	r.SlashCommand("/admin/link", b.onAdminLink)
	r.SlashCommand("/admin/library-fix", b.onAdminLibraryFix)
	r.ButtonComponent("/libfix/{token}", b.onLibraryFixApply)
	r.ButtonComponent("/libfix-dismiss", b.onLibraryFixDismiss)
	r.ButtonComponent("/pick/{key}/{n}", b.onPick)
	r.SelectMenuComponent("/sel/{key}", b.onSelect)
	r.ButtonComponent("/confirm/{token}", b.onConfirm)
	r.ButtonComponent("/dismiss", b.onDismiss)
	r.ButtonComponent("/release/{request}/{index}", b.onRelease)
	r.ButtonComponent("/decline/{request}", b.onDecline)
	r.ButtonComponent("/status/{request}", b.onRequestStatus)
	r.ButtonComponent("/cancel/{request}", b.onCancel)
	r.ButtonComponent("/askadmin/{key}", b.onAskAdmin)

	client, err := disgo.New(b.Config.Token,
		dbot.WithGatewayConfigOpts(gateway.WithIntents(
			gateway.IntentGuilds, gateway.IntentGuildMessages, gateway.IntentDirectMessages, gateway.IntentMessageContent)),
		dbot.WithEventListeners(r),
		dbot.WithEventListenerFunc(b.onMessage),
		dbot.WithEventListenerFunc(func(*events.Ready) { b.setUp(true); telemetry.GatewayUp.Set(1) }),
		dbot.WithEventListenerFunc(func(*events.Resumed) { b.setUp(true); telemetry.GatewayUp.Set(1) }),
	)
	if err != nil {
		return err
	}
	b.client = client
	b.Tracker.Poster = restPoster{client}
	b.Resolver.Members = members{client}
	if _, err := client.Rest.SetGuildCommands(client.ApplicationID, mustID(b.Config.GuildID), commands); err != nil {
		return fmt.Errorf("register commands: %w", err)
	}
	return client.OpenGateway(ctx)
}

func (b *Bot) Close(ctx context.Context) {
	if b.client != nil {
		b.client.Close(ctx)
	}
}

func (b *Bot) setUp(v bool) {
	b.upMu.Lock()
	b.up = v
	b.upMu.Unlock()
}

// Ready reports a live gateway connection, for /readyz.
func (b *Bot) Ready() bool {
	b.upMu.Lock()
	defer b.upMu.Unlock()
	return b.up && b.client != nil
}

var kindChoices = []dc.ApplicationCommandOptionChoiceString{
	{Name: "TV show", Value: "tv"}, {Name: "Movie", Value: "movie"},
	{Name: "Ebook", Value: "ebook"}, {Name: "Audiobook", Value: "audiobook"},
}

var commands = []dc.ApplicationCommandCreate{
	dc.SlashCommandCreate{
		Name: "request", Description: "Request a TV show, movie, ebook or audiobook",
		Options: []dc.ApplicationCommandOption{
			dc.ApplicationCommandOptionString{Name: "kind", Description: "What it is", Required: true, Choices: kindChoices},
			dc.ApplicationCommandOptionString{Name: "title", Description: "Start typing a title", Required: true, Autocomplete: true},
			dc.ApplicationCommandOptionString{Name: "seasons", Description: "TV only", Choices: []dc.ApplicationCommandOptionChoiceString{
				{Name: "First season", Value: "first"}, {Name: "Latest season", Value: "latest"}, {Name: "All seasons", Value: "all"}}},
		},
	},
	dc.SlashCommandCreate{
		Name: "status", Description: "Where is my request?",
		Options: []dc.ApplicationCommandOption{
			dc.ApplicationCommandOptionString{Name: "title", Description: "A title; leave empty for all of yours"},
		},
	},
	dc.SlashCommandCreate{Name: "link", Description: "Link your Discord account to your Seerr account"},
	dc.SlashCommandCreate{Name: "forget", Description: "Delete your chat history with Streusel"},
	dc.SlashCommandCreate{Name: "budget", Description: "How much you can still ask today"},
	dc.SlashCommandCreate{
		Name: "admin", Description: "Admin tools",
		Options: []dc.ApplicationCommandOption{
			dc.ApplicationCommandOptionSubCommand{Name: "link", Description: "Link a member to a Seerr user", Options: []dc.ApplicationCommandOption{
				dc.ApplicationCommandOptionUser{Name: "member", Description: "Discord member", Required: true},
				dc.ApplicationCommandOptionInt{Name: "seerr_user", Description: "Seerr user id", Required: true},
			}},
			dc.ApplicationCommandOptionSubCommand{Name: "library-fix", Description: "Check every ebook's metadata and cover; nothing changes until you press Apply"},
		},
	},
}

func (b *Bot) recoverer(next handler.Handler) handler.Handler {
	return func(e *handler.InteractionEvent) (err error) {
		defer func() {
			if p := recover(); p != nil {
				b.Log.Error("interaction panicked", "panic", p)
				err = fmt.Errorf("panic: %v", p)
			}
		}()
		return next(e)
	}
}

// caller resolves who is behind an interaction and whether it came from one of Streusel's
// chat threads. Server interactions carry the member's roles; DMs fall back to fetching them.
func (b *Bot) caller(ctx context.Context, user dc.User, member *dc.ResolvedMember, channelID string) (authz.Caller, error) {
	var roles []string
	if member != nil {
		roles = []string{}
		for _, r := range member.RoleIDs {
			roles = append(roles, r.String())
		}
	}
	tier, err := b.Resolver.Resolve(ctx, user.ID.String(), roles)
	if err != nil {
		tier = authz.None
	}
	c := authz.Caller{DiscordID: user.ID.String(), Name: user.EffectiveName(), Tier: tier}
	if u, err := b.Store.GetUser(ctx, c.DiscordID); err == nil {
		c.SeerrUserID = u.SeerrUserID
	}
	if channelID != "" {
		if t, err := b.Store.ChatThread(ctx, channelID); err == nil {
			c.ThreadID, c.ThreadParentID = t.ThreadID, t.ChannelID
		}
	}
	return c, nil
}

func channelOf(ch dc.InteractionChannel) string {
	if ch.MessageChannel == nil {
		return ""
	}
	return ch.ID().String()
}

func ephemeralText(s string) dc.MessageCreate {
	return dc.MessageCreate{Content: s, Flags: dc.MessageFlagEphemeral, AllowedMentions: &dc.AllowedMentions{}}
}

const noAccess = "You don't have a Streusel role in this server yet. Ask the admin to give you one."

// run calls a tool directly, with no model, and answers with its view.
func (b *Bot) run(ctx context.Context, c authz.Caller, name string, args json.RawMessage, ephemeral bool) dc.MessageCreate {
	msg, _ := b.runTool(ctx, c, name, args, ephemeral)
	return msg
}

// runTool is run that also returns what the model would have read, for thread events.
func (b *Bot) runTool(ctx context.Context, c authz.Caller, name string, args json.RawMessage, ephemeral bool) (dc.MessageCreate, string) {
	if err := b.Budget.AllowCommand(c); err != nil {
		return ephemeralText(err.Error()), err.Error()
	}
	ctx, span := telemetry.Tracer.Start(ctx, "discord.interaction")
	defer span.End()
	res, err := b.Registry.Run(ctx, name, tools.Call{Caller: c, Args: args, Frontend: tools.FromDirect, TraceID: telemetry.TraceID(ctx)})
	if err != nil && !errors.Is(err, authz.ErrDenied) {
		var ue *tools.UserError
		var ve *tools.ValidationError
		if !errors.As(err, &ue) && !errors.As(err, &ve) {
			b.Log.Error("tool failed", "tool", name, "err", err, "trace_id", telemetry.TraceID(ctx))
		}
	}
	if err != nil {
		msg := ephemeralText(tools.Explain(err))
		if errors.Is(err, authz.ErrDenied) && c.Tier != authz.None {
			key := b.choices.put([]tools.Option{{Label: "ask", Tool: name, Args: args}}, c.DiscordID)
			msg.Components = []dc.LayoutComponent{dc.NewActionRow(dc.NewSecondaryButton("Ask admin", "/askadmin/"+key))}
		}
		return msg, tools.Explain(err)
	}
	text, views := directReply(res)
	return b.viewMessage(c, text, views, ephemeral), res.Text
}

// directReply picks what a slash command or button shows: res.Text is written for the model
// (ids, <untrusted> markers), so people only see it when there is no view.
func directReply(res tools.Result) (string, []any) {
	if res.View != nil {
		return "", []any{res.View}
	}
	return res.Text, nil
}

// viewMessage renders a reply: optional text, then each view.
func (b *Bot) viewMessage(c authz.Caller, text string, views []any, ephemeral bool) dc.MessageCreate {
	var comps []dc.LayoutComponent
	if text != "" {
		comps = append(comps, dc.NewTextDisplay(text))
	}
	now := time.Now()
	for _, v := range views {
		switch v := v.(type) {
		case tools.Choice:
			comps = append(comps, ChoiceComponents(v, b.choices.put(v.Options, c.DiscordID))...)
		case tools.Series:
			comps = append(comps, SeriesComponents(v, b.choices.put([]tools.Option{v.GetAll}, c.DiscordID))...)
		case tools.Confirm:
			comps = append(comps, ConfirmComponents(v)...)
		case tools.Started:
			for i := range v.Requests {
				if r, err := b.Store.GetRequest(context.Background(), v.Requests[i].ID); err == nil {
					v.Requests[i] = r
				}
			}
			comps = append(comps, dc.NewTextDisplay(StartedText(v, c.ThreadID)))
		case tools.Status:
			if s := StatusText(v.Lines, now); s != "" {
				comps = append(comps, dc.NewTextDisplay(s))
			}
		}
	}
	if len(comps) == 0 {
		comps = append(comps, dc.NewTextDisplay("Done."))
	}
	if len(comps) > 10 {
		comps = comps[:10]
	}
	flags := dc.MessageFlagIsComponentsV2
	if ephemeral {
		flags = flags.Add(dc.MessageFlagEphemeral)
	}
	return dc.MessageCreate{Flags: flags, Components: comps, AllowedMentions: &dc.AllowedMentions{}}
}

func (b *Bot) onRequest(data dc.SlashCommandInteractionData, e *handler.CommandEvent) error {
	ctx := e.Ctx
	c, _ := b.caller(ctx, e.User(), e.Member(), channelOf(e.Channel()))
	if c.Tier == authz.None {
		return e.CreateMessage(ephemeralText(noAccess))
	}
	if err := e.DeferCreateMessage(false); err != nil {
		return err
	}
	kind, title := data.String("kind"), strings.TrimSpace(data.String("title"))
	seasons := data.String("seasons")
	if seasons == "" {
		seasons = "first"
	}
	var name string
	var a json.RawMessage
	switch prefix, id, ok := strings.Cut(title, ":"); {
	case ok && prefix == "tmdb" && (kind == "tv" || kind == "movie"):
		n, _ := strconv.Atoi(id)
		name, a = "request_media", mustJSON(map[string]any{"tmdb_id": n, "kind": kind, "seasons": seasons})
	case ok && prefix == "book" && (kind == "ebook" || kind == "audiobook"):
		name, a = "get_book", mustJSON(map[string]any{"book_ids": []string{id}, "format": kind})
	case kind == "tv" || kind == "movie":
		name, a = "find_media", mustJSON(map[string]any{"query": title, "kind": kind})
	default:
		name, a = "find_book", mustJSON(map[string]any{"title": title, "format": kind, "scope": "book"})
	}
	msg := b.run(ctx, c, name, a, false)
	_, err := e.UpdateInteractionResponse(updateFrom(msg))
	return err
}

func updateFrom(m dc.MessageCreate) dc.MessageUpdate {
	flags := m.Flags
	u := dc.MessageUpdate{Components: &m.Components, Flags: &flags, AllowedMentions: m.AllowedMentions}
	if m.Content != "" {
		u.Content = &m.Content
	}
	return u
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// onRequestAutocomplete suggests titles as the user types. Choosing one sends a typed id, so
// the request needs no second search.
func (b *Bot) onRequestAutocomplete(e *handler.AutocompleteEvent) error {
	ctx, cancel := context.WithTimeout(e.Ctx, 2500*time.Millisecond)
	defer cancel()
	kind := e.Data.String("kind")
	q := strings.TrimSpace(e.Data.String("title"))
	if len(q) < 2 {
		return e.AutocompleteResult(nil)
	}
	c, _ := b.caller(ctx, e.User(), e.Member(), channelOf(e.Channel()))
	if c.Tier == authz.None {
		return e.AutocompleteResult(nil)
	}
	var choices []dc.AutocompleteChoice
	switch kind {
	case "tv", "movie":
		found, err := b.Media.Search(ctx, q, kind, "")
		if err != nil {
			return e.AutocompleteResult(nil)
		}
		for _, m := range found {
			name := m.Title
			if m.Year != "" {
				name += " (" + m.Year + ")"
			}
			if m.Library != "" {
				name += " · " + m.Library
			}
			choices = append(choices, dc.AutocompleteChoiceString{Name: truncate(name, 100), Value: fmt.Sprintf("tmdb:%d", m.TmdbID)})
		}
	case "ebook", "audiobook":
		res, err := b.Books.Find(ctx, books.FindArgs{Title: q, Format: books.ContentType(kind)})
		if err != nil {
			return e.AutocompleteResult(nil)
		}
		list := res.Options
		if res.Kind == "found" {
			list = []books.SearchBook{res.Book}
		}
		for _, bk := range list {
			choices = append(choices, dc.AutocompleteChoiceString{Name: truncate(bk.Title+" — "+bk.Author(), 100), Value: "book:" + bk.ID})
		}
	}
	if len(choices) > 25 {
		choices = choices[:25]
	}
	return e.AutocompleteResult(choices)
}

func (b *Bot) onStatus(data dc.SlashCommandInteractionData, e *handler.CommandEvent) error {
	c, _ := b.caller(e.Ctx, e.User(), e.Member(), channelOf(e.Channel()))
	if c.Tier == authz.None {
		return e.CreateMessage(ephemeralText(noAccess))
	}
	title := strings.TrimSpace(data.String("title"))
	// A list of your own requests is personal, so it is only shown to you.
	ephemeral := title == ""
	if err := e.DeferCreateMessage(ephemeral); err != nil {
		return err
	}
	a := map[string]any{}
	if title != "" {
		a["title"] = title
	}
	msg := b.run(e.Ctx, c, "media_status", mustJSON(a), ephemeral)
	_, err := e.UpdateInteractionResponse(updateFrom(msg))
	return err
}

// onLink links the caller to the Seerr user whose own notification settings name this
// Discord account. Setting that needs a Seerr login and running /link needs the Discord
// account, so both sides are proven without anyone typing a password here.
func (b *Bot) onLink(_ dc.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	ctx := e.Ctx
	me := e.User().ID.String()
	users, err := b.Seerr.Users(ctx)
	if err != nil {
		b.Log.Error("link: list seerr users", "err", err)
		_, err = e.UpdateInteractionResponse(updateFrom(ephemeralText("I couldn't reach Seerr; try again later.")))
		return err
	}
	var matches []seerr.User
	var forbidden error
	for _, u := range users {
		id, err := b.Seerr.DiscordID(ctx, u.ID)
		if httpx.IsStatus(err, http.StatusForbidden) {
			forbidden = err
		}
		if err == nil && id == me {
			matches = append(matches, u)
		}
	}
	if len(matches) == 0 && forbidden != nil {
		b.Log.Error("link: streusel's Seerr user cannot read other users' settings; give it Manage Users", "err", forbidden)
		_, err = e.UpdateInteractionResponse(updateFrom(ephemeralText("I'm not allowed to read Seerr's user settings yet, so I can't find your account. The admin needs to give Streusel's Seerr user the Manage Users permission.")))
		return err
	}
	text := "No Seerr account names your Discord ID yet. In Seerr, open your profile → Settings → Notifications → Discord, paste your Discord user ID (" + me + "), save, then run /link again."
	switch len(matches) {
	case 1:
		u := matches[0]
		err := b.Store.LinkUser(ctx, store.User{DiscordID: me, DisplayName: e.User().EffectiveName(), SeerrUserID: u.ID, JellyfinUserID: u.JellyfinUserID, LinkedBy: "self"})
		if err != nil {
			return err
		}
		b.Store.Audit(ctx, store.AuditEntry{Actor: me, Action: "link", Target: fmt.Sprintf("seerr:%d", u.ID), Result: "self"})
		text = fmt.Sprintf("Linked to Seerr user **%s**. Your requests now go through Seerr as you.", escape(u.DisplayName))
	case 0:
	default:
		text = "More than one Seerr account names your Discord ID. Ask the admin to link you with /admin link."
	}
	_, err = e.UpdateInteractionResponse(updateFrom(ephemeralText(text)))
	return err
}

func (b *Bot) onAdminLink(data dc.SlashCommandInteractionData, e *handler.CommandEvent) error {
	c, _ := b.caller(e.Ctx, e.User(), e.Member(), channelOf(e.Channel()))
	if c.Tier != authz.Admin {
		return e.CreateMessage(ephemeralText("Only the admin can do that."))
	}
	member := data.User("member")
	seerrID := data.Int("seerr_user")
	if err := b.Store.LinkUser(e.Ctx, store.User{DiscordID: member.ID.String(), DisplayName: member.EffectiveName(), SeerrUserID: seerrID, LinkedBy: c.DiscordID}); err != nil {
		return err
	}
	b.Store.Audit(e.Ctx, store.AuditEntry{Actor: c.DiscordID, Action: "link", Target: fmt.Sprintf("%s→seerr:%d", member.ID, seerrID), Result: "admin"})
	return e.CreateMessage(ephemeralText(fmt.Sprintf("Linked %s to Seerr user %d.", member.Mention(), seerrID)))
}

func (b *Bot) onForget(_ dc.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if err := b.Store.ForgetUser(e.Ctx, e.User().ID.String()); err != nil {
		return err
	}
	return e.CreateMessage(ephemeralText("Deleted your chat history with me, including the conversations in threads you started. Your requests and their cards stay."))
}

func (b *Bot) onBudget(_ dc.SlashCommandInteractionData, e *handler.CommandEvent) error {
	c, _ := b.caller(e.Ctx, e.User(), e.Member(), channelOf(e.Channel()))
	l := b.Budget.Limits(c.Tier)
	u, err := b.Store.GetUsage(e.Ctx, c.DiscordID, time.Now())
	if err != nil {
		return err
	}
	text := fmt.Sprintf("Today you've sent %d messages to me", u.Turns)
	if l.DailyTurns > 0 {
		text += fmt.Sprintf(" of %d", l.DailyTurns)
	}
	if l.DailyCostMicros > 0 {
		text += fmt.Sprintf(" and used %.0f%% of your chat budget", 100*float64(u.CostMicros)/float64(l.DailyCostMicros))
	}
	text += fmt.Sprintf(". Book downloads: %d", u.BookJobs)
	if l.BookJobsPerDay > 0 {
		text += fmt.Sprintf(" of %d", l.BookJobsPerDay)
	}
	return e.CreateMessage(ephemeralText(text + ". Slash commands and buttons don't count against the chat budget."))
}

func (b *Bot) onPick(_ dc.ButtonInteractionData, e *handler.ComponentEvent) error {
	n, _ := strconv.Atoi(e.Vars["n"])
	return b.pick(e, e.Vars["key"], n)
}

func (b *Bot) onSelect(data dc.SelectMenuInteractionData, e *handler.ComponentEvent) error {
	sel, ok := data.(dc.StringSelectMenuInteractionData)
	if !ok || len(sel.Values) == 0 {
		return e.DeferUpdateMessage()
	}
	n, _ := strconv.Atoi(sel.Values[0])
	return b.pick(e, e.Vars["key"], n)
}

// pick runs the tool behind a card's button. Only the person the card was made for can
// press it, so nobody picks on someone else's behalf.
func (b *Bot) pick(e *handler.ComponentEvent, key string, n int) error {
	opts, owner, ok := b.choices.get(key)
	if !ok || n < 0 || n >= len(opts) {
		return e.CreateMessage(ephemeralText("Those choices have expired; ask again."))
	}
	if owner != e.User().ID.String() {
		return e.CreateMessage(ephemeralText("That choice belongs to someone else. Ask for it yourself."))
	}
	c, _ := b.caller(e.Ctx, e.User(), e.Member(), channelOf(e.Channel()))
	if err := e.DeferUpdateMessage(); err != nil {
		return err
	}
	o := opts[n]
	msg, result := b.runTool(e.Ctx, c, o.Tool, o.Args, false)
	if c.ThreadID != "" {
		event := fmt.Sprintf("%s pressed %s on a card. Result: %s", c.Name, tools.Untrusted(o.Label), result)
		if err := b.Store.AddThreadEvent(e.Ctx, c.ThreadID, event); err != nil {
			b.Log.Error("record thread event", "err", err)
		}
	}
	_, err := e.UpdateInteractionResponse(updateFrom(msg))
	return err
}

func (b *Bot) onConfirm(_ dc.ButtonInteractionData, e *handler.ComponentEvent) error {
	pending, err := b.Confirm.Redeem(e.Ctx, e.Vars["token"], e.User().ID.String())
	if err != nil {
		return e.CreateMessage(ephemeralText("That confirmation isn't valid for you, or it has expired."))
	}
	if err := e.DeferUpdateMessage(); err != nil {
		return err
	}
	result, err := tools.ExecuteAction(e.Ctx, b.Deps, pending)
	if err != nil {
		result = tools.Explain(err)
		var mue *media.UserError
		if errors.As(err, &mue) {
			result = mue.Msg
		} else {
			b.Log.Error("admin action failed", "action", pending.Action, "err", err)
		}
	}
	comps := []dc.LayoutComponent{dc.NewTextDisplay("**" + escape(pending.Action) + ":** " + escape(result))}
	flags := dc.MessageFlagIsComponentsV2
	_, err = e.UpdateInteractionResponse(dc.MessageUpdate{Components: &comps, Flags: &flags})
	return err
}

func (b *Bot) onDismiss(_ dc.ButtonInteractionData, e *handler.ComponentEvent) error {
	comps := []dc.LayoutComponent{dc.NewTextDisplay("-# Dismissed.")}
	return e.UpdateMessage(dc.MessageUpdate{Components: &comps})
}

func (b *Bot) onRelease(_ dc.ButtonInteractionData, e *handler.ComponentEvent) error {
	c, _ := b.caller(e.Ctx, e.User(), e.Member(), channelOf(e.Channel()))
	idx, _ := strconv.Atoi(e.Vars["index"])
	if err := b.Books.PickRelease(e.Ctx, c, e.Vars["request"], idx); err != nil {
		return e.CreateMessage(ephemeralText(tools.Explain(err)))
	}
	return e.CreateMessage(ephemeralText("Trying that release; the card will update."))
}

func (b *Bot) onDecline(_ dc.ButtonInteractionData, e *handler.ComponentEvent) error {
	c, _ := b.caller(e.Ctx, e.User(), e.Member(), channelOf(e.Channel()))
	if err := b.Books.DeclinePrivate(e.Ctx, c, e.Vars["request"]); err != nil {
		return e.CreateMessage(ephemeralText(tools.Explain(err)))
	}
	return e.CreateMessage(ephemeralText("Declined; the request goes on without them."))
}

func (b *Bot) onRequestStatus(_ dc.ButtonInteractionData, e *handler.ComponentEvent) error {
	c, _ := b.caller(e.Ctx, e.User(), e.Member(), channelOf(e.Channel()))
	if c.Tier == authz.None {
		return e.CreateMessage(ephemeralText(noAccess))
	}
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	if r, err := b.Store.GetRequest(e.Ctx, e.Vars["request"]); err == nil && !r.Kind.IsBook() {
		b.Media.Refresh(e.Ctx, r.ID)
	}
	msg := b.run(e.Ctx, c, "media_status", mustJSON(map[string]string{"request_id": e.Vars["request"]}), true)
	_, err := e.UpdateInteractionResponse(updateFrom(msg))
	return err
}

func (b *Bot) onCancel(_ dc.ButtonInteractionData, e *handler.ComponentEvent) error {
	c, _ := b.caller(e.Ctx, e.User(), e.Member(), channelOf(e.Channel()))
	msg := b.run(e.Ctx, c, "admin_action", mustJSON(map[string]string{"action": "cancel", "request_id": e.Vars["request"]}), true)
	return e.CreateMessage(msg)
}

// onAskAdmin passes a refused request to the admin, who decides for themselves. It grants
// nothing on its own.
func (b *Bot) onAskAdmin(_ dc.ButtonInteractionData, e *handler.ComponentEvent) error {
	opts, owner, ok := b.choices.get(e.Vars["key"])
	if !ok || owner != e.User().ID.String() {
		return e.CreateMessage(ephemeralText("That has expired; ask again."))
	}
	b.AlertAdmin(e.Ctx, fmt.Sprintf("%s asked for something above their access: `%s` %s", e.User().Mention(), opts[0].Tool, truncate(string(opts[0].Args), 300)))
	return e.CreateMessage(ephemeralText("I've passed it to the admin."))
}

// AlertAdmin sends the admin a DM.
func (b *Bot) AlertAdmin(ctx context.Context, text string) {
	if err := b.dmAdmin(dc.MessageCreate{Content: truncate(text, 1900), AllowedMentions: &dc.AllowedMentions{}}); err != nil {
		b.Log.Error("admin alert", "text", text, "err", err)
	}
}

// AskAdmin offers the admin a request's private-tracker releases in a DM.
func (b *Bot) AskAdmin(ctx context.Context, r store.Request, choices []books.Choice) {
	var unsatisfied *int
	if b.Unsatisfied != nil {
		if n, err := b.Unsatisfied(ctx); err == nil {
			unsatisfied = &n
		} else {
			b.Log.Warn("count unsatisfied torrents", "err", err)
		}
	}
	msg := dc.MessageCreate{Flags: dc.MessageFlagIsComponentsV2, Components: AdminOffer(r, choices, unsatisfied), AllowedMentions: &dc.AllowedMentions{}}
	if err := b.dmAdmin(msg); err != nil {
		b.Log.Error("offer private releases", "request_id", r.ID, "err", err)
	}
}

func (b *Bot) dmAdmin(msg dc.MessageCreate) error {
	if b.client == nil || b.Config.AdminID == "" {
		return errors.New("no Discord client or admin ID")
	}
	ch, err := b.client.Rest.CreateDMChannel(mustID(b.Config.AdminID))
	if err != nil {
		return err
	}
	_, err = b.client.Rest.CreateMessage(ch.ID(), msg)
	return err
}

// onMessage hands the agent DMs, mentions, and every message in one of Streusel's chat
// threads. Other messages never cost a model call.
func (b *Bot) onMessage(e *events.MessageCreate) {
	m := e.Message
	if m.Author.Bot || m.Author.System || b.client == nil {
		return
	}
	self := b.client.ApplicationID
	isDM := m.GuildID == nil
	if !isDM && m.GuildID.String() != b.Config.GuildID {
		return
	}
	roles := b.mentionedOwnRoles(m)
	addressed := isDM || mentions(m, self) || len(roles) > 0
	strip := []string{"<@" + self.String() + ">", "", "<@!" + self.String() + ">", ""}
	for _, r := range roles {
		strip = append(strip, "<@&"+r+">", "")
	}
	text := strings.TrimSpace(strings.NewReplacer(strip...).Replace(m.Content))
	if text == "" {
		if addressed && m.Content == "" && len(m.Attachments) == 0 {
			b.Log.Warn("message to Streusel arrived without content; is the Message Content intent enabled in the developer portal?", "channel", m.ChannelID)
		}
		return
	}
	go func() {
		if !addressed && !b.isChatThread(m.ChannelID) {
			return
		}
		b.answer(m, text, isDM)
	}()
}

func (b *Bot) isChatThread(channel snowflake.ID) bool {
	_, err := b.Store.ChatThread(context.Background(), channel.String())
	return err == nil
}

// mentionedOwnRoles returns the mentioned roles that Streusel holds. Typing @Streusel offers
// both the bot and a role of the same name, and people pick either.
func (b *Bot) mentionedOwnRoles(m dc.Message) []string {
	if m.GuildID == nil || len(m.MentionRoles) == 0 {
		return nil
	}
	own := b.ownRoles.get(func() ([]snowflake.ID, error) {
		me, err := b.client.Rest.GetMember(*m.GuildID, b.client.ApplicationID)
		if err != nil {
			return nil, err
		}
		return me.RoleIDs, nil
	})
	var out []string
	for _, id := range m.MentionRoles {
		if slices.Contains(own, id) {
			out = append(out, id.String())
		}
	}
	return out
}

// roleCache keeps Streusel's own roles for a few minutes, so role mentions cost no REST call
// per message. disgo's role cache is off unless its cache flags are set.
type roleCache struct {
	mu    sync.Mutex
	roles []snowflake.ID
	at    time.Time
}

func (c *roleCache) get(fetch func() ([]snowflake.ID, error)) []snowflake.ID {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.at) < 5*time.Minute {
		return c.roles
	}
	if roles, err := fetch(); err == nil {
		c.roles, c.at = roles, time.Now()
	}
	return c.roles
}

func mentions(m dc.Message, id snowflake.ID) bool {
	for _, u := range m.Mentions {
		if u.ID == id {
			return true
		}
	}
	return false
}

// answer runs one agent turn. A mention outside her threads opens a thread on the message, so
// the conversation and the cards of anything it starts stay together.
func (b *Bot) answer(m dc.Message, text string, isDM bool) {
	ctx := context.Background()
	var member *dc.ResolvedMember
	if m.Member != nil {
		member = &dc.ResolvedMember{Member: *m.Member}
	}
	c, _ := b.caller(ctx, m.Author, member, m.ChannelID.String())
	inPlace := func(msg dc.MessageCreate, fallback string) {
		msg.MessageReference = &dc.MessageReference{MessageID: &m.ID, ChannelID: &m.ChannelID}
		b.deliver(m.ChannelID, msg, fallback)
	}
	if c.Tier == authz.None {
		if isDM {
			inPlace(dc.MessageCreate{Content: noAccess}, noAccess)
		}
		return
	}
	done, err := b.Budget.StartChat(c)
	if err != nil {
		inPlace(dc.MessageCreate{Content: err.Error()}, err.Error())
		return
	}
	defer done()

	reply := inPlace
	switch {
	case c.ThreadID != "":
		reply = b.sender(mustID(c.ThreadID))
		if err := b.Store.SetChatThreadClosed(ctx, c.ThreadID, false); err != nil {
			b.Log.Warn("reopen chat thread", "err", err)
		}
	case !isDM:
		if id, err := b.openThread(ctx, m, text); err != nil {
			b.Log.Warn("open chat thread; replying in place", "err", err)
		} else {
			c.ThreadID, c.ThreadParentID = id.String(), m.ChannelID.String()
			reply = b.sender(id)
		}
	}
	where := m.ChannelID
	if c.ThreadID != "" {
		where = mustID(c.ThreadID)
		release := b.turns.acquire(c.ThreadID)
		defer func() {
			release()
			b.Tracker.ThreadIdle(context.Background(), c.ThreadID)
		}()
	}
	stopTyping := b.keepTyping(where)
	defer stopTyping()

	ctx, span := telemetry.Tracer.Start(ctx, "discord.message")
	defer span.End()
	out, err := b.Agent.Turn(ctx, agent.Input{Caller: c, ChannelID: where.String(), Text: text})
	if err != nil {
		b.Log.Error("agent turn", "err", err, "trace_id", telemetry.TraceID(ctx))
		msg := "I can't reach my model right now (｡•́︿•̀｡) Slash commands like /request and /status still work." + errorNote(err)
		reply(dc.MessageCreate{Content: msg, AllowedMentions: &dc.AllowedMentions{}}, msg)
		return
	}
	if out.Text == "" && len(out.Views) == 0 {
		return
	}
	reply(b.viewMessage(c, out.Text, out.Views, false), out.Text)
}

// deliver sends a reply. When Discord rejects it, usually over a card, the text goes out on
// its own with the error under it, so a failed reply is never silent.
func (b *Bot) deliver(channel snowflake.ID, msg dc.MessageCreate, fallback string) {
	_, err := b.client.Rest.CreateMessage(channel, msg)
	if err == nil {
		return
	}
	b.Log.Error("reply", "err", err)
	if fallback == "" {
		fallback = "I had an answer for you, but Discord wouldn't take it (｡•́︿•̀｡)"
	}
	plain := dc.MessageCreate{Content: truncate(fallback, 1700) + errorNote(err), MessageReference: msg.MessageReference,
		AllowedMentions: &dc.AllowedMentions{}}
	if _, err := b.client.Rest.CreateMessage(channel, plain); err != nil {
		b.Log.Error("reply without cards", "err", err)
	}
}

// errorNote is an error as a small line under a message, for the admin to report.
func errorNote(err error) string {
	return "\n-# error: " + truncate(strings.Join(strings.Fields(err.Error()), " "), 250)
}

func (b *Bot) sender(channel snowflake.ID) func(dc.MessageCreate, string) {
	return func(msg dc.MessageCreate, fallback string) {
		b.deliver(channel, msg, fallback)
	}
}

func (b *Bot) openThread(ctx context.Context, m dc.Message, text string) (snowflake.ID, error) {
	t, err := b.client.Rest.CreateThreadFromMessage(m.ChannelID, m.ID, dc.ThreadCreateFromMessage{
		Name: ChatThreadName(text), AutoArchiveDuration: dc.AutoArchiveDuration24h})
	if err != nil {
		return 0, err
	}
	err = b.Store.CreateChatThread(ctx, store.ChatThread{ThreadID: t.ID().String(), ChannelID: m.ChannelID.String(), StarterID: m.Author.ID.String()})
	return t.ID(), err
}

// keepTyping shows the typing indicator until stopped. Discord drops it after ten seconds, and
// a turn that works through several requests takes longer than that.
func (b *Bot) keepTyping(channel snowflake.ID) func() {
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(8 * time.Second)
		defer t.Stop()
		for {
			b.client.Rest.SendTyping(channel)
			select {
			case <-stop:
				return
			case <-t.C:
			}
		}
	}()
	return func() { close(stop) }
}

// turnLocks runs one agent turn at a time per thread, so two people talking to Streusel in
// the same thread never interleave its history.
type turnLocks struct {
	mu    sync.Mutex
	locks map[string]*turnLock
}

type turnLock struct {
	sync.Mutex
	holders int
}

func (l *turnLocks) acquire(id string) func() {
	l.mu.Lock()
	if l.locks == nil {
		l.locks = map[string]*turnLock{}
	}
	t, ok := l.locks[id]
	if !ok {
		t = &turnLock{}
		l.locks[id] = t
	}
	t.holders++
	l.mu.Unlock()
	t.Lock()
	return func() {
		t.Unlock()
		l.mu.Lock()
		if t.holders--; t.holders == 0 {
			delete(l.locks, id)
		}
		l.mu.Unlock()
	}
}

// Busy reports a turn running or waiting in the thread.
func (b *Bot) Busy(threadID string) bool {
	b.turns.mu.Lock()
	defer b.turns.mu.Unlock()
	_, ok := b.turns.locks[threadID]
	return ok
}

// choiceStore keeps the options behind buttons for an hour. Custom ids are short, so the
// arguments live here and the button carries only a key.
type choiceStore struct {
	mu      sync.Mutex
	entries map[string]choiceEntry
}

type choiceEntry struct {
	options []tools.Option
	owner   string
	at      time.Time
}

func (s *choiceStore) put(opts []tools.Option, owner string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = map[string]choiceEntry{}
	}
	for k, e := range s.entries {
		if time.Since(e.at) > time.Hour {
			delete(s.entries, k)
		}
	}
	var raw [6]byte
	rand.Read(raw[:])
	key := hex.EncodeToString(raw[:])
	s.entries[key] = choiceEntry{opts, owner, time.Now()}
	return key
}

func (s *choiceStore) get(key string) ([]tools.Option, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[key]
	if !ok || time.Since(e.at) > time.Hour {
		return nil, "", false
	}
	return e.options, e.owner, true
}

// restPoster is the Tracker's Poster backed by Discord's REST API.
type restPoster struct{ c *dbot.Client }

func (p restPoster) CreateThread(_ context.Context, channelID, name string) (string, error) {
	t, err := p.c.Rest.CreateThread(mustID(channelID), dc.GuildPublicThreadCreate{Name: name, AutoArchiveDuration: dc.AutoArchiveDuration1w})
	if err != nil {
		return "", err
	}
	return t.ID().String(), nil
}

func (p restPoster) Send(_ context.Context, channelID string, msg dc.MessageCreate) (string, error) {
	m, err := p.c.Rest.CreateMessage(mustID(channelID), msg)
	if err != nil {
		return "", err
	}
	return m.ID.String(), nil
}

func (p restPoster) Edit(_ context.Context, channelID, messageID string, msg dc.MessageUpdate) error {
	_, err := p.c.Rest.UpdateMessage(mustID(channelID), mustID(messageID), msg)
	return err
}

func (p restPoster) Archive(_ context.Context, threadID string) error {
	archived := true
	_, err := p.c.Rest.UpdateChannel(mustID(threadID), dc.GuildThreadUpdate{Archived: &archived})
	return err
}

func (p restPoster) AddMember(_ context.Context, threadID, userID string) error {
	return p.c.Rest.AddThreadMember(mustID(threadID), mustID(userID))
}

// members looks up a member's roles for DMs, where Discord sends none.
type members struct{ c *dbot.Client }

func (m members) MemberRoles(_ context.Context, guildID, userID string) ([]string, error) {
	mem, err := m.c.Rest.GetMember(mustID(guildID), mustID(userID))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range mem.RoleIDs {
		out = append(out, r.String())
	}
	return out, nil
}
