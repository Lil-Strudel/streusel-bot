// Package app wires Streusel together: clients (real or fake), services, the tool registry,
// the agent, the job runner and the HTTP servers.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/Lil-Strudel/streusel-bot/internal/agent"
	"github.com/Lil-Strudel/streusel-bot/internal/authz"
	"github.com/Lil-Strudel/streusel-bot/internal/books"
	"github.com/Lil-Strudel/streusel-bot/internal/budget"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/arr"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/jellyfin"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/kavita"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/qbittorrent"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/sabnzbd"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/seerr"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/shelfmark"
	"github.com/Lil-Strudel/streusel-bot/internal/config"
	"github.com/Lil-Strudel/streusel-bot/internal/discord"
	"github.com/Lil-Strudel/streusel-bot/internal/events"
	"github.com/Lil-Strudel/streusel-bot/internal/fakeapps"
	"github.com/Lil-Strudel/streusel-bot/internal/jobs"
	"github.com/Lil-Strudel/streusel-bot/internal/llm"
	"github.com/Lil-Strudel/streusel-bot/internal/llm/anthropic"
	"github.com/Lil-Strudel/streusel-bot/internal/llm/fake"
	"github.com/Lil-Strudel/streusel-bot/internal/llm/openaicompat"
	"github.com/Lil-Strudel/streusel-bot/internal/media"
	"github.com/Lil-Strudel/streusel-bot/internal/store"
	"github.com/Lil-Strudel/streusel-bot/internal/telemetry"
	"github.com/Lil-Strudel/streusel-bot/internal/tools"
)

// Pinger checks one credential.
type Pinger interface {
	Ping(ctx context.Context) error
}

type App struct {
	Config   config.Config
	Log      *slog.Logger
	Store    store.Store
	Books    *books.Service
	Media    *media.Service
	Registry *tools.Registry
	Agent    *agent.Agent
	Budget   *budget.Budget
	Confirm  *authz.Confirmations
	Deps     tools.Deps
	Runner   *jobs.Runner
	Events   *events.Handler
	Pingers  map[string]Pinger
	seerr    discord.SeerrUsers
	// Notify and AlertAdmin are set by whoever renders requests: the Discord bot, or the
	// eval harness.
	Notify     func(ctx context.Context, r store.Request)
	AlertAdmin func(ctx context.Context, text string)
	AskAdmin   func(ctx context.Context, r store.Request, choices []books.Choice)
	// unsatisfied counts the private torrents not yet seeded for 72 hours; nil with fake
	// backends.
	unsatisfied func(ctx context.Context) (int, error)
}

// Provider builds the configured model provider.
func Provider(c config.Config) (llm.Provider, llm.Price, error) {
	price := llm.Price{Input: c.LLM.Price.Input, Output: c.LLM.Price.Output, CacheRead: c.LLM.Price.CacheRead, CacheWrite: c.LLM.Price.CacheWrite}
	switch c.LLM.Provider {
	case "anthropic":
		return anthropic.New(anthropic.Config{APIKey: c.LLM.APIKey, Model: c.LLM.Model, Effort: c.LLM.Effort, Fallbacks: c.LLM.Fallbacks}), price, nil
	case "openai":
		return openaicompat.New(openaicompat.Config{BaseURL: c.LLM.BaseURL, APIKey: c.LLM.APIKey, Model: c.LLM.Model, TextToolCalls: c.LLM.TextToolCalls}), price, nil
	case "fake":
		return fake.New(), price, nil
	}
	return nil, price, fmt.Errorf("unknown LLM provider %q", c.LLM.Provider)
}

// Build creates every service. With fake backends it also returns the fake world.
func Build(ctx context.Context, c config.Config, log *slog.Logger, provider llm.Provider, price llm.Price) (*App, *fakeapps.World, error) {
	a := &App{Config: c, Log: log, Pingers: map[string]Pinger{}}
	a.Notify = func(context.Context, store.Request) {}
	a.AlertAdmin = func(_ context.Context, text string) { log.Warn("admin alert", "text", text) }
	notify := func(ctx context.Context, r store.Request) { a.Notify(ctx, r) }
	alert := func(ctx context.Context, text string) { a.AlertAdmin(ctx, text) }
	a.AskAdmin = func(_ context.Context, r store.Request, _ []books.Choice) {
		log.Warn("private-tracker releases wait for the admin", "request_id", r.ID)
	}
	ask := func(ctx context.Context, r store.Request, choices []books.Choice) { a.AskAdmin(ctx, r, choices) }

	if c.DatabaseURL != "" {
		pg, err := store.Open(ctx, c.DatabaseURL)
		if err != nil {
			return nil, nil, fmt.Errorf("database: %w", err)
		}
		a.Store = pg
	} else {
		log.Warn("no DATABASE_URL: state is kept in memory and lost on restart")
		a.Store = store.NewMem()
	}

	a.Budget = budget.New(budget.DefaultConfig(), a.Store)
	a.Confirm = &authz.Confirmations{Key: []byte(c.ActionKey), Store: a.Store}

	var world *fakeapps.World
	var sm books.Shelfmark
	var scanner books.Scanner
	libraryRoot := c.LibraryRoot
	a.Media = &media.Service{Store: a.Store, Notify: notify, Log: log}
	if c.Backends == "fake" {
		dir, err := os.MkdirTemp("", "streusel-library-")
		if err != nil {
			return nil, nil, err
		}
		libraryRoot = dir
		world = fakeapps.New(dir)
		sm, scanner = fakeapps.Shelfmark{W: world}, &fakeapps.Kavita{}
		a.Media.Seerr, a.Media.Sonarr, a.Media.Radarr = fakeapps.Seerr{W: world}, fakeapps.Arr{W: world}, fakeapps.Arr{W: world}
		a.seerr = fakeapps.Seerr{W: world}
	} else {
		obs := telemetry.ObserveUpstream
		shelf, err := shelfmark.New(c.Apps.ShelfmarkURL, c.Creds.Shelfmark, obs)
		if err != nil {
			return nil, nil, err
		}
		sr, err := seerr.New(c.Apps.SeerrURL, c.Creds.SeerrEmail, c.Creds.SeerrPassword, obs)
		if err != nil {
			return nil, nil, err
		}
		son, err := arr.New(arr.Sonarr, c.Apps.SonarrURL, c.Creds.Sonarr, obs)
		if err != nil {
			return nil, nil, err
		}
		rad, err := arr.New(arr.Radarr, c.Apps.RadarrURL, c.Creds.Radarr, obs)
		if err != nil {
			return nil, nil, err
		}
		qb, err := qbittorrent.New(c.Apps.QBittorrentURL, c.Creds.QBittorrentUser, c.Creds.QBittorrentPassword, obs)
		if err != nil {
			return nil, nil, err
		}
		sab, err := sabnzbd.New(c.Apps.SABnzbdURL, c.Creds.SABnzbd, obs)
		if err != nil {
			return nil, nil, err
		}
		kav, err := kavita.New(c.Apps.KavitaURL, c.Creds.Kavita, obs)
		if err != nil {
			return nil, nil, err
		}
		jf, err := jellyfin.New(c.Apps.JellyfinURL, c.Creds.Jellyfin, obs)
		if err != nil {
			return nil, nil, err
		}
		sm, scanner, a.seerr = shelf, kav, sr
		a.unsatisfied = func(ctx context.Context) (int, error) { return qb.Unsatisfied(ctx, "private", 72*time.Hour) }
		a.Media.Seerr, a.Media.Sonarr, a.Media.Radarr, a.Media.QBit, a.Media.SAB = sr, son, rad, qb, sab
		a.Pingers = map[string]Pinger{"shelfmark": shelf, "seerr": sr, "sonarr": son, "radarr": rad,
			"qbittorrent": qb, "sabnzbd": sab, "kavita": kav, "jellyfin": jf}
	}

	a.Books = &books.Service{
		Shelfmark: sm, Store: a.Store, Budget: a.Budget, LibraryRoot: libraryRoot,
		Notify: notify, AlertAdmin: alert, AskAdmin: ask, Log: log,
		PublicIndexers: map[string]bool{},
		Kavita: &books.Debouncer{Delay: 2 * time.Minute, Fn: func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if err := scanner.Scan(ctx, c.KavitaBookLibrary); err != nil {
				log.Error("kavita scan", "err", err)
			}
		}},
	}

	for _, name := range c.PublicTorrentIndexers {
		a.Books.PublicIndexers[name] = true
	}

	a.Deps = tools.Deps{Media: a.Media, Books: a.Books, Store: a.Store, Confirm: a.Confirm}
	a.Registry = tools.NewRegistry()
	a.Registry.Log = log
	a.Registry.Record = func(ctx context.Context, tc store.ToolCall) {
		if err := a.Store.RecordToolCall(context.WithoutCancel(ctx), tc); err != nil {
			log.Warn("record tool call", "err", err)
		}
		if tc.Outcome == "denied" {
			a.Store.Audit(context.WithoutCancel(ctx), store.AuditEntry{Actor: tc.DiscordID, Action: "denied", Target: tc.Tool, Result: tc.Error})
		}
	}
	for _, t := range tools.All(a.Deps) {
		a.Registry.Register(t)
	}

	a.Agent = &agent.Agent{Provider: provider, Price: price, Registry: a.Registry, Store: a.Store, Budget: a.Budget, Log: log, Effort: c.LLM.Effort,
		MaxSteps: c.Agent.MaxSteps, Timeout: c.Agent.Timeout}

	a.Runner = &jobs.Runner{Store: a.Store, Log: log,
		Handlers: map[string]jobs.Handler{
			books.JobKind:           a.Books.Handle,
			media.ReconcileKind:     a.Media.Reconcile,
			media.EpisodeSearchKind: a.Media.SearchBatches,
		},
		Observe: func(kind, outcome string, _ time.Duration) { telemetry.JobRuns.WithLabelValues(kind, outcome).Inc() },
	}
	a.Events = &events.Handler{
		Secrets: events.Secrets{Sonarr: c.Webhooks.Sonarr, Radarr: c.Webhooks.Radarr, Seerr: c.Webhooks.Seerr, Jellyfin: c.Webhooks.Jellyfin},
		Store:   a.Store, Media: a.Media, Log: log,
		Observe: func(source, event string) { telemetry.Webhooks.WithLabelValues(source, event).Inc() },
	}
	return a, world, nil
}

// CheckCredentials makes one authenticated read per app, so a revoked or mistyped
// credential shows up at start rather than on someone's request.
func (a *App) CheckCredentials(ctx context.Context) map[string]error {
	failed := map[string]error{}
	for name, p := range a.Pingers {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		if err := p.Ping(ctx); err != nil {
			failed[name] = err
		}
		cancel()
	}
	return failed
}

// Serve runs everything until ctx ends: Discord, jobs, webhooks, metrics and housekeeping.
func (a *App) Serve(ctx context.Context, bot *discord.Bot) error {
	failed := a.CheckCredentials(ctx)
	for name, err := range failed {
		a.Log.Error("credential check failed", "app", name, "err", err)
	}

	bot.Registry, bot.Agent, bot.Store, bot.Budget, bot.Confirm = a.Registry, a.Agent, a.Store, a.Budget, a.Confirm
	bot.Deps, bot.Books, bot.Media, bot.Seerr, bot.Log = a.Deps, a.Books, a.Media, a.seerr, a.Log
	bot.Tracker = &discord.Tracker{Store: a.Store, ChannelID: bot.Config.RequestsChannelID, Choices: a.Books.Choices,
		Log: a.Log, MinEdit: 5 * time.Second, Busy: bot.Busy}
	a.Notify = bot.Tracker.Notify
	a.AlertAdmin = bot.AlertAdmin
	a.AskAdmin = bot.AskAdmin
	bot.Unsatisfied = a.unsatisfied
	if err := bot.Open(ctx); err != nil {
		return fmt.Errorf("discord: %w", err)
	}
	defer bot.Close(context.Background())
	for name, err := range failed {
		bot.AlertAdmin(ctx, fmt.Sprintf("Streusel started, but its %s credential failed: %v", name, err))
	}

	hooks := http.NewServeMux()
	a.Events.Routes(hooks)
	ops := http.NewServeMux()
	ops.Handle("GET /metrics", promhttp.HandlerFor(telemetry.Registry, promhttp.HandlerOpts{}))
	ops.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	ops.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		var problems []string
		if !bot.Ready() {
			problems = append(problems, "discord gateway not connected")
		}
		if err := a.Store.Ping(r.Context()); err != nil {
			problems = append(problems, "database: "+err.Error())
		}
		if len(problems) > 0 {
			http.Error(w, fmt.Sprint(problems), http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok"))
	})

	errc := make(chan error, 2)
	for addr, h := range map[string]http.Handler{a.Config.HTTPAddr: hooks, a.Config.MetricsAddr: ops} {
		srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}()
		go func() {
			<-ctx.Done()
			srv.Shutdown(context.Background())
		}()
	}

	go a.Runner.Run(ctx)
	go a.housekeeping(ctx)
	a.Log.Info("streusel is running", "config", a.Config.String())
	select {
	case <-ctx.Done():
		return nil
	case err := <-errc:
		return err
	}
}

// housekeeping enforces retention and keeps the open-requests gauge current.
func (a *App) housekeeping(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	lastPurge := time.Time{}
	for {
		if open, err := a.Store.OpenRequests(ctx); err == nil {
			telemetry.RequestsActive.Reset()
			for _, r := range open {
				telemetry.RequestsActive.WithLabelValues(string(r.Stage)).Inc()
			}
		}
		if time.Since(lastPurge) > 24*time.Hour {
			if err := a.Store.Purge(ctx, time.Now()); err != nil {
				a.Log.Error("purge", "err", err)
			} else {
				lastPurge = time.Now()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
