// Command streusel is the homelab's Discord media assistant.
//
//	streusel serve                 run the bot
//	streusel migrate               apply database migrations and exit
//	streusel eval [flags]          score a model provider on scripted conversations
//	streusel epub-fix BOOK.epub '{"title": …}'   fix one epub's metadata by hand
//	streusel library-fix [--apply]   run the metadata and cover checks over the whole library
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/app"
	"github.com/Lil-Strudel/streusel-bot/internal/authz"
	"github.com/Lil-Strudel/streusel-bot/internal/books"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/kavita"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/shelfmark"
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
		fmt.Fprintln(os.Stderr, "usage: streusel serve | migrate | eval | epub-fix BOOK.epub META_JSON | library-fix [--apply] | version")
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
	case "library-fix":
		err = libraryFix(ctx, os.Args[2:])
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
			AdminID: cfg.Discord.AdminID},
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

// libraryFix runs the download job's metadata and cover checks over the books already in the
// library. It only reports unless --apply is given, then asks Kavita to rescan.
func libraryFix(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("library-fix", flag.ContinueOnError)
	apply := fs.Bool("apply", false, "write the changes; without it nothing is changed")
	pause := fs.Duration("pause", 400*time.Millisecond, "wait between metadata searches")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	shelf, err := shelfmark.New(cfg.Apps.ShelfmarkURL, cfg.Creds.Shelfmark, nil)
	if err != nil {
		return err
	}
	svc := &books.Service{Shelfmark: shelf, LibraryRoot: cfg.LibraryRoot,
		Log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))}

	label, verb := "would", "would change"
	if *apply {
		label, verb = "changed", "changed"
	}
	var files, changed, covers, skipped, failed int
	err = svc.FixLibrary(ctx, *apply, *pause, func(r books.LibraryResult) {
		files++
		switch {
		case r.Err != nil:
			failed++
			fmt.Printf("error    %s: %v\n", r.Path, r.Err)
			return
		case r.Skipped != "":
			skipped++
			fmt.Printf("skipped  %s: %s\n", r.Path, r.Skipped)
			return
		case len(r.Changes) == 0 && r.Cover == "":
			return
		}
		var parts []string
		for _, c := range r.Changes {
			parts = append(parts, fmt.Sprintf("%s %q → %q", c.Field, c.From, c.To))
		}
		if len(r.Changes) > 0 {
			changed++
		}
		if r.Cover != "" {
			covers++
			parts = append(parts, r.Cover)
		}
		if r.Note != "" {
			parts = append(parts, "("+r.Note+")")
		}
		fmt.Printf("%-8s %s: %s\n", label, r.Path, strings.Join(parts, "; "))
	})
	fmt.Printf("\n%d epubs: %s metadata of %d and the cover of %d; %d skipped, %d errors\n", files, verb, changed, covers, skipped, failed)
	if err != nil {
		return err
	}
	if *apply && changed+covers > 0 && cfg.Creds.Kavita != "" {
		kav, err := kavita.New(cfg.Apps.KavitaURL, cfg.Creds.Kavita, nil)
		if err == nil {
			err = kav.Scan(ctx, cfg.KavitaBookLibrary)
		}
		if err != nil {
			return fmt.Errorf("files changed, but the Kavita scan failed: %w", err)
		}
		fmt.Println("Kavita rescan started")
	}
	return nil
}
