// Package discord is the Discord front end: slash commands, buttons, select menus, request
// threads with a live card, and free text handed to the agent. Rendering is kept in pure
// functions so it can be tested without Discord.
package discord

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	dc "github.com/disgoorg/disgo/discord"

	"github.com/Lil-Strudel/streusel-bot/internal/books"
	"github.com/Lil-Strudel/streusel-bot/internal/store"
	"github.com/Lil-Strudel/streusel-bot/internal/tools"
)

type stageLook struct {
	label string
	emoji string
	color int
}

var stages = map[store.Stage]stageLook{
	store.StageRequested:       {"Requested", "📝", 0x95a5a6},
	store.StageAwaitApproval:   {"Waiting for approval", "⏳", 0xf1c40f},
	store.StageDeclined:        {"Declined", "🚫", 0xe74c3c},
	store.StageNotInArr:        {"Being added", "➕", 0x95a5a6},
	store.StageUnmonitored:     {"Not monitored", "⏸️", 0xe67e22},
	store.StageSearching:       {"Searching", "🔎", 0x3498db},
	store.StageNoRelease:       {"No release found", "🤷", 0xe67e22},
	store.StageNeedsChoice:     {"Needs your choice", "❓", 0xf1c40f},
	store.StageDownloading:     {"Downloading", "⬇️", 0x3498db},
	store.StageStalled:         {"Stalled", "🐢", 0xe67e22},
	store.StageImportBlocked:   {"Stuck importing", "🧱", 0xe67e22},
	store.StageFinishing:       {"Finishing up", "📦", 0x1abc9c},
	store.StageMayBeWrong:      {"May be the wrong book", "⚠️", 0xe74c3c},
	store.StageFailed:          {"Failed", "❌", 0xe74c3c},
	store.StageCancelled:       {"Cancelled", "🛑", 0x95a5a6},
	store.StageAvailable:       {"Ready", "✅", 0x2ecc71},
	store.StageStillWatching:   {"Still downloading", "⏳", 0x3498db},
	store.StagePartlyAvailable: {"Partly ready", "🟡", 0x1abc9c},
}

func look(s store.Stage) stageLook {
	if l, ok := stages[s]; ok {
		return l
	}
	return stageLook{string(s), "•", 0x95a5a6}
}

// ProgressBar draws ten blocks.
func ProgressBar(p float64) string {
	p = max(0, min(100, p))
	full := int(p/10 + 0.5)
	return strings.Repeat("▰", full) + strings.Repeat("▱", 10-full) + fmt.Sprintf(" %.0f%%", p)
}

func titleLine(r store.Request) string {
	s := "### " + escape(r.Title)
	if r.Year != "" {
		s += " (" + r.Year + ")"
	}
	switch {
	case r.Kind == store.TV && len(r.Seasons) == 1:
		s += fmt.Sprintf(" · Season %d", r.Seasons[0])
	case r.Kind == store.TV && len(r.Seasons) > 1:
		s += fmt.Sprintf(" · %d seasons", len(r.Seasons))
	case r.Kind == store.Audiobook:
		s += " · Audiobook"
	case r.Kind == store.Book:
		s += " · Ebook"
	}
	return s
}

// escape keeps names from upstream apps from turning into Discord markdown or mentions.
func escape(s string) string {
	s = strings.NewReplacer("\\", "\\\\", "*", "\\*", "_", "\\_", "~", "\\~", "`", "\\`", "|", "\\|", ">", "\\>", "#", "\\#").Replace(s)
	return strings.ReplaceAll(s, "@", "@​")
}

// CardExtras is what a card needs beyond the request itself.
type CardExtras struct {
	Choices []books.Choice
	Now     time.Time
}

// Card is the single live message in a request's thread.
func Card(r store.Request, x CardExtras) []dc.LayoutComponent {
	l := look(r.Stage)
	lines := []dc.SectionSubComponent{
		dc.NewTextDisplay(titleLine(r)),
		dc.NewTextDisplay(fmt.Sprintf("%s **%s**%s", l.emoji, l.label, appSuffix(r))),
	}
	var progress string
	if r.Progress != nil && (r.Stage == store.StageDownloading || r.Stage == store.StageStalled || r.Stage == store.StageFinishing) {
		progress = ProgressBar(*r.Progress)
		if r.ETA != nil && x.Now.Before(*r.ETA) {
			progress += " · about " + humanDuration(r.ETA.Sub(x.Now)) + " left"
		}
	}
	if progress != "" {
		lines = append(lines, dc.NewTextDisplay(progress))
	}
	c := dc.NewContainer()
	if fetchable(r.PosterURL) {
		c.Components = append(c.Components, dc.NewSection(lines...).WithAccessory(dc.NewThumbnail(r.PosterURL)))
	} else {
		for _, t := range lines {
			c.Components = append(c.Components, t.(dc.TextDisplayComponent))
		}
	}
	return finishCard(c, r, x, l)
}

func finishCard(c dc.ContainerComponent, r store.Request, x CardExtras, l stageLook) []dc.LayoutComponent {
	if r.Detail != "" {
		c.Components = append(c.Components, dc.NewTextDisplay("-# "+escape(truncate(r.Detail, 300))))
	}
	if r.Stage == store.StageNeedsChoice && len(x.Choices) > 0 {
		c.Components = append(c.Components, dc.NewSmallSeparator())
		var buttons []dc.InteractiveComponent
		for i, ch := range x.Choices {
			c.Components = append(c.Components, dc.NewTextDisplay(fmt.Sprintf("**%d.** %s\n-# %s", i+1, escape(truncate(ch.Title, 150)), escape(strings.Join(ch.Problems, "; ")))))
			label := fmt.Sprintf("Use %d", i+1)
			if !ch.Soft {
				label += " (admin)"
			}
			buttons = append(buttons, dc.NewSecondaryButton(label, fmt.Sprintf("/release/%s/%d", r.ID, ch.Index)))
		}
		c.Components = append(c.Components, dc.NewActionRow(buttons...))
	}
	if !r.Stage.Done() {
		c.Components = append(c.Components, dc.NewActionRow(
			dc.NewSecondaryButton("Refresh", "/status/"+r.ID),
			dc.NewSecondaryButton("Cancel…", "/cancel/"+r.ID),
		))
	}
	return []dc.LayoutComponent{c.WithAccentColor(l.color)}
}

// AdminOffer is the admin's DM offering a request's private-tracker releases, the only place
// they are shown. unsatisfied, when known, is how many private torrents have not yet seeded
// for 72 hours.
func AdminOffer(r store.Request, choices []books.Choice, unsatisfied *int) []dc.LayoutComponent {
	c := dc.NewContainer(
		dc.NewTextDisplay(titleLine(r)),
		dc.NewTextDisplay(fmt.Sprintf("Requested by <@%s>. Only a private tracker has a release that passed every check, so nothing downloads until you pick one.", r.RequesterID)),
	)
	if unsatisfied != nil {
		c.Components = append(c.Components, dc.NewTextDisplay(fmt.Sprintf("-# %d private torrents have seeded for less than 72 hours.", *unsatisfied)))
	}
	c.Components = append(c.Components, dc.NewSmallSeparator())
	var buttons []dc.InteractiveComponent
	for i, ch := range choices {
		c.Components = append(c.Components, dc.NewTextDisplay(fmt.Sprintf("**%d.** %s\n-# %s", i+1, escape(truncate(ch.Title, 150)), escape(releaseFacts(ch.Release)))))
		buttons = append(buttons, dc.NewSecondaryButton(fmt.Sprintf("Use %d", i+1), fmt.Sprintf("/release/%s/%d", r.ID, ch.Index)))
	}
	buttons = append(buttons, dc.NewDangerButton("Decline", "/decline/"+r.ID))
	c.Components = append(c.Components, dc.NewActionRow(buttons...))
	return []dc.LayoutComponent{c.WithAccentColor(look(store.StageAwaitApproval).color)}
}

func releaseFacts(r map[string]any) string {
	var facts []string
	if v, ok := r["indexer"].(string); ok && v != "" {
		facts = append(facts, v)
	}
	if v, ok := r["size"].(string); ok && v != "" {
		facts = append(facts, v)
	}
	if v, ok := r["seeders"].(float64); ok {
		facts = append(facts, fmt.Sprintf("%.0f seeders", v))
	}
	extra, _ := r["extra"].(map[string]any)
	if extra["freeleech"] == true {
		facts = append(facts, "freeleech")
	}
	if extra["vip"] == true {
		facts = append(facts, "VIP")
	}
	return strings.Join(facts, " · ")
}

func appSuffix(r store.Request) string {
	if r.App == "" || r.Stage == store.StageAvailable {
		return ""
	}
	return " · " + escape(r.App)
}

func humanDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "a minute"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()+0.5))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh %02dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

// fetchable guards thumbnails: Discord rejects the whole message when a media URL isn't an
// absolute http(s) URL.
func fetchable(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func ThreadName(r store.Request) string {
	name := r.Title
	switch {
	case r.Kind == store.TV && len(r.Seasons) == 1:
		name += fmt.Sprintf(" · S%d", r.Seasons[0])
	case r.Kind == store.Audiobook:
		name += " · audiobook"
	}
	return truncate(name, 95)
}

var discordRef = regexp.MustCompile(`<[@#][!&]?\d+>`)

// ChatThreadName names a conversation thread after the message that opened it.
func ChatThreadName(text string) string {
	name := strings.Join(strings.Fields(discordRef.ReplaceAllString(text, "")), " ")
	if name == "" {
		return "Chat with Streusel"
	}
	return truncate(name, 50)
}

// ChoiceComponents renders options as poster cards with a button each, or as a select menu
// when there are too many for cards.
func ChoiceComponents(c tools.Choice, key string) []dc.LayoutComponent {
	if len(c.Options) > 5 {
		var opts []dc.StringSelectMenuOption
		for i, o := range c.Options {
			if i == 25 {
				break
			}
			opt := dc.NewStringSelectMenuOption(truncate(o.Label, 100), fmt.Sprint(i))
			if o.Description != "" {
				opt = opt.WithDescription(truncate(o.Description, 100))
			}
			opts = append(opts, opt)
		}
		return []dc.LayoutComponent{dc.NewContainer(
			dc.NewTextDisplay(escape(c.Prompt)),
			dc.NewActionRow(dc.NewStringSelectMenu("/sel/"+key, "Pick one", opts...)),
		)}
	}
	box := dc.NewContainer(dc.NewTextDisplay("**" + escape(c.Prompt) + "**"))
	var buttons []dc.InteractiveComponent
	for i, o := range c.Options {
		texts := []dc.SectionSubComponent{dc.NewTextDisplay(fmt.Sprintf("**%s**", escape(o.Label)))}
		if o.Description != "" {
			texts = append(texts, dc.NewTextDisplay("-# "+escape(truncate(o.Description, 200))))
		}
		if fetchable(o.ImageURL) {
			box.Components = append(box.Components, dc.NewSection(texts...).WithAccessory(dc.NewThumbnail(o.ImageURL)))
		} else {
			for _, t := range texts {
				box.Components = append(box.Components, t.(dc.TextDisplayComponent))
			}
		}
		label := "This one"
		if len(c.Options) > 1 {
			label = truncate(o.Label, 60)
		}
		buttons = append(buttons, dc.NewPrimaryButton(label, fmt.Sprintf("/pick/%s/%d", key, i)))
	}
	box.Components = append(box.Components, dc.NewActionRow(buttons...))
	return []dc.LayoutComponent{box}
}

// SeriesComponents lists a series with one button to get every book.
func SeriesComponents(s tools.Series, key string) []dc.LayoutComponent {
	var lines []string
	for i, b := range s.Books {
		lines = append(lines, fmt.Sprintf("%d. **%s** -# %s", i+1, escape(b.Label), escape(b.Description)))
	}
	parts := []dc.ContainerSubComponent{dc.NewTextDisplay("**" + escape(s.Name) + "**\n" + strings.Join(lines, "\n"))}
	// The library may already have every book, leaving nothing for Get all to get.
	if s.GetAll.Tool != "" {
		parts = append(parts, dc.NewActionRow(dc.NewPrimaryButton(truncate(s.GetAll.Label, 60), "/pick/"+key+"/0")))
	}
	return []dc.LayoutComponent{dc.NewContainer(parts...)}
}

func ConfirmComponents(c tools.Confirm) []dc.LayoutComponent {
	return []dc.LayoutComponent{dc.NewContainer(
		dc.NewTextDisplay("**Confirm:** "+escape(c.Summary)),
		dc.NewActionRow(
			dc.NewDangerButton("Confirm", "/confirm/"+c.Token),
			dc.NewSecondaryButton("Never mind", "/dismiss"),
		),
	).WithAccentColor(0xe74c3c)}
}

// StatusText is one line per request, with a link to its thread.
func StatusText(lines []tools.StatusLine, now time.Time) string {
	var out []string
	for _, l := range lines {
		r := l.Request
		lk := look(r.Stage)
		s := fmt.Sprintf("%s **%s** — %s", lk.emoji, escape(truncate(r.Title, 80)), lk.label)
		if r.Progress != nil && r.Stage == store.StageDownloading {
			s += fmt.Sprintf(" %.0f%%", *r.Progress)
			if r.ETA != nil && now.Before(*r.ETA) {
				s += ", about " + humanDuration(r.ETA.Sub(now)) + " left"
			}
		}
		if r.Detail != "" && r.Stage != store.StageDownloading {
			s += "\n-# " + escape(truncate(r.Detail, 200))
		}
		if r.Thread.ThreadID != "" {
			s += " · <#" + r.Thread.ThreadID + ">"
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

// StartedText links each new request's thread. Requests whose card is in the thread being
// written to (here) need no link.
func StartedText(s tools.Started, here string) string {
	var out []string
	linked := false
	for _, r := range s.Requests {
		line := "• " + escape(truncate(r.Title, 80))
		if r.Thread.ThreadID != "" && r.Thread.ThreadID != here {
			line += " → <#" + r.Thread.ThreadID + ">"
			linked = true
		}
		out = append(out, line)
	}
	if !linked {
		return "On it~ Their cards in this thread will keep you posted:\n" + strings.Join(out, "\n")
	}
	return "On it~ Follow along in the thread:\n" + strings.Join(out, "\n")
}
