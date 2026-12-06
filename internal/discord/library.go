package discord

import (
	"context"
	"fmt"
	"strings"
	"time"

	dc "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Lil-Strudel/streusel-bot/internal/authz"
	"github.com/Lil-Strudel/streusel-bot/internal/books"
	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

// libraryFixAction is the confirmation behind the Apply button of /admin library-fix.
const libraryFixAction = "library_fix"

// onAdminLibraryFix starts a dry run of the library checks. The run takes minutes, so it
// reports into the channel over REST rather than through the interaction, whose token
// expires after fifteen.
func (b *Bot) onAdminLibraryFix(_ dc.SlashCommandInteractionData, e *handler.CommandEvent) error {
	c, _ := b.caller(e.Ctx, e.User(), e.Member(), channelOf(e.Channel()))
	if c.Tier != authz.Admin {
		return e.CreateMessage(ephemeralText("Only the admin can do that."))
	}
	if !b.libraryRun.TryLock() {
		return e.CreateMessage(ephemeralText("A library check is already running."))
	}
	if err := e.CreateMessage(ephemeralText("Checking every ebook's metadata and cover. Nothing changes until you press Apply.")); err != nil {
		b.libraryRun.Unlock()
		return err
	}
	go b.runLibraryFix(e.Channel().ID(), c, false)
	return nil
}

func (b *Bot) onLibraryFixApply(_ dc.ButtonInteractionData, e *handler.ComponentEvent) error {
	if !b.libraryRun.TryLock() {
		return e.CreateMessage(ephemeralText("A library check is already running."))
	}
	pending, err := b.Confirm.Redeem(e.Ctx, e.Vars["token"], e.User().ID.String())
	if err != nil || pending.Action != libraryFixAction {
		b.libraryRun.Unlock()
		return e.CreateMessage(ephemeralText("That Apply button isn't valid for you, or it has expired. Run /admin library-fix again."))
	}
	c, _ := b.caller(e.Ctx, e.User(), e.Member(), channelOf(e.Channel()))
	none := []dc.LayoutComponent{}
	if err := e.UpdateMessage(dc.MessageUpdate{Components: &none}); err != nil {
		b.libraryRun.Unlock()
		return err
	}
	go b.runLibraryFix(e.Channel().ID(), c, true)
	return nil
}

func (b *Bot) onLibraryFixDismiss(_ dc.ButtonInteractionData, e *handler.ComponentEvent) error {
	none := []dc.LayoutComponent{}
	return e.UpdateMessage(dc.MessageUpdate{Components: &none})
}

// runLibraryFix runs the checks, editing one message with progress and then the result.
// Holding libraryRun, it releases it when done.
func (b *Bot) runLibraryFix(channel snowflake.ID, admin authz.Caller, apply bool) {
	defer b.libraryRun.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	verb := "Checking"
	if apply {
		verb = "Fixing"
	}
	msg, err := b.client.Rest.CreateMessage(channel, dc.MessageCreate{Content: "📚 " + verb + " the library…", AllowedMentions: &dc.AllowedMentions{}})
	if err != nil {
		b.Log.Error("library fix: post progress", "err", err)
		return
	}
	sum := books.LibrarySummary{Apply: apply}
	last := time.Now()
	err = b.Books.FixLibrary(ctx, apply, 400*time.Millisecond, func(r books.LibraryResult) {
		sum.Add(r)
		if time.Since(last) > 10*time.Second {
			last = time.Now()
			text := fmt.Sprintf("📚 %s the library… %d / %d", verb, r.Index, r.Total)
			if _, err := b.client.Rest.UpdateMessage(channel, msg.ID, dc.MessageUpdate{Content: &text}); err != nil {
				b.Log.Warn("library fix: progress", "err", err)
			}
		}
	})
	if err != nil {
		b.Log.Error("library fix", "err", err)
	}

	token := ""
	if !apply && err == nil && sum.Touched() > 0 {
		if token, err = b.Confirm.Issue(ctx, libraryFixAction, struct{}{}, admin.DiscordID, admin.DiscordID); err != nil {
			b.Log.Error("library fix: issue apply token", "err", err)
		}
	}
	if apply && sum.Touched() > 0 && b.Books.Kavita != nil {
		b.Books.Kavita.Trigger()
	}
	if _, err := b.client.Rest.UpdateMessage(channel, msg.ID, libraryResultMessage(sum, err, token)); err != nil {
		b.Log.Error("library fix: post result", "err", err)
	}
	result := "dry run"
	if apply {
		result = "applied"
	}
	b.Store.Audit(context.WithoutCancel(ctx), store.AuditEntry{Actor: admin.DiscordID, Action: libraryFixAction, Target: "library",
		Result: fmt.Sprintf("%s: %d files", result, sum.Touched())})
}

// libraryResultMessage is the finished run: the tally, every line as an attached file, and
// an Apply button when a dry run found something to change.
func libraryResultMessage(sum books.LibrarySummary, runErr error, applyToken string) dc.MessageUpdate {
	text := "📚 " + sum.String() + "."
	switch {
	case runErr != nil:
		text += "\nStopped early: " + runErr.Error()
	case sum.Apply && sum.Touched() > 0:
		text += "\nKavita will rescan the library in a couple of minutes."
	case !sum.Apply && sum.Touched() == 0:
		text += "\nNothing to fix~"
	}
	u := dc.MessageUpdate{Content: &text, AllowedMentions: &dc.AllowedMentions{}}
	if len(sum.Lines) > 0 {
		name := "library-check.txt"
		if sum.Apply {
			name = "library-fix.txt"
		}
		u.Files = []*dc.File{dc.NewFile(name, "Every book the run would change, changed or skipped", strings.NewReader(strings.Join(sum.Lines, "\n")+"\n"))}
	}
	comps := []dc.LayoutComponent{}
	if applyToken != "" {
		comps = append(comps, dc.NewActionRow(
			dc.NewDangerButton(fmt.Sprintf("Apply %d changes", sum.Touched()), "/libfix/"+applyToken),
			dc.NewSecondaryButton("Never mind", "/libfix-dismiss"),
		))
	}
	u.Components = &comps
	return u
}
