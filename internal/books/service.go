package books

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/authz"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/shelfmark"
	"github.com/Lil-Strudel/streusel-bot/internal/epub"
	"github.com/Lil-Strudel/streusel-bot/internal/jobs"
	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

// JobKind is the job that downloads one book.
const JobKind = "book"

type Shelfmark interface {
	Status(ctx context.Context) (shelfmark.Status, error)
	Search(ctx context.Context, query, contentType string, limit int) ([]any, error)
	Releases(ctx context.Context, bookID, contentType string) (map[string]any, []any, error)
	Inspect(ctx context.Context, payload map[string]any) (map[string]any, error)
	Download(ctx context.Context, payload map[string]any) error
	Cancel(ctx context.Context, id string) error
	Cover(ctx context.Context, coverURL string) ([]byte, string, error)
}

type Scanner interface {
	Scan(ctx context.Context, libraryID int) error
}

// Budget admits new downloads against the caller's daily cap.
type Budget interface {
	ReserveBookJobs(ctx context.Context, c authz.Caller, n int) error
}

type Service struct {
	Shelfmark Shelfmark
	Store     store.Store
	Budget    Budget
	Kavita    *Debouncer
	// LibraryRoot is where epubs land, as Shelfmark reports their paths.
	LibraryRoot string
	// Notify is told about every change to a request, to update its thread card.
	Notify func(ctx context.Context, r store.Request)
	// AlertAdmin tells the admin about something that needs a person.
	AlertAdmin func(ctx context.Context, text string)
	// AskAdmin offers the admin, and only the admin, the private-tracker releases for a
	// request.
	AskAdmin func(ctx context.Context, r store.Request, choices []Choice)
	// PublicIndexers are the indexers, lowercased, whose torrents anyone may download. A
	// torrent from any other indexer is from a private tracker.
	PublicIndexers map[string]bool
	Log            *slog.Logger
	Now            func() time.Time

	// releases serialises release listings: each searches every indexer for minutes.
	releases sync.Mutex
	cache    searchCache
}

func (s *Service) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

type FindArgs struct {
	Title    string
	Author   string
	Format   ContentType
	Series   bool
	Language string
}

type FindResult struct {
	Kind    string // found, choose, not_found, series, comic
	Book    SearchBook
	Options []SearchBook
	Series  []SearchBook
	// Omnibus is a one-volume edition of the whole series, left out of Series.
	Omnibus *SearchBook
}

// Find searches by title only, so look-alikes come back too and the release check can
// reject them; then, if the right author is missing, once more with title and author.
func (s *Service) Find(ctx context.Context, a FindArgs) (FindResult, error) {
	if IsComic(a.Title) {
		return FindResult{Kind: "comic"}, nil
	}
	if a.Series {
		return s.findSeries(ctx, a)
	}
	raw, err := s.Shelfmark.Search(ctx, a.Title, string(a.Format), 10)
	if err != nil {
		return FindResult{}, err
	}
	m := MatchBook(s.cache.put(raw, a.Format), a.Title, a.Author)
	if m.Kind == NotFound && a.Author != "" {
		raw, err = s.Shelfmark.Search(ctx, a.Title+" "+a.Author, string(a.Format), 10)
		if err != nil {
			return FindResult{}, err
		}
		m = MatchBook(s.cache.put(raw, a.Format), a.Title, a.Author)
	}
	switch m.Kind {
	case Choose:
		return FindResult{Kind: "choose", Options: m.Options}, nil
	case Found:
		s.cache.others(m.Book.ID, m.Others)
		return FindResult{Kind: "found", Book: m.Book}, nil
	}
	return FindResult{Kind: "not_found"}, nil
}

// findSeries accepts the series' own name or, as people often say it, the title of its
// first book ("the Let the Sky Fall series").
func (s *Service) findSeries(ctx context.Context, a FindArgs) (FindResult, error) {
	search := func(q string) ([]SearchBook, error) {
		raw, err := s.Shelfmark.Search(ctx, q, string(a.Format), 25)
		if err != nil {
			return nil, err
		}
		return s.cache.put(raw, a.Format), nil
	}
	found, err := search(strings.TrimSpace(a.Title + " " + a.Author))
	if err != nil {
		return FindResult{}, err
	}
	books := SeriesBooks(found, a.Title, a.Author)
	if len(books) == 0 {
		if m := MatchBook(found, a.Title, a.Author); m.Kind == Found && m.Book.SeriesName != "" {
			more, err := search(strings.TrimSpace(m.Book.SeriesName + " " + a.Author))
			if err != nil {
				return FindResult{}, err
			}
			found = append(found, more...)
			books = SeriesBooks(found, m.Book.SeriesName, a.Author)
		}
	}
	if len(books) == 0 {
		return FindResult{Kind: "not_found"}, nil
	}
	books, omnibus := splitOmnibus(books, found)
	return FindResult{Kind: "series", Series: books, Omnibus: omnibus}, nil
}

func isOmnibus(b SearchBook) bool {
	return b.SeriesName != "" && strings.Join(dropArticle(words(b.Title)), " ") == strings.Join(dropArticle(words(b.SeriesName)), " ")
}

// splitOmnibus takes out a book named after its own series: metadata often lists the
// one-volume edition of the whole series as book 1. A real book at the same position among
// the search results takes its place.
func splitOmnibus(series, results []SearchBook) ([]SearchBook, *SearchBook) {
	if len(series) < 2 {
		return series, nil
	}
	var out []SearchBook
	var omnibus *SearchBook
	for _, b := range series {
		if !isOmnibus(b) {
			out = append(out, b)
			continue
		}
		o := b
		omnibus = &o
		for _, r := range results {
			if r.SeriesPosition != nil && *r.SeriesPosition == *b.SeriesPosition && r.SeriesName == b.SeriesName &&
				!isOmnibus(r) && !isExcluded(r.Title, "") && sameAuthors(r, b) {
				out = append(out, r)
				break
			}
		}
	}
	return out, omnibus
}

func sameAuthors(a, b SearchBook) bool {
	return epub.Matches(epub.Report{Title: a.Title, Authors: a.Authors}, a.Title, b.Authors)
}

type Overrides struct {
	Title    string   `json:"title,omitempty"`
	Series   string   `json:"series,omitempty"`
	Position *float64 `json:"position,omitempty"`
	Year     string   `json:"year,omitempty"`
	// Redownload fetches an ebook even though the library already has it.
	Redownload bool `json:"redownload,omitempty"`
}

// GetResult is what Get started, and which ebooks it skipped because the library has them.
type GetResult struct {
	Requests []store.Request
	Owned    []OwnedBook
}

type OwnedBook struct {
	Title string
	Path  string
}

// ErrUnknownBook means the id did not come from a recent search.
var ErrUnknownBook = errors.New("unknown book id; search for the book first")

// Get starts a download job for each book. Only ids a recent Find returned are accepted, so
// a made-up id cannot start a download.
func (s *Service) Get(ctx context.Context, c authz.Caller, ids []string, format ContentType, language string, ov Overrides) (GetResult, error) {
	if language == "" {
		language = "en"
	}
	kind := store.Book
	if format == Audiobook {
		kind = store.Audiobook
	}
	type pick struct {
		book  SearchBook
		entry cacheEntry
	}
	var picks []pick
	var existing []store.Request
	var owned []OwnedBook
	for _, id := range ids {
		e, ok := s.cache.get(id, format)
		if !ok {
			return GetResult{}, fmt.Errorf("%w: %s", ErrUnknownBook, id)
		}
		if format == Ebook && !ov.Redownload {
			if path := s.Owned(e.book); path != "" {
				owned = append(owned, OwnedBook{Title: e.book.Title, Path: path})
				continue
			}
		}
		open, err := s.Store.FindRequests(ctx, store.RequestFilter{Kind: kind, Title: e.book.Title})
		if err != nil {
			return GetResult{}, err
		}
		dup := false
		for _, r := range open {
			if r.BookID == id && !r.Stage.Done() {
				existing = append(existing, r)
				dup = true
			}
		}
		if !dup {
			picks = append(picks, pick{e.book, e})
		}
	}
	if len(picks) == 0 {
		return GetResult{Requests: existing, Owned: owned}, nil
	}
	if err := s.Budget.ReserveBookJobs(ctx, c, len(picks)); err != nil {
		return GetResult{}, err
	}
	out := existing
	for _, p := range picks {
		r := store.Request{Kind: kind, RequesterID: c.DiscordID, Title: p.book.Title, Year: p.book.Year,
			PosterURL: p.book.CoverURL, BookID: p.book.ID, Stage: StageFor("search"), App: "Shelfmark", Detail: "Looking for downloads",
			Thread: store.Thread{ChannelID: c.ThreadParentID, ThreadID: c.ThreadID}}
		if err := s.Store.CreateRequest(ctx, &r); err != nil {
			return GetResult{}, err
		}
		st := state{Step: "releases", ContentType: format, Language: language, Overrides: ov, Search: p.entry.search,
			Title: p.book.Title, Authors: p.book.Authors}
		for _, o := range p.entry.others {
			st.AltBooks = append(st.AltBooks, o.ID)
		}
		payload, _ := json.Marshal(st)
		if _, err := s.Store.EnqueueJob(ctx, store.Job{Kind: JobKind, RequestID: r.ID, Payload: payload}); err != nil {
			return GetResult{}, err
		}
		s.notify(ctx, r)
		out = append(out, r)
	}
	return GetResult{Requests: out, Owned: owned}, nil
}

// StageFor maps a job step to the stage shown on the card.
func StageFor(step string) store.Stage {
	switch step {
	case "watch":
		return store.StageDownloading
	case "finish":
		return store.StageFinishing
	}
	return store.StageSearching
}

// state is a book job's progress, kept in the job's payload between runs.
type state struct {
	Step        string           `json:"step"`
	ContentType ContentType      `json:"content_type"`
	Language    string           `json:"language"`
	Overrides   Overrides        `json:"overrides"`
	Title       string           `json:"title"`
	Authors     []string         `json:"authors"`
	Search      []any            `json:"search"`
	AltBooks    []string         `json:"alt_books,omitempty"`
	Retried     bool             `json:"retried,omitempty"`
	Book        map[string]any   `json:"book,omitempty"`
	Queue       []map[string]any `json:"queue,omitempty"`
	Failures    []string         `json:"failures,omitempty"`
	Payload     map[string]any   `json:"payload,omitempty"`
	TaskID      string           `json:"task_id,omitempty"`
	QueuedAt    time.Time        `json:"queued_at,omitempty"`
	StartedAt   time.Time        `json:"started_at,omitempty"`
	Choices     []Choice         `json:"choices,omitempty"`
	Spare       []Choice         `json:"spare,omitempty"`
	// Private holds the private-tracker releases that passed every check, for the admin.
	Private      []Choice `json:"private,omitempty"`
	StallAlerted bool     `json:"stall_alerted,omitempty"`
}

// Choice is a release offered to the user when none passed every check.
type Choice struct {
	Index    int            `json:"index"`
	Title    string         `json:"title"`
	Problems []string       `json:"problems"`
	Soft     bool           `json:"soft"`
	Private  bool           `json:"private,omitempty"`
	Release  map[string]any `json:"release"`
}

// isPrivate reports a release from a private tracker. It fails closed: a torrent from an
// indexer not listed as public is private, so a tracker added to Prowlarr later never
// reaches anyone but the admin.
func (s *Service) isPrivate(release map[string]any) bool {
	return release["protocol"] == "torrent" && !s.PublicIndexers[strings.ToLower(tostring(release["indexer"]))]
}

// releaseLabel names a release on the requester's card. A private tracker's release names
// are not shown: what such a tracker holds is not to be discussed with non-members.
func (s *Service) releaseLabel(release map[string]any) string {
	if s.isPrivate(release) {
		return "the release the admin approved"
	}
	return short(tostring(release["title"]))
}

// Handle runs one step of a book job.
func (s *Service) Handle(ctx context.Context, j store.Job) jobs.Result {
	var st state
	if err := json.Unmarshal(j.Payload, &st); err != nil {
		return jobs.Result{Done: true, Err: err}
	}
	req, err := s.Store.GetRequest(ctx, j.RequestID)
	if err != nil {
		return jobs.Result{Done: true, Err: err}
	}
	if req.Stage == store.StageCancelled {
		return jobs.Finish()
	}
	if st.StartedAt.IsZero() {
		st.StartedAt = s.now()
	}
	switch st.Step {
	case "releases":
		return s.stepReleases(ctx, req, st)
	case "inspect":
		return s.stepInspect(ctx, req, st)
	case "queue":
		return s.stepQueue(ctx, req, st)
	case "watch":
		return s.stepWatch(ctx, req, st)
	case "finish":
		return s.stepFinish(ctx, req, st)
	}
	return jobs.Result{Done: true, Err: fmt.Errorf("unknown step %q", st.Step)}
}

func (s *Service) update(ctx context.Context, id string, fn func(*store.Request)) store.Request {
	r, err := s.Store.UpdateRequest(ctx, id, func(r *store.Request) error { fn(r); return nil })
	if err != nil {
		s.Log.Error("update request", "request_id", id, "err", err)
		return r
	}
	s.notify(ctx, r)
	return r
}

func (s *Service) notify(ctx context.Context, r store.Request) {
	if s.Notify != nil {
		s.Notify(ctx, r)
	}
}

func (s *Service) fail(ctx context.Context, req store.Request, detail string) jobs.Result {
	s.update(ctx, req.ID, func(r *store.Request) { r.Stage, r.Detail, r.Progress = store.StageFailed, detail, nil })
	return jobs.Finish()
}

func (s *Service) stepReleases(ctx context.Context, req store.Request, st state) jobs.Result {
	if !s.releases.TryLock() {
		return jobs.Again(30*time.Second, st)
	}
	book, releases, err := s.Shelfmark.Releases(ctx, req.BookID, string(st.ContentType))
	s.releases.Unlock()
	var se *shelfmark.Error
	if errors.As(err, &se) && isProviderDown(se.Message) {
		s.AlertAdmin(ctx, fmt.Sprintf("Shelfmark's book database is down: %s", se.Message))
		return s.fail(ctx, req, "The book database is down; the admin has been told")
	}
	if err != nil {
		if !st.Retried {
			st.Retried = true
			s.update(ctx, req.ID, func(r *store.Request) { r.Detail = "Download search failed, trying again in a minute" })
			return jobs.Again(time.Minute, st)
		}
		return s.fail(ctx, req, "Download search failed: "+short(err.Error()))
	}
	if len(releases) == 0 {
		if len(st.AltBooks) > 0 {
			next := st.AltBooks[0]
			st.AltBooks = nil
			s.update(ctx, req.ID, func(r *store.Request) { r.BookID, r.Detail = next, "No downloads for that edition, trying another" })
			return jobs.Again(0, st)
		}
		return s.fail(ctx, req, "No downloads found")
	}
	st.Book = book
	cands := CheckReleases(st.ContentType, st.Language, book, releases, st.Search)
	if len(cands) == 0 {
		return s.fail(ctx, req, "No downloads in a usable format")
	}
	st.Queue, st.Spare, st.Private = nil, nil, nil
	for _, c := range cands {
		choice := Choice{Index: c.Index, Title: tostring(c.Release["title"]), Problems: c.Problems, Soft: c.SoftOnly(), Release: c.Release}
		switch {
		case s.isPrivate(c.Release):
			if c.OK() && len(st.Private) < 3 {
				choice.Private, choice.Soft = true, false
				st.Private = append(st.Private, choice)
			}
		case c.OK():
			st.Queue = append(st.Queue, c.Release)
		case len(st.Spare) < 3:
			st.Spare = append(st.Spare, choice)
		}
	}
	if len(st.Queue) == 0 {
		return s.outOfReleases(ctx, req, st, "No download passed every check")
	}
	st.Step = "inspect"
	return jobs.Again(0, st)
}

func isProviderDown(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "no metadata provider configured") || strings.Contains(m, "not available")
}

// outOfReleases hands the request to a person once no safe public release is left to try.
func (s *Service) outOfReleases(ctx context.Context, req store.Request, st state, detail string) jobs.Result {
	if err := s.offer(ctx, req, st, detail); err != nil {
		return jobs.Result{Done: true, Err: err}
	}
	return jobs.Finish()
}

// offer parks the request until someone picks a release. Private-tracker releases go to the
// admin first; then the releases the checks set aside go to the requester. With neither the
// request fails. Nothing is downloaded until someone picks one.
func (s *Service) offer(ctx context.Context, req store.Request, st state, detail string) error {
	stage, cardDetail := store.StageNeedsChoice, detail+"; pick one or leave it"
	switch {
	case len(st.Private) > 0:
		st.Choices, st.Private = st.Private, nil
		stage, cardDetail = store.StageAwaitApproval, "Waiting for the admin to approve a download"
	case len(st.Spare) > 0:
		st.Choices, st.Spare = st.Spare, nil
	default:
		s.fail(ctx, req, detail)
		return nil
	}
	payload, _ := json.Marshal(st)
	if _, err := s.Store.EnqueueJob(ctx, store.Job{Kind: ChoiceKind, RequestID: req.ID, Payload: payload, RunAfter: s.now().Add(365 * 24 * time.Hour)}); err != nil {
		return err
	}
	r := s.update(ctx, req.ID, func(r *store.Request) { r.Stage, r.Detail = stage, cardDetail })
	if stage == store.StageAwaitApproval && s.AskAdmin != nil {
		s.AskAdmin(ctx, r, st.Choices)
	}
	return nil
}

// ChoiceKind parks a job's state while it waits for someone to pick a release. It never runs
// on its own; PickRelease consumes it.
const ChoiceKind = "book_choice"

// Choices returns the releases waiting for the requester's pick on a request. Releases
// waiting for the admin are never among them.
func (s *Service) Choices(ctx context.Context, requestID string) ([]Choice, error) {
	st, _, err := s.parked(ctx, requestID)
	var out []Choice
	for _, c := range st.Choices {
		if !c.Private {
			out = append(out, c)
		}
	}
	return out, err
}

func (s *Service) parked(ctx context.Context, requestID string) (state, store.Job, error) {
	j, err := s.Store.PendingJob(ctx, ChoiceKind, requestID)
	if errors.Is(err, store.ErrNotFound) {
		return state{}, store.Job{}, fmt.Errorf("nothing is waiting for a pick on that request")
	}
	if err != nil {
		return state{}, store.Job{}, err
	}
	var st state
	return st, j, json.Unmarshal(j.Payload, &st)
}

// PickRelease resumes a parked job with the release the user chose. Releases with only soft
// problems may be picked by the requester; anything else, and every private-tracker
// release, needs the admin.
func (s *Service) PickRelease(ctx context.Context, c authz.Caller, requestID string, index int) error {
	req, err := s.Store.GetRequest(ctx, requestID)
	if err != nil {
		return err
	}
	if req.RequesterID != c.DiscordID && c.Tier != authz.Admin {
		return &authz.DeniedError{Tool: "pick_release", Have: c.Tier, Need: authz.Admin}
	}
	st, parked, err := s.parked(ctx, requestID)
	if err != nil {
		return err
	}
	var choice *Choice
	var rest []Choice
	for i := range st.Choices {
		if st.Choices[i].Index == index {
			choice = &st.Choices[i]
		} else {
			rest = append(rest, st.Choices[i])
		}
	}
	if choice == nil {
		return fmt.Errorf("that release is no longer offered")
	}
	if (choice.Private || !choice.Soft) && c.Tier != authz.Admin {
		return &authz.DeniedError{Tool: "pick_release", Have: c.Tier, Need: authz.Admin}
	}
	s.Store.Audit(ctx, store.AuditEntry{Actor: c.DiscordID, Action: "pick_release", Target: requestID,
		Result: fmt.Sprintf("%s (%s)", choice.Title, strings.Join(choice.Problems, "; "))})
	if choice.Private {
		st.Private = rest
	} else {
		st.Spare = rest
	}
	st.Queue, st.Choices, st.Step = []map[string]any{choice.Release}, nil, "inspect"
	if err := s.Store.FinishJob(ctx, parked.ID); err != nil {
		return err
	}
	payload, _ := json.Marshal(st)
	if _, err := s.Store.EnqueueJob(ctx, store.Job{Kind: JobKind, RequestID: requestID, Payload: payload}); err != nil {
		return err
	}
	s.update(ctx, requestID, func(r *store.Request) {
		r.Stage, r.Detail = store.StageSearching, "Checking "+s.releaseLabel(choice.Release)
	})
	return nil
}

// DeclinePrivate turns down the private-tracker releases offered to the admin. The request
// moves on to the releases set aside for the requester, or fails.
func (s *Service) DeclinePrivate(ctx context.Context, c authz.Caller, requestID string) error {
	if c.Tier != authz.Admin {
		return &authz.DeniedError{Tool: "decline_private", Have: c.Tier, Need: authz.Admin}
	}
	req, err := s.Store.GetRequest(ctx, requestID)
	if err != nil {
		return err
	}
	st, parked, err := s.parked(ctx, requestID)
	if err != nil {
		return err
	}
	if len(st.Choices) == 0 || !st.Choices[0].Private {
		return fmt.Errorf("nothing is waiting for the admin on that request")
	}
	s.Store.Audit(ctx, store.AuditEntry{Actor: c.DiscordID, Action: "decline_private", Target: requestID})
	if err := s.Store.FinishJob(ctx, parked.ID); err != nil {
		return err
	}
	st.Choices = nil
	return s.offer(ctx, req, st, "No download passed every check")
}

// buildPayload copies the book's own metadata onto the release. Shelfmark names the library
// folder from it, so a release sent on its own is filed in the wrong place.
func buildPayload(st state, release map[string]any) map[string]any {
	p := map[string]any{}
	for k, v := range release {
		p[k] = v
	}
	b := st.Book
	var year any
	if y := b["publish_year"]; truthy(y) {
		year = tostring(y)
	}
	p["title"] = b["title"]
	p["author"] = strings.Join(strs(b["authors"]), ", ")
	p["year"] = year
	p["series_name"] = b["series_name"]
	p["series_position"] = b["series_position"]
	p["subtitle"] = b["subtitle"]
	p["preview"] = b["cover_url"]
	p["content_type"] = string(st.ContentType)
	return p
}

func (s *Service) nextRelease(ctx context.Context, req store.Request, st state, why string) jobs.Result {
	if len(st.Queue) > 0 {
		st.Queue = st.Queue[1:]
	}
	if why != "" {
		st.Failures = append(st.Failures, why)
	}
	if len(st.Failures) >= 3 {
		return s.fail(ctx, req, "Gave up after 3 releases failed: "+short(strings.Join(st.Failures, "; ")))
	}
	if len(st.Queue) == 0 {
		detail := "No more releases to try"
		if len(st.Failures) > 0 {
			detail += ": " + short(strings.Join(st.Failures, "; "))
		}
		return s.outOfReleases(ctx, req, st, detail)
	}
	st.Step, st.Payload, st.TaskID = "inspect", nil, ""
	return jobs.Again(0, st)
}

func (s *Service) stepInspect(ctx context.Context, req store.Request, st state) jobs.Result {
	if len(st.Queue) == 0 {
		return s.fail(ctx, req, "No more releases to try")
	}
	payload := buildPayload(st, st.Queue[0])
	s.update(ctx, req.ID, func(r *store.Request) { r.Detail = "Checking " + short(tostring(payload["title"])) })
	res, err := s.Shelfmark.Inspect(ctx, payload)
	if err != nil {
		return jobs.Retry(time.Minute, err)
	}
	switch verdict := InspectProblems(st.ContentType, res); verdict {
	case "OK", "UNCHECKED":
		st.Payload, st.Step = payload, "queue"
		return jobs.Again(0, st)
	default:
		if len(st.Queue) > 0 {
			st.Queue = st.Queue[1:]
		}
		if len(st.Queue) == 0 {
			return s.outOfReleases(ctx, req, st, "Every release failed the content check: "+short(verdict))
		}
		return jobs.Again(0, st)
	}
}

func (s *Service) stepQueue(ctx context.Context, req store.Request, st state) jobs.Result {
	status, err := s.Shelfmark.Status(ctx)
	if err != nil {
		return jobs.Retry(time.Minute, err)
	}
	title := tostring(st.Payload["title"])
	if status.Active(title) {
		for state, tasks := range status {
			for id, t := range tasks {
				if t.Title == title && state != "error" && state != "cancelled" {
					st.TaskID, st.Step, st.QueuedAt = id, "watch", s.now()
					s.update(ctx, req.ID, func(r *store.Request) {
						r.ShelfmarkTaskID, r.Stage, r.Detail = id, store.StageDownloading, "Already in Shelfmark's queue"
					})
					return jobs.Again(0, st)
				}
			}
		}
	}
	if err := s.Shelfmark.Download(ctx, st.Payload); err != nil {
		var se *shelfmark.Error
		if errors.As(err, &se) {
			return s.nextRelease(ctx, req, st, "Shelfmark refused a release: "+se.Message)
		}
		return jobs.Retry(time.Minute, err)
	}
	id := tostring(st.Payload["source_id"])
	st.TaskID, st.Step, st.QueuedAt = id, "watch", s.now()
	s.Store.Audit(ctx, store.AuditEntry{Actor: req.RequesterID, Action: "queue_book", Target: req.ID, Result: tostring(st.Payload["title"])})
	s.update(ctx, req.ID, func(r *store.Request) {
		r.ShelfmarkTaskID, r.Stage, r.Detail = id, store.StageDownloading, "Queued "+s.releaseLabel(st.Queue[0])
	})
	return jobs.Again(30*time.Second, st)
}

func (s *Service) stepWatch(ctx context.Context, req store.Request, st state) jobs.Result {
	status, err := s.Shelfmark.Status(ctx)
	if err != nil {
		return jobs.Retry(time.Minute, err)
	}
	state, task, ok := status.Find(st.TaskID)
	if !ok {
		return s.fail(ctx, req, "The download disappeared from Shelfmark's queue")
	}
	switch state {
	case "queued", "resolving", "locating", "downloading":
		waited := s.now().Sub(st.QueuedAt)
		// The seeder count in the release list comes from the indexer and is often stale.
		stuck := state == "downloading" && task.Progress == 0 && strings.Contains(task.StatusMessage, "0 seeds") && waited > 10*time.Minute
		// A private tracker counts an abandoned torrent against the member, so the admin
		// decides what happens to one instead.
		if stuck && s.isPrivate(st.Queue[0]) {
			if !st.StallAlerted && s.AlertAdmin != nil {
				s.AlertAdmin(ctx, fmt.Sprintf("%s: the private-tracker torrent you approved has had no seeds for 10 minutes. Streusel will not cancel it or try another torrent by itself; a reseed request on the tracker may help.", req.Title))
			}
			st.StallAlerted = true
		} else if stuck {
			if err := s.Shelfmark.Cancel(ctx, st.TaskID); err != nil {
				return jobs.Retry(time.Minute, err)
			}
			st.Queue = preferNonTorrent(st.Queue)
			return s.nextRelease(ctx, req, st, "torrent stuck at 0 seeds")
		}
		if waited > 48*time.Hour {
			s.update(ctx, req.ID, func(r *store.Request) {
				r.Stage, r.Detail = store.StageStillWatching, fmt.Sprintf("Still downloading after two days (%.0f%%)", task.Progress)
			})
			return jobs.Finish()
		}
		p := task.Progress
		s.update(ctx, req.ID, func(r *store.Request) {
			r.Stage, r.Progress, r.App = store.StageDownloading, &p, "Shelfmark"
			r.Detail = strings.ToUpper(state[:1]) + state[1:]
			if task.StatusMessage != "" {
				r.Detail += ": " + short(task.StatusMessage)
			}
		})
		return jobs.Again(30*time.Second, st)
	case "complete":
		st.Step = "finish"
		st.Payload["download_path"] = task.DownloadPath
		return jobs.Again(0, st)
	case "error":
		return s.nextRelease(ctx, req, st, short(task.StatusMessage))
	case "cancelled":
		s.update(ctx, req.ID, func(r *store.Request) { r.Stage, r.Detail = store.StageCancelled, "Someone cancelled the download" })
		return jobs.Finish()
	}
	return jobs.Again(30*time.Second, st)
}

func preferNonTorrent(q []map[string]any) []map[string]any {
	if len(q) == 0 {
		return q
	}
	head, rest := q[0], q[1:]
	var other, torrents []map[string]any
	for _, r := range rest {
		if r["protocol"] == "torrent" {
			torrents = append(torrents, r)
		} else {
			other = append(other, r)
		}
	}
	return append(append([]map[string]any{head}, other...), torrents...)
}

// libraryPath accepts only a file inside the library root, after resolving symlinks.
func (s *Service) libraryPath(p string) (string, error) {
	root, err := filepath.EvalSymlinks(s.LibraryRoot)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(p))
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(real, root+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is outside the library", p)
	}
	return real, nil
}

// stepFinish checks and fixes an epub every time: Kavita reads title, author and series from
// inside the file, and downloads often carry junk there.
func (s *Service) stepFinish(ctx context.Context, req store.Request, st state) jobs.Result {
	path := tostring(st.Payload["download_path"])
	if !strings.HasSuffix(strings.ToLower(path), ".epub") {
		s.complete(ctx, req, "Downloaded")
		return jobs.Finish()
	}
	real, err := s.libraryPath(path)
	if err != nil {
		s.Log.Warn("epub not fixed", "request_id", req.ID, "path", path, "err", err)
		s.complete(ctx, req, "Downloaded; metadata not fixed (file not reachable)")
		return jobs.Finish()
	}
	opf, err := epub.ReadOPF(real)
	var report epub.Report
	if err == nil {
		report, err = epub.ReportOf(opf)
	}
	if err != nil {
		s.complete(ctx, req, "Downloaded; could not check the file")
		return jobs.Finish()
	}
	matches := epub.Matches(report, st.Title, st.Authors)
	swapped := !matches && epub.MatchesSwapped(report, st.Title, st.Authors)
	otherTitle := !matches && !swapped && s.sameBookOtherTitle(ctx, req, report, st)
	if !matches && !swapped && !otherTitle {
		msg := fmt.Sprintf("This may be the wrong book: the file says %q by %s. It is at %s.", report.Title, strings.Join(report.Authors, ", "), path)
		s.update(ctx, req.ID, func(r *store.Request) { r.Stage, r.Detail, r.Progress = store.StageMayBeWrong, msg, nil })
		if s.AlertAdmin != nil {
			s.AlertAdmin(ctx, fmt.Sprintf("%s (requested by <@%s>)", msg, req.RequesterID))
		}
		return jobs.Finish()
	}
	cur := report
	if swapped {
		cur.Title, cur.Authors = "", nil
	}
	meta := reconcile(cur, metaFor(st))
	if _, err := epub.Fix(real, meta); err != nil {
		s.complete(ctx, req, "Downloaded; metadata not fixed: "+short(err.Error()))
		return jobs.Finish()
	}
	note := s.checkCover(ctx, req, real, st)
	switch {
	case swapped:
		note = "; its title and author were swapped" + note
	case otherTitle:
		note = fmt.Sprintf("; the file called it %q", short(report.Title)) + note
	}
	if s.Kavita != nil {
		s.Kavita.Trigger()
	}
	s.complete(ctx, req, "Downloaded; metadata fixed"+note)
	return jobs.Finish()
}

// sameBookOtherTitle reports a file that names the requested book by another of its titles,
// such as a US edition's: searching the file's own title finds the same book.
func (s *Service) sameBookOtherTitle(ctx context.Context, req store.Request, report epub.Report, st state) bool {
	want := SearchBook{ID: req.BookID, Authors: st.Authors, SeriesName: str(st.Book["series_name"])}
	if p, ok := num(st.Book["series_position"]); ok {
		want.SeriesPosition = &p
	}
	if report.Title == "" || !epub.Matches(epub.Report{Title: report.Title, Authors: report.Authors}, report.Title, want.Authors) {
		return false
	}
	raw, err := s.Shelfmark.Search(ctx, report.Title, string(st.ContentType), 10)
	if err != nil {
		s.Log.Warn("search the file's own title", "request_id", req.ID, "err", err)
		return false
	}
	var found []SearchBook
	for _, v := range raw {
		found = append(found, ParseSearchBook(v))
	}
	return sameBookIn(found, want)
}

// sameBookIn reports whether a search found want, by the same author: the same id, or the
// same place in the same series.
func sameBookIn(results []SearchBook, want SearchBook) bool {
	for _, b := range results {
		if !epub.Matches(epub.Report{Title: b.Title, Authors: b.Authors}, b.Title, want.Authors) {
			continue
		}
		if b.ID != "" && b.ID == want.ID {
			return true
		}
		if want.SeriesName != "" && want.SeriesPosition != nil && b.SeriesName == want.SeriesName &&
			b.SeriesPosition != nil && *b.SeriesPosition == *want.SeriesPosition {
			return true
		}
	}
	return false
}

// checkCover keeps a good embedded cover and otherwise puts in the metadata cover. It
// returns a note for the card, or "".
func (s *Service) checkCover(ctx context.Context, req store.Request, file string, st state) string {
	return s.fixCover(ctx, req.ID, file, str(st.Book["cover_url"]), true).note()
}

// coverResult is what fixCover found and did.
type coverResult struct {
	problem  string // what was wrong with the declared cover, or "" when it is fine
	replaced string // the size of the cover put in, or that would be with apply off
	fromBook bool   // the new cover was already inside the book, just not declared
	kept     string // why the cover stayed despite its problem
}

func (c coverResult) note() string {
	switch {
	case c.problem == "":
		return ""
	case c.fromBook:
		return "; cover fixed (it was " + c.problem + "; now the book's own)"
	case c.replaced != "":
		return "; cover replaced (it was " + c.problem + ")"
	}
	return "; cover " + c.problem + " and " + c.kept
}

// fixCover makes sure the cover the epub declares, which is what Kavita shows, is a good
// one. Packages often declare the wrong picture, such as the imprint's logo, while the real
// cover sits beside it, so the book's own images come first; otherwise the metadata cover,
// fetched through Shelfmark's cover cache, goes in when it is better. With apply off it
// changes nothing and reports what it would do.
func (s *Service) fixCover(ctx context.Context, logID, file, coverURL string, apply bool) coverResult {
	covers, err := epub.Covers(file)
	if err != nil {
		s.Log.Warn("read covers", "id", logID, "err", err)
		return coverResult{}
	}
	var declared *epub.Cover
	if len(covers) > 0 && covers[0].Declared {
		declared = &covers[0]
	}
	var cur []byte
	if declared != nil {
		cur = declared.Data
	}
	r := coverResult{problem: coverProblem(cur)}
	if r.problem == "" {
		return r
	}

	var inBook *epub.Cover
	for i := range covers {
		c := &covers[i]
		if !c.Declared && betterCover(cur, c.Data) && (inBook == nil || betterCover(inBook.Data, c.Data)) {
			inBook = c
		}
	}
	if inBook == nil || coverProblem(inBook.Data) != "" {
		base := cur
		if inBook != nil {
			base = inBook.Data
		}
		data, why := s.metadataCover(ctx, logID, coverURL)
		switch {
		case data != nil && betterCover(base, data):
			if apply {
				if err := s.putCover(file, declared, data); err != nil {
					s.Log.Warn("replace cover", "id", logID, "err", err)
					r.kept = "replacing it failed"
					return r
				}
			}
			w, h, _ := coverSize(data)
			r.replaced = fmt.Sprintf("%d×%d", w, h)
			return r
		case data != nil:
			why = "the metadata cover is " + coverProblem(data)
		}
		r.kept = why
	}
	if inBook != nil {
		if apply {
			if err := epub.UseCover(file, inBook.ID); err != nil {
				s.Log.Warn("declare the book's own cover", "id", logID, "err", err)
				r.kept = "declaring the book's own cover failed"
				return r
			}
		}
		w, h, _ := coverSize(inBook.Data)
		r.replaced, r.fromBook, r.kept = fmt.Sprintf("%d×%d", w, h), true, ""
	}
	return r
}

func (s *Service) metadataCover(ctx context.Context, logID, coverURL string) ([]byte, string) {
	if coverURL == "" {
		return nil, "the metadata has none"
	}
	data, _, err := s.Shelfmark.Cover(ctx, coverURL)
	if err != nil {
		s.Log.Warn("fetch metadata cover", "id", logID, "err", err)
		return nil, "the metadata cover could not be fetched"
	}
	return data, ""
}

// putCover writes a metadata cover. A declared cover that is a real but small cover of the
// same type is overwritten, so the cover page shows the new one too; anything else, such as
// a logo declared by mistake, stays and the new image is added beside it.
func (s *Service) putCover(file string, declared *epub.Cover, data []byte) error {
	mediaType := imageType(data)
	if declared != nil && declared.MediaType == mediaType {
		if w, h, ok := coverSize(declared.Data); ok && coverShaped(w, h) {
			return epub.ReplaceCoverImage(file, declared.Name, data)
		}
	}
	return epub.AddCover(file, data, mediaType)
}

func metaFor(st state) epub.Meta {
	b := st.Book
	m := epub.Meta{
		Title:       tostring(orElse(b["title"], st.Title)),
		Authors:     strs(b["authors"]),
		Series:      str(b["series_name"]),
		Description: str(b["description"]),
		Language:    st.Language,
	}
	if p, ok := num(b["series_position"]); ok {
		m.Position = &p
	}
	if y := b["publish_year"]; truthy(y) {
		m.Year = tostring(y)
	}
	o := st.Overrides
	if o.Title != "" {
		m.Title = o.Title
	}
	if o.Series != "" {
		m.Series = o.Series
	}
	if o.Position != nil {
		m.Position = o.Position
	}
	if o.Year != "" {
		m.Year = o.Year
	}
	return m
}

func (s *Service) complete(ctx context.Context, req store.Request, detail string) {
	s.update(ctx, req.ID, func(r *store.Request) {
		hundred := 100.0
		r.Stage, r.Detail, r.Progress, r.App = store.StageAvailable, detail, &hundred, "Shelfmark"
	})
}

// Cancel stops a book download.
func (s *Service) Cancel(ctx context.Context, req store.Request) error {
	if req.ShelfmarkTaskID != "" {
		if err := s.Shelfmark.Cancel(ctx, req.ShelfmarkTaskID); err != nil {
			return err
		}
	}
	s.update(ctx, req.ID, func(r *store.Request) { r.Stage, r.Detail = store.StageCancelled, "Cancelled by the admin" })
	return nil
}

func short(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 160 {
		return s[:157] + "…"
	}
	return s
}

// Debouncer runs fn once after the last Trigger within Delay, so several books finishing
// together share one Kavita scan.
type Debouncer struct {
	Delay time.Duration
	Fn    func()
	mu    sync.Mutex
	timer *time.Timer
}

func (d *Debouncer) Trigger() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.timer != nil {
		d.timer.Stop()
	}
	d.timer = time.AfterFunc(d.Delay, d.Fn)
}

// searchCache remembers recent search results so get_book accepts only ids that a search
// returned, and so the release check has the look-alike titles of that search.
type searchCache struct {
	mu      sync.Mutex
	entries map[string]cacheEntry
}

type cacheEntry struct {
	book   SearchBook
	search []any
	others []SearchBook
	format ContentType
	at     time.Time
}

func (c *searchCache) put(raw []any, format ContentType) []SearchBook {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]cacheEntry{}
	}
	now := time.Now()
	for k, e := range c.entries {
		if now.Sub(e.at) > 6*time.Hour {
			delete(c.entries, k)
		}
	}
	var books []SearchBook
	for _, v := range raw {
		b := ParseSearchBook(v)
		if b.ID == "" {
			continue
		}
		books = append(books, b)
		c.entries[string(format)+"|"+b.ID] = cacheEntry{book: b, search: raw, format: format, at: now}
	}
	return books
}

func (c *searchCache) others(id string, others []SearchBook) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.entries {
		if e.book.ID == id {
			e.others = others
			c.entries[k] = e
		}
	}
}

func (c *searchCache) get(id string, format ContentType) (cacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[string(format)+"|"+id]
	return e, ok
}
