package books

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/authz"
	"github.com/Lil-Strudel/streusel-bot/internal/budget"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/shelfmark"
	"github.com/Lil-Strudel/streusel-bot/internal/epub"
	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

type fakeShelfmark struct {
	search    map[string][]any
	book      map[string]any
	releases  []any
	inspect   func(payload map[string]any) map[string]any
	statuses  []shelfmark.Status
	downloads []map[string]any
	cancels   []string
	refuse    map[string]bool
	cover     []byte
	coverURLs []string
	// afterCancel replaces the scripted queue states once something is cancelled.
	afterCancel []shelfmark.Status
}

// Status serves the scripted queue states in turn, the last one repeating. The task id
// "$LAST" stands for the most recent download.
func (f *fakeShelfmark) Status(context.Context) (shelfmark.Status, error) {
	if len(f.statuses) == 0 {
		return shelfmark.Status{}, nil
	}
	st := f.statuses[0]
	if len(f.statuses) > 1 {
		f.statuses = f.statuses[1:]
	}
	out := shelfmark.Status{}
	for state, tasks := range st {
		out[state] = map[string]shelfmark.Task{}
		for id, t := range tasks {
			if id == "$LAST" && len(f.downloads) > 0 {
				id = tostring(f.downloads[len(f.downloads)-1]["source_id"])
			}
			out[state][id] = t
		}
	}
	return out, nil
}

func (f *fakeShelfmark) Search(_ context.Context, q, _ string, _ int) ([]any, error) {
	return f.search[q], nil
}

func (f *fakeShelfmark) Cover(_ context.Context, u string) ([]byte, string, error) {
	f.coverURLs = append(f.coverURLs, u)
	if f.cover == nil {
		return nil, "", errors.New("no cover")
	}
	return f.cover, "image/jpeg", nil
}

func (f *fakeShelfmark) Releases(context.Context, string, string) (map[string]any, []any, error) {
	return f.book, f.releases, nil
}

func (f *fakeShelfmark) Inspect(_ context.Context, p map[string]any) (map[string]any, error) {
	if f.inspect != nil {
		return f.inspect(p), nil
	}
	return map[string]any{"inspected": false}, nil
}

func (f *fakeShelfmark) Download(_ context.Context, p map[string]any) error {
	if f.refuse[tostring(p["source_id"])] {
		return &shelfmark.Error{Message: "Failed to queue release"}
	}
	f.downloads = append(f.downloads, p)
	return nil
}

func (f *fakeShelfmark) Cancel(_ context.Context, id string) error {
	f.cancels = append(f.cancels, id)
	if f.afterCancel != nil {
		f.statuses = f.afterCancel
	}
	return nil
}

type harness struct {
	t      *testing.T
	svc    *Service
	sm     *fakeShelfmark
	store  *store.Mem
	clock  time.Time
	alerts []string
	scans  atomic.Int32
	root   string
}

func newHarness(t *testing.T, sm *fakeShelfmark) *harness {
	h := &harness{t: t, sm: sm, store: store.NewMem(), clock: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC), root: t.TempDir()}
	h.svc = &Service{
		Shelfmark: sm, Store: h.store, Budget: budget.New(budget.DefaultConfig(), h.store),
		Kavita:      &Debouncer{Delay: 0, Fn: func() { h.scans.Add(1) }},
		LibraryRoot: h.root,
		AlertAdmin:  func(_ context.Context, s string) { h.alerts = append(h.alerts, s) },
		Log:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:         func() time.Time { return h.clock },
	}
	return h
}

func (h *harness) get(ctx context.Context, c authz.Caller, ids []string, f ContentType, lang string, ov Overrides) ([]store.Request, error) {
	res, err := h.svc.Get(ctx, c, ids, f, lang, ov)
	return res.Requests, err
}

// run drives every pending book job to completion, advancing the clock 30s per step.
func (h *harness) run() {
	h.t.Helper()
	for i := 0; i < 200; i++ {
		var next *store.Job
		for _, j := range h.store.PendingJobs() {
			if j.Kind == JobKind {
				j := j
				next = &j
				break
			}
		}
		if next == nil {
			return
		}
		res := h.svc.Handle(context.Background(), *next)
		if res.Done {
			h.store.FinishJob(context.Background(), next.ID)
		} else {
			h.store.RescheduleJob(context.Background(), next.ID, res.RunAfter, res.Payload, "")
		}
		h.clock = h.clock.Add(30 * time.Second)
	}
	h.t.Fatal("jobs did not finish")
}

func (h *harness) request(id string) store.Request {
	r, err := h.store.GetRequest(context.Background(), id)
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

var friend = authz.Caller{DiscordID: "friend", Tier: authz.Friend}

func hailMary() *fakeShelfmark {
	raw, _ := os.ReadFile("testdata/releases-hail-mary-ebook.json")
	var f struct {
		Search struct {
			Books []any `json:"books"`
		} `json:"search"`
		Releases struct {
			Book     map[string]any `json:"book"`
			Releases []any          `json:"releases"`
		} `json:"releases"`
	}
	json.Unmarshal(raw, &f)
	search := []any{
		map[string]any{"provider_id": "hc-1", "title": "Project Hail Mary", "authors": []any{"Andy Weir"}, "publish_year": 2021.0, "cover_url": "https://img/x.jpg"},
		map[string]any{"provider_id": "hc-2", "title": "Hail Mary Pass: A Football Story", "authors": []any{"Someone"}},
		map[string]any{"provider_id": "hc-3", "title": "Project Hail Mary: Summary and Analysis", "authors": []any{"Study Co"}},
	}
	f.Releases.Book["description"] = "An astronaut wakes alone."
	return &fakeShelfmark{search: map[string][]any{"Project Hail Mary": search}, book: f.Releases.Book, releases: f.Releases.Releases}
}

func writeEpub(t *testing.T, path, title, author string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	f, _ := os.Create(path)
	z := zip.NewWriter(f)
	w, _ := z.CreateHeader(&zip.FileHeader{Name: "mimetype", Method: zip.Store})
	w.Write([]byte("application/epub+zip"))
	w, _ = z.Create("META-INF/container.xml")
	w.Write([]byte(`<container><rootfiles><rootfile full-path="content.opf"/></rootfiles></container>`))
	w, _ = z.Create("content.opf")
	w.Write([]byte(`<package xmlns="http://www.idpf.org/2007/opf"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>` + title + `</dc:title>
    <dc:creator>` + author + `</dc:creator>
  </metadata><manifest/></package>`))
	z.Close()
	f.Close()
}

func TestHappyPathFixesMetadata(t *testing.T) {
	sm := hailMary()
	h := newHarness(t, sm)
	path := filepath.Join(h.root, "Andy Weir", "Project Hail Mary (2021)", "Project Hail Mary.epub")
	sm.cover = testJPEG(t, 600, 900)
	sm.inspect = func(map[string]any) map[string]any {
		return map[string]any{"inspected": true, "files": []any{map[string]any{"path": "Project Hail Mary.epub"}}, "plan": map[string]any{"is_pack": false}}
	}

	ctx := context.Background()
	res, err := h.svc.Find(ctx, FindArgs{Title: "Project Hail Mary", Format: Ebook})
	if err != nil || res.Kind != "found" || res.Book.ID != "hc-1" {
		t.Fatalf("find = %+v, %v", res, err)
	}
	reqs, err := h.get(ctx, friend, []string{"hc-1"}, Ebook, "", Overrides{})
	if err != nil || len(reqs) != 1 {
		t.Fatalf("get = %+v, %v", reqs, err)
	}
	writeEpub(t, path, "Project.Hail.Mary.2021.RETAIL", "Andy Weir")
	// The download is set up after the first queue call, so the fake's queue changes with it.
	taskID := "$LAST"
	sm.statuses = []shelfmark.Status{
		{},
		{"downloading": {taskID: {Title: "Project Hail Mary", Progress: 40}}},
		{"complete": {taskID: {Title: "Project Hail Mary", Progress: 100, DownloadPath: path}}},
	}
	h.run()

	r := h.request(reqs[0].ID)
	if r.Stage != store.StageAvailable || r.Detail != "Downloaded; metadata fixed; cover replaced (it was missing)" {
		t.Fatalf("request = %+v", r)
	}
	if c, ok, _ := epub.ReadCover(path); !ok || coverProblem(c.Data) != "" {
		t.Errorf("cover not put in: %+v", c.Name)
	}
	if len(sm.downloads) != 1 {
		t.Fatalf("downloads = %d", len(sm.downloads))
	}
	d := sm.downloads[0]
	if d["title"] != "Project Hail Mary" || d["author"] != "Andy Weir" || d["year"] != "2021" || d["content_type"] != "ebook" {
		t.Errorf("payload carries the wrong book metadata: %v", d)
	}
	opf, _ := epub.ReadOPF(path)
	rep, _ := epub.ReportOf(opf)
	if rep.Title != "Project Hail Mary" || rep.Years[0] != "2021" || !rep.HasDescription {
		t.Errorf("epub not fixed: %+v", rep)
	}
	if h.scans.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if h.scans.Load() != 1 {
		t.Errorf("kavita scans = %d", h.scans.Load())
	}
}

func TestSameTitleTwoAuthorsAsks(t *testing.T) {
	sm := &fakeShelfmark{search: map[string][]any{"Emma": {
		map[string]any{"provider_id": 1.0, "title": "Emma", "authors": []any{"Jane Austen"}},
		map[string]any{"provider_id": 2.0, "title": "Emma", "authors": []any{"Alexander McCall Smith"}},
		map[string]any{"provider_id": 3.0, "title": "Emma: A Graphic Novel", "authors": []any{"Jane Austen"}},
	}}}
	h := newHarness(t, sm)
	res, _ := h.svc.Find(context.Background(), FindArgs{Title: "Emma", Format: Ebook})
	if res.Kind != "choose" || len(res.Options) != 2 {
		t.Fatalf("res = %+v", res)
	}
	res, _ = h.svc.Find(context.Background(), FindArgs{Title: "Emma", Author: "Austen", Format: Ebook})
	if res.Kind != "found" || res.Book.ID != "1" {
		t.Fatalf("with author: %+v", res)
	}
}

func TestUnknownIDRefused(t *testing.T) {
	h := newHarness(t, &fakeShelfmark{})
	_, err := h.get(context.Background(), friend, []string{"made-up"}, Ebook, "", Overrides{})
	if !errors.Is(err, ErrUnknownBook) {
		t.Fatalf("err = %v", err)
	}
}

func TestComicGoesToSuwayomi(t *testing.T) {
	h := newHarness(t, &fakeShelfmark{})
	if res, _ := h.svc.Find(context.Background(), FindArgs{Title: "Chainsaw Man manga", Format: Ebook}); res.Kind != "comic" {
		t.Fatalf("res = %+v", res)
	}
}

func TestNoOKReleaseAsksAndGuardsPicks(t *testing.T) {
	sm := hailMary()
	var bad []any
	for _, r := range sm.releases {
		title := r.(map[string]any)["title"].(string)
		if strings.Contains(title, "German") || strings.Contains(title, "Hail Mary Pass") || title == "Project Hail Mary - Andy Weir epub" {
			bad = append(bad, r)
		}
	}
	sm.releases = bad
	h := newHarness(t, sm)
	ctx := context.Background()
	h.svc.Find(ctx, FindArgs{Title: "Project Hail Mary", Format: Ebook})
	reqs, _ := h.get(ctx, friend, []string{"hc-1"}, Ebook, "", Overrides{})
	h.run()
	r := h.request(reqs[0].ID)
	if r.Stage != store.StageNeedsChoice || len(sm.downloads) != 0 {
		t.Fatalf("request = %+v, downloads = %d", r, len(sm.downloads))
	}
	choices, err := h.svc.Choices(ctx, r.ID)
	if err != nil || len(choices) == 0 {
		t.Fatalf("choices = %v, %v", choices, err)
	}
	var hard *Choice
	for i := range choices {
		if !choices[i].Soft {
			hard = &choices[i]
		}
	}
	if hard == nil {
		t.Fatal("expected a release with a hard problem")
	}
	if err := h.svc.PickRelease(ctx, friend, r.ID, hard.Index); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("friend picked a release with %v: err = %v", hard.Problems, err)
	}
	if err := h.svc.PickRelease(ctx, authz.Caller{DiscordID: "someone", Tier: authz.Household}, r.ID, hard.Index); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("another user picked: %v", err)
	}
	admin := authz.Caller{DiscordID: "admin", Tier: authz.Admin}
	if err := h.svc.PickRelease(ctx, admin, r.ID, hard.Index); err != nil {
		t.Fatalf("admin override: %v", err)
	}
	h.sm.statuses = []shelfmark.Status{{}}
	if r := h.request(r.ID); r.Stage != store.StageSearching {
		t.Errorf("stage after pick = %s", r.Stage)
	}
	if log := h.store.AuditLog(); len(log) == 0 || log[0].Action != "pick_release" {
		t.Errorf("override not audited: %+v", log)
	}
}

func TestStuckTorrentFallsBackToUsenet(t *testing.T) {
	sm := hailMary()
	// m4b ranks above mp3, so a stuck m4b torrent is followed by the mp3 on usenet rather
	// than by the next torrent.
	sm.releases = []any{
		map[string]any{"title": "Andy Weir - Project Hail Mary m4b", "protocol": "torrent", "seeders": 50.0, "size_bytes": 5e8, "source_id": "tor"},
		map[string]any{"title": "Andy Weir - Project Hail Mary m4b", "protocol": "torrent", "seeders": 40.0, "size_bytes": 5e8, "source_id": "tor2"},
		map[string]any{"title": "Andy Weir - Project Hail Mary mp3", "protocol": "usenet", "size_bytes": 4.5e8, "source_id": "nzb"},
	}
	h := newHarness(t, sm)
	ctx := context.Background()
	h.svc.Find(ctx, FindArgs{Title: "Project Hail Mary", Format: Audiobook})
	reqs, err := h.get(ctx, friend, []string{"hc-1"}, Audiobook, "", Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	stuck := shelfmark.Status{"downloading": {"$LAST": {Title: "Project Hail Mary", Progress: 0, StatusMessage: "0 seeds"}}}
	sm.statuses = []shelfmark.Status{{}}
	for i := 0; i < 25; i++ {
		sm.statuses = append(sm.statuses, stuck)
	}
	sm.afterCancel = []shelfmark.Status{{}, {"error": {"$LAST": {Title: "Project Hail Mary", StatusMessage: "missing articles"}}}}
	h.run()
	if len(sm.cancels) != 1 || sm.cancels[0] != "tor" {
		t.Fatalf("cancels = %v", sm.cancels)
	}
	if len(sm.downloads) < 2 || sm.downloads[1]["source_id"] != "nzb" {
		t.Fatalf("second download should prefer usenet, got %v", sm.downloads)
	}
	if r := h.request(reqs[0].ID); r.Stage != store.StageFailed || !strings.Contains(r.Detail, "Gave up after 3") {
		t.Errorf("after three failed releases: %+v", r)
	}
}

func TestWrongBookIsReportedNotFixed(t *testing.T) {
	sm := hailMary()
	h := newHarness(t, sm)
	path := filepath.Join(h.root, "x", "book.epub")
	writeEpub(t, path, "The Martian", "Andy Weir")
	before, _ := os.ReadFile(path)
	ctx := context.Background()
	h.svc.Find(ctx, FindArgs{Title: "Project Hail Mary", Format: Ebook})
	reqs, _ := h.get(ctx, friend, []string{"hc-1"}, Ebook, "", Overrides{})
	sm.statuses = []shelfmark.Status{{}, {"complete": {"$LAST": {Title: "Project Hail Mary", DownloadPath: path}}}}
	h.run()
	r := h.request(reqs[0].ID)
	if r.Stage != store.StageMayBeWrong || len(h.alerts) != 1 {
		t.Fatalf("request = %+v alerts = %v", r, h.alerts)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Error("the file was changed")
	}
}

func TestPathOutsideLibraryIsNotTouched(t *testing.T) {
	sm := hailMary()
	h := newHarness(t, sm)
	outside := filepath.Join(t.TempDir(), "evil.epub")
	writeEpub(t, outside, "Project Hail Mary", "Andy Weir")
	before, _ := os.ReadFile(outside)
	ctx := context.Background()
	h.svc.Find(ctx, FindArgs{Title: "Project Hail Mary", Format: Ebook})
	reqs, _ := h.get(ctx, friend, []string{"hc-1"}, Ebook, "", Overrides{})
	sm.statuses = []shelfmark.Status{{}, {"complete": {"$LAST": {Title: "Project Hail Mary", DownloadPath: outside}}}}
	h.run()
	if r := h.request(reqs[0].ID); !strings.Contains(r.Detail, "metadata not fixed") {
		t.Fatalf("detail = %q", r.Detail)
	}
	after, _ := os.ReadFile(outside)
	if string(before) != string(after) {
		t.Error("a file outside the library was changed")
	}
}

func TestDuplicateRequestReusesExisting(t *testing.T) {
	h := newHarness(t, hailMary())
	ctx := context.Background()
	h.svc.Find(ctx, FindArgs{Title: "Project Hail Mary", Format: Ebook})
	a, _ := h.get(ctx, friend, []string{"hc-1"}, Ebook, "", Overrides{})
	b, _ := h.get(ctx, friend, []string{"hc-1"}, Ebook, "", Overrides{})
	if a[0].ID != b[0].ID {
		t.Fatal("second request started a second download")
	}
	if u, _ := h.store.GetUsage(ctx, "friend", time.Now()); u.BookJobs != 1 {
		t.Errorf("book jobs counted = %d", u.BookJobs)
	}
}

func TestSeries(t *testing.T) {
	pos := func(f float64) any { return f }
	sm := &fakeShelfmark{search: map[string][]any{"Let the Sky Fall": {
		map[string]any{"provider_id": "s2", "title": "Storm", "authors": []any{"Shannon Messenger"}, "series_name": "Sky Fall", "series_position": pos(2)},
		map[string]any{"provider_id": "s1", "title": "Let the Sky Fall", "authors": []any{"Shannon Messenger"}, "series_name": "Sky Fall", "series_position": pos(1)},
		map[string]any{"provider_id": "s15", "title": "Novella", "authors": []any{"Shannon Messenger"}, "series_name": "Sky Fall", "series_position": pos(1.5)},
		map[string]any{"provider_id": "s1b", "title": "Let the Sky Fall (Reissue)", "authors": []any{"Shannon Messenger"}, "series_name": "Sky Fall", "series_position": pos(1)},
	}}}
	h := newHarness(t, sm)
	sm.search["Sky Fall"] = sm.search["Let the Sky Fall"]
	for _, title := range []string{"Sky Fall", "Let the Sky Fall"} {
		res, _ := h.svc.Find(context.Background(), FindArgs{Title: title, Format: Ebook, Series: true})
		if res.Kind != "series" || len(res.Series) != 2 || res.Series[0].ID != "s1" || res.Series[1].ID != "s2" {
			t.Fatalf("%s: series = %+v", title, res.Series)
		}
	}
}

func TestFailedReleaseOffersTheOnesSetAside(t *testing.T) {
	sm := hailMary()
	sm.releases = []any{
		map[string]any{"title": "Andy Weir - Project Hail Mary (2021) [EPUB]", "protocol": "usenet", "size_bytes": 5e6, "source_id": "nzb"},
		map[string]any{"title": "Project Hail Mary epub", "protocol": "http", "size_bytes": 5e6, "source_id": "direct"},
	}
	failed := shelfmark.Status{"error": {"$LAST": {Title: "Project Hail Mary", StatusMessage: "Aborted, unwanted extension detected"}}}
	sm.statuses = []shelfmark.Status{{}, failed}
	h := newHarness(t, sm)
	ctx := context.Background()
	h.svc.Find(ctx, FindArgs{Title: "Project Hail Mary", Format: Ebook})
	reqs, _ := h.get(ctx, friend, []string{"hc-1"}, Ebook, "", Overrides{})
	h.run()

	r := h.request(reqs[0].ID)
	if r.Stage != store.StageNeedsChoice || !strings.Contains(r.Detail, "unwanted extension") {
		t.Fatalf("after the only safe release failed: %+v", r)
	}
	choices, _ := h.svc.Choices(ctx, r.ID)
	if len(choices) != 1 || choices[0].Release["source_id"] != "direct" || !choices[0].Soft {
		t.Fatalf("choices = %+v", choices)
	}
	if err := h.svc.PickRelease(ctx, friend, r.ID, choices[0].Index); err != nil {
		t.Fatal(err)
	}
	sm.statuses = []shelfmark.Status{{}, failed}
	h.run()
	if len(sm.downloads) != 2 || sm.downloads[1]["source_id"] != "direct" {
		t.Fatalf("downloads = %v", sm.downloads)
	}
	if r := h.request(r.ID); r.Stage != store.StageFailed || !strings.HasPrefix(r.Detail, "No more releases to try") {
		t.Errorf("with nothing left to offer: %+v", r)
	}
}
