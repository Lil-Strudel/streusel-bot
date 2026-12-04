// Command streusel is the homelab's Discord media assistant.
//
//	streusel serve                 run the bot
//	streusel migrate               apply database migrations and exit
//	streusel eval [flags]          score a model provider on scripted conversations
//	streusel epub-fix BOOK.epub '{"title": …}'   fix one epub's metadata by hand
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/Lil-Strudel/streusel-bot/internal/app"
	"github.com/Lil-Strudel/streusel-bot/internal/authz"
	"github.com/Lil-Strudel/streusel-bot/internal/config"
	"github.com/Lil-Strudel/streusel-bot/internal/discord"
	"github.com/Lil-Strudel/streusel-bot/internal/epub"
	"github.com/Lil-Strudel/streusel-bot/internal/eval"
	"github.com/Lil-Strudel/streusel-bot/internal/store"
	"github.com/Lil-Strudel/streusel-bot/internal/telemetry"
)

var version = "dev"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: streusel serve | migrate | eval | epub-fix BOOK.epub META_JSON | version")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve(ctx)
	case "migrate":
		err = migrate(ctx)
	case "eval":
		err = eval.Main(ctx, os.Args[2:])
	case "epub-fix":
		err = epubFix(os.Args[2:])
	case "version":
		fmt.Println(version)
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "streusel:", err)
		os.Exit(1)
	}
}

func serve(ctx context.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := telemetry.Logger(cfg.LogLevel)
	shutdown, err := telemetry.InitTracing(ctx, version)
	if err != nil {
		return err
	}
	defer shutdown(context.Background())
	provider, price, err := app.Provider(cfg)
	if err != nil {
		return err
	}
	a, _, err := app.Build(ctx, cfg, log, provider, price)
	if err != nil {
		return err
	}
	defer a.Store.Close()
	bot := &discord.Bot{
		Config: discord.Config{Token: cfg.Discord.Token, GuildID: cfg.Discord.GuildID, RequestsChannelID: cfg.Discord.RequestsChannelID,
			AskChannelID: cfg.Discord.AskChannelID, AdminID: cfg.Discord.AdminID},
		Resolver: &authz.Resolver{GuildID: cfg.Discord.GuildID, AdminID: cfg.Discord.AdminID,
			HouseholdRole: cfg.Discord.HouseholdRoleID, FriendRole: cfg.Discord.FriendRoleID},
	}
	return a.Serve(ctx, bot)
}

func migrate(ctx context.Context) error {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return fmt.Errorf("DATABASE_URL is not set")
	}
	s, err := store.Open(ctx, url)
	if err != nil {
		return err
	}
	s.Close()
	fmt.Println("migrations applied")
	return nil
}

// epubFix is the hand-run counterpart of the automatic fix, with the same arguments as
// homelab's scripts/epub-metadata.py.
func epubFix(args []string) error {
	if len(args) != 2 {
		return fmt.Errorf("usage: streusel epub-fix BOOK.epub META_JSON")
	}
	var m epub.Meta
	if err := json.Unmarshal([]byte(args[1]), &m); err != nil {
		return fmt.Errorf("metadata: %w", err)
	}
	r, err := epub.Fix(args[0], m)
	if err != nil {
		return err
	}
	fmt.Print(r)
	return nil
}
