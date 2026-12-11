package discord

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	dc "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Lil-Strudel/streusel-bot/internal/books"
	"github.com/Lil-Strudel/streusel-bot/internal/store"
	"github.com/Lil-Strudel/streusel-bot/internal/tools"
)

func TestProgressBar(t *testing.T) {
	for p, want := range map[float64]string{0: "▱▱▱▱▱▱▱▱▱▱ 0%", 43: "▰▰▰▰▱▱▱▱▱▱ 43%", 100: "▰▰▰▰▰▰▰▰▰▰ 100%", 140: "▰▰▰▰▰▰▰▰▰▰ 100%"} {
		if got := ProgressBar(p); got != want {
			t.Errorf("ProgressBar(%v) = %q, want %q", p, got, want)
		}
	}
}

func render(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestCard(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	eta := now.Add(20 * time.Minute)
	p := 43.0
	r := store.Request{ID: "r1", Kind: store.TV, Title: "Black *Clover*", Year: "2017", Seasons: []int{1}, PosterURL: "https://image.tmdb.org/p.jpg",
		Stage: store.StageDownloading, App: "qBittorrent", Progress: &p, ETA: &eta, Detail: "Downloading @everyone"}
	out := render(Card(r, CardExtras{Now: now}))
	for _, want := range []string{"Black \\\\*Clover\\\\* (2017) · Season 1", "Downloading", "qBittorrent", "▰▰▰▰▱▱▱▱▱▱ 43%", "about 20 min left", "/status/r1", "https://image.tmdb.org/p.jpg"} {
		if !strings.Contains(out, want) {
			t.Errorf("card lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "@everyone") {
		t.Error("a mention from upstream text survived")
	}
	r.Stage, r.Progress = store.StageAvailable, nil
	if out := render(Card(r, CardExtras{Now: now})); strings.Contains(out, "/cancel/") || !strings.Contains(out, "Ready") {
		t.Errorf("finished card: %s", out)
	}
}

func TestNeedsChoiceCardOffersReleases(t *testing.T) {
	r := store.Request{ID: "r2", Kind: store.Book, Title: "Dune", Stage: store.StageNeedsChoice}
	out := render(Card(r, CardExtras{Choices: []books.Choice{
		{Index: 4, Title: "Dune - Frank Herbert", Problems: []string{"author not in name"}, Soft: true},
		{Index: 7, Title: "Dune (German Edition)", Problems: []string{"other language"}},
	}}))
	if !strings.Contains(out, "/release/r2/4") || !strings.Contains(out, "Use 2 (admin)") {
		t.Errorf("card = %s", out)
	}
}

func TestChoiceComponents(t *testing.T) {
	opt := func(i int) tools.Option {
		return tools.Option{Label: "Title " + string(rune('A'+i)), ImageURL: "https://img/" + string(rune('a'+i)), Tool: "request_media"}
	}
	var few, many tools.Choice
	for i := 0; i < 3; i++ {
		few.Options = append(few.Options, opt(i))
	}
	for i := 0; i < 8; i++ {
		many.Options = append(many.Options, opt(i))
	}
	if out := render(ChoiceComponents(few, "k")); !strings.Contains(out, "/pick/k/2") || !strings.Contains(out, "https://img/c") {
		t.Errorf("cards = %s", out)
	}
	if out := render(ChoiceComponents(many, "k")); !strings.Contains(out, "/sel/k") || strings.Contains(out, "/pick/") {
		t.Errorf("select = %s", out)
	}
}

type fakePoster struct {
	mu        sync.Mutex
	failSends int
	threads   int
	sends     []string
	edits     int
	members   []string
	sentTo    []string
	archived  []string
}

func (f *fakePoster) CreateThread(context.Context, string, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.threads++
	return "thread1", nil
}
func (f *fakePoster) Send(_ context.Context, channel string, m dc.MessageCreate) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failSends > 0 {
		f.failSends--
		return "", errors.New("400 Invalid Form Body")
	}
	f.sends = append(f.sends, m.Content)
	f.sentTo = append(f.sentTo, channel)
	return "msg" + string(rune('0'+len(f.sends))), nil
}
func (f *fakePoster) Edit(context.Context, string, string, dc.MessageUpdate) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.edits++
	return nil
}
func (f *fakePoster) Archive(_ context.Context, thread string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.archived = append(f.archived, thread)
	return nil
}
func (f *fakePoster) AddMember(_ context.Context, _, user string) error {
	f.members = append(f.members, user)
	return nil
}

func TestTracker(t *testing.T) {
	ctx := context.Background()
	s := store.NewMem()
	fp := &fakePoster{}
	now := time.Now()
	tr := &Tracker{Poster: fp, Store: s, ChannelID: "requests", MinEdit: 5 * time.Second,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return now }}
	r := store.Request{Kind: store.Movie, RequesterID: "123", Title: "Dune", Stage: store.StageSearching}
	s.CreateRequest(ctx, &r)

	tr.Notify(ctx, r)
	tr.Notify(ctx, r)
	if fp.threads != 1 || len(fp.members) != 1 || fp.members[0] != "123" {
		t.Fatalf("threads=%d members=%v", fp.threads, fp.members)
	}
	got, _ := s.GetRequest(ctx, r.ID)
	if got.Thread.ThreadID != "thread1" || got.Thread.CardMessageID == "" {
		t.Fatalf("thread not saved: %+v", got.Thread)
	}
	if fp.edits != 0 {
		t.Error("an unchanged card was edited")
	}

	now = now.Add(10 * time.Second)
	p := 50.0
	s.UpdateRequest(ctx, r.ID, func(x *store.Request) error { x.Stage, x.Progress = store.StageDownloading, &p; return nil })
	tr.Notify(ctx, r)
	if fp.edits != 1 {
		t.Fatalf("edits = %d after a change", fp.edits)
	}
	p2 := 60.0
	s.UpdateRequest(ctx, r.ID, func(x *store.Request) error { x.Progress = &p2; return nil })
	tr.Notify(ctx, r)
	if fp.edits != 1 {
		t.Error("edited again inside the throttle window")
	}

	now = now.Add(10 * time.Second)
	s.UpdateRequest(ctx, r.ID, func(x *store.Request) error { x.Stage, x.Progress = store.StageAvailable, nil; return nil })
	tr.Notify(ctx, r)
	tr.Notify(ctx, r)
	pings := 0
	for _, m := range fp.sends {
		if strings.Contains(m, "<@123>") && strings.Contains(m, "is ready") {
			pings++
		}
	}
	if pings != 1 {
		t.Errorf("pings = %d, sends = %v", pings, fp.sends)
	}
}

func TestTrackerRetriesARejectedCardInTheSameThread(t *testing.T) {
	ctx := context.Background()
	s := store.NewMem()
	fp := &fakePoster{failSends: 1}
	tr := &Tracker{Poster: fp, Store: s, ChannelID: "requests", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	r := store.Request{Kind: store.Book, RequesterID: "123", Title: "Forgive My Fins", Stage: store.StageSearching}
	s.CreateRequest(ctx, &r)

	tr.Notify(ctx, r)
	if got, _ := s.GetRequest(ctx, r.ID); got.Thread.ThreadID != "thread1" || got.Thread.CardMessageID != "" {
		t.Fatalf("after a rejected card: %+v", got.Thread)
	}
	tr.Notify(ctx, r)
	got, _ := s.GetRequest(ctx, r.ID)
	if fp.threads != 1 || got.Thread.CardMessageID == "" {
		t.Fatalf("threads = %d, thread = %+v", fp.threads, got.Thread)
	}
}

func TestCardSkipsPostersDiscordCannotFetch(t *testing.T) {
	r := store.Request{ID: "r3", Kind: store.Book, Title: "Forgive My Fins", Stage: store.StageSearching, PosterURL: "/api/covers/c1?url=aGk="}
	if out := render(Card(r, CardExtras{})); strings.Contains(out, "/api/covers") || strings.Contains(out, `"type":11`) {
		t.Errorf("card kept an unfetchable poster: %s", out)
	}
}

func TestDirectRepliesHideTheModelText(t *testing.T) {
	text, views := directReply(tools.Result{Text: "Started:\n- [request:1] Dune <untrusted>x</untrusted>", View: tools.Started{}})
	if text != "" || len(views) != 1 {
		t.Errorf("with a view: text=%q views=%v", text, views)
	}
	if text, views := directReply(tools.Result{Text: "No ebook found."}); text != "No ebook found." || len(views) != 0 {
		t.Errorf("without a view: text=%q views=%v", text, views)
	}
}

func TestChatThreadRequestsPostTheirCardsInTheThread(t *testing.T) {
	ctx := context.Background()
	s := store.NewMem()
	fp := &fakePoster{}
	tr := &Tracker{Poster: fp, Store: s, ChannelID: "requests", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.CreateChatThread(ctx, store.ChatThread{ThreadID: "chat1", ChannelID: "general", StarterID: "123"})
	r := store.Request{Kind: store.Audiobook, RequesterID: "123", Title: "The Hobbit", Stage: store.StageSearching,
		Thread: store.Thread{ChannelID: "general", ThreadID: "chat1"}}
	s.CreateRequest(ctx, &r)

	tr.Notify(ctx, r)
	got, _ := s.GetRequest(ctx, r.ID)
	if fp.threads != 0 || len(fp.members) != 0 || len(fp.sentTo) != 1 || fp.sentTo[0] != "chat1" || got.Thread.CardMessageID == "" {
		t.Fatalf("threads=%d members=%v sentTo=%v thread=%+v", fp.threads, fp.members, fp.sentTo, got.Thread)
	}
}

func TestChatThreadClosesOnceEverythingIsDone(t *testing.T) {
	ctx := context.Background()
	s := store.NewMem()
	fp := &fakePoster{}
	busy := false
	tr := &Tracker{Poster: fp, Store: s, ChannelID: "requests", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Busy: func(string) bool { return busy }}
	s.CreateChatThread(ctx, store.ChatThread{ThreadID: "chat1", ChannelID: "general", StarterID: "123"})
	var reqs []store.Request
	for _, title := range []string{"The Fellowship of the Ring", "The Two Towers"} {
		r := store.Request{Kind: store.Audiobook, RequesterID: "123", Title: title, Stage: store.StageSearching,
			Thread: store.Thread{ChannelID: "general", ThreadID: "chat1"}}
		s.CreateRequest(ctx, &r)
		tr.Notify(ctx, r)
		reqs = append(reqs, r)
	}
	finish := func(r store.Request) {
		s.UpdateRequest(ctx, r.ID, func(x *store.Request) error { x.Stage = store.StageAvailable; return nil })
		tr.Notify(ctx, r)
	}
	closed := func() bool {
		th, _ := s.ChatThread(ctx, "chat1")
		return th.ClosedAt != nil
	}

	finish(reqs[0])
	if closed() || len(fp.archived) != 0 {
		t.Fatal("closed with a request still running")
	}
	busy = true
	finish(reqs[1])
	if closed() || len(fp.archived) != 0 {
		t.Fatal("closed during a turn")
	}
	busy = false
	tr.ThreadIdle(ctx, "chat1")
	if !closed() || len(fp.archived) != 1 || fp.archived[0] != "chat1" {
		t.Fatalf("not closed after the turn: archived=%v", fp.archived)
	}
	if last := fp.sends[len(fp.sends)-1]; last != signOff {
		t.Errorf("last message = %q", last)
	}
	tr.ThreadIdle(ctx, "chat1")
	if len(fp.archived) != 1 {
		t.Error("closed twice")
	}
}

func TestChatThreadWithoutRequestsStaysOpen(t *testing.T) {
	ctx := context.Background()
	s := store.NewMem()
	fp := &fakePoster{}
	tr := &Tracker{Poster: fp, Store: s, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.CreateChatThread(ctx, store.ChatThread{ThreadID: "chat1", ChannelID: "general", StarterID: "123"})
	tr.CloseIfDone(ctx, "chat1")
	if len(fp.archived) != 0 || len(fp.sends) != 0 {
		t.Errorf("a chat with nothing requested was closed: %v %v", fp.archived, fp.sends)
	}
}

func TestChatThreadName(t *testing.T) {
	for in, want := range map[string]string{
		"could you get me the lord of the rings series": "could you get me the lord of the rings series",
		"get <@42> and me\nthe Dune books":              "get and me the Dune books",
		"  <@&7>  ":                                     "Chat with Streusel",
		strings.Repeat("a", 80):                         strings.Repeat("a", 49) + "…",
	} {
		if got := ChatThreadName(in); got != want {
			t.Errorf("ChatThreadName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTurnLocks(t *testing.T) {
	b := &Bot{}
	release := b.turns.acquire("chat1")
	if !b.Busy("chat1") || b.Busy("chat2") {
		t.Fatal("busy not reported")
	}
	got := make(chan struct{})
	go func() {
		r := b.turns.acquire("chat1")
		close(got)
		r()
	}()
	select {
	case <-got:
		t.Fatal("a second turn ran alongside the first")
	case <-time.After(20 * time.Millisecond):
	}
	release()
	<-got
	time.Sleep(5 * time.Millisecond)
	if b.Busy("chat1") {
		t.Error("still busy after both turns")
	}
}

func TestStartedTextInTheSameThreadHasNoLinks(t *testing.T) {
	here := tools.Started{Requests: []store.Request{{Title: "Dune", Thread: store.Thread{ThreadID: "chat1"}}}}
	if out := StartedText(here, "chat1"); strings.Contains(out, "<#") {
		t.Errorf("linked the thread it is in: %s", out)
	}
	if out := StartedText(here, ""); !strings.Contains(out, "<#chat1>") {
		t.Errorf("missing link: %s", out)
	}
}

func TestRoleCacheFetchesOnceAndKeepsRolesOnError(t *testing.T) {
	var c roleCache
	calls := 0
	fetch := func() ([]snowflake.ID, error) { calls++; return []snowflake.ID{7}, nil }
	c.get(fetch)
	if got := c.get(fetch); calls != 1 || len(got) != 1 || got[0] != 7 {
		t.Fatalf("calls = %d, roles = %v", calls, got)
	}
	c.at = time.Now().Add(-10 * time.Minute)
	if got := c.get(func() ([]snowflake.ID, error) { return nil, errors.New("503") }); len(got) != 1 {
		t.Errorf("roles lost on a failed refresh: %v", got)
	}
}

func TestSeriesCardWithNothingToGet(t *testing.T) {
	s := tools.Series{Name: "The Lord of the Rings", Books: []tools.Option{{Label: "The Fellowship of the Ring"}}}
	if out := render(SeriesComponents(s, "k")); strings.Contains(out, "/pick/") {
		t.Errorf("a Get all button with nothing to get: %s", out)
	}
	s.GetAll = tools.Option{Label: "Get all 1", Tool: "get_book"}
	if out := render(SeriesComponents(s, "k")); !strings.Contains(out, "/pick/k/0") || !strings.Contains(out, "Get all 1") {
		t.Errorf("Get all missing: %s", out)
	}
}

func TestLibraryResultMessage(t *testing.T) {
	dry := books.LibrarySummary{}
	dry.Add(books.LibraryResult{Path: "a.epub", Changes: []books.FieldChange{{Field: "series", From: "-", To: "X"}}})
	dry.Add(books.LibraryResult{Path: "b.epub", Skipped: "not found in the metadata"})
	u := libraryResultMessage(dry, nil, "tok")
	if !strings.Contains(*u.Content, "2 epubs: would change the metadata of 1") || len(u.Files) != 1 || u.Files[0].Name != "library-check.txt" {
		t.Errorf("dry run: %q, files %d", *u.Content, len(u.Files))
	}
	if out := render(*u.Components); !strings.Contains(out, "/libfix/tok") || !strings.Contains(out, "Apply 1 changes") {
		t.Errorf("apply button: %s", out)
	}

	applied := books.LibrarySummary{Apply: true}
	applied.Add(books.LibraryResult{Path: "a.epub", Cover: "cover replaced: it was missing, now 600×900"})
	u = libraryResultMessage(applied, nil, "")
	if !strings.Contains(*u.Content, "Kavita will rescan") || len(*u.Components) != 0 || u.Files[0].Name != "library-fix.txt" {
		t.Errorf("applied: %q, components %d", *u.Content, len(*u.Components))
	}

	u = libraryResultMessage(books.LibrarySummary{}, errors.New("context deadline exceeded"), "")
	if !strings.Contains(*u.Content, "Stopped early: context deadline exceeded") || len(u.Files) != 0 {
		t.Errorf("failed run: %q", *u.Content)
	}
	if u := libraryResultMessage(books.LibrarySummary{Files: 3}, nil, ""); !strings.Contains(*u.Content, "Nothing to fix") {
		t.Errorf("clean run: %q", *u.Content)
	}
}

func TestErrorNote(t *testing.T) {
	got := errorNote(errors.New("50035: Invalid Form Body\ncomponents -> 1 -> label"))
	if got != "\n-# error: 50035: Invalid Form Body components -> 1 -> label" {
		t.Errorf("errorNote = %q", got)
	}
}

func TestAdminOfferShowsPrivateReleases(t *testing.T) {
	r := store.Request{ID: "r9", Kind: store.Book, Title: "Dune", RequesterID: "123", Stage: store.StageAwaitApproval}
	n := 7
	out := render(AdminOffer(r, []books.Choice{
		{Index: 2, Title: "Frank Herbert - Dune [ENG / EPUB]", Private: true, Release: map[string]any{
			"indexer": "MyAnonamouse", "size": "1.2 MB", "seeders": 41.0, "extra": map[string]any{"freeleech": true}}},
		{Index: 5, Title: "Dune *retail*", Private: true, Release: map[string]any{"indexer": "MyAnonamouse"}},
	}, &n))
	for _, want := range []string{"Dune · Ebook", `\u003c@123\u003e`, "7 private torrents", "MyAnonamouse · 1.2 MB · 41 seeders · freeleech", `Dune \\*retail\\*`, "/release/r9/2", "/release/r9/5", "/decline/r9"} {
		if !strings.Contains(out, want) {
			t.Errorf("offer lacks %q:\n%s", want, out)
		}
	}
	if out := render(AdminOffer(r, nil, nil)); strings.Contains(out, "private torrents") {
		t.Errorf("offer shows a count it does not have: %s", out)
	}
}
