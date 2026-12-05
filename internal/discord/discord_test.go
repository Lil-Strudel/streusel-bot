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
}

func (f *fakePoster) CreateThread(context.Context, string, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.threads++
	return "thread1", nil
}
func (f *fakePoster) Send(_ context.Context, _ string, m dc.MessageCreate) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failSends > 0 {
		f.failSends--
		return "", errors.New("400 Invalid Form Body")
	}
	f.sends = append(f.sends, m.Content)
	return "msg" + string(rune('0'+len(f.sends))), nil
}
func (f *fakePoster) Edit(context.Context, string, string, dc.MessageUpdate) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.edits++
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
