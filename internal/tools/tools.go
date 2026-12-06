package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/Lil-Strudel/streusel-bot/internal/authz"
	"github.com/Lil-Strudel/streusel-bot/internal/books"
	"github.com/Lil-Strudel/streusel-bot/internal/media"
	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

type MediaService interface {
	Search(ctx context.Context, query, kind, year string) ([]media.Candidate, error)
	Request(ctx context.Context, c authz.Caller, tmdbID int, kind store.Kind, want media.Seasons) (store.Request, error)
	Status(ctx context.Context, r store.Request) (media.Report, error)
	Cancel(ctx context.Context, r store.Request) error
	BlocklistAndSearch(ctx context.Context, r store.Request) (string, error)
	SearchAgain(ctx context.Context, r store.Request) (string, error)
}

type BookService interface {
	Find(ctx context.Context, a books.FindArgs) (books.FindResult, error)
	Get(ctx context.Context, c authz.Caller, ids []string, format books.ContentType, language string, ov books.Overrides) (books.GetResult, error)
	// Owned returns where the library already has an ebook, or "".
	Owned(b books.SearchBook) string
	Cancel(ctx context.Context, r store.Request) error
}

type Deps struct {
	Media   MediaService
	Books   BookService
	Store   store.Store
	Confirm *authz.Confirmations
}

// All returns the v1 tools.
func All(d Deps) []Tool {
	return []Tool{
		findMedia{d}, requestMedia{d}, findBook{d}, getBook{d}, mediaStatus{d}, myRequests{d}, adminAction{d},
	}
}

func decode(raw json.RawMessage, v any) error {
	if err := json.Unmarshal(raw, v); err != nil {
		return &ValidationError{err.Error()}
	}
	return nil
}

var (
	yearRe = regexp.MustCompile(`^(19|20)\d\d$`)
	langRe = regexp.MustCompile(`^[a-z]{2}$`)
)

func describe(r store.Request) string {
	s := fmt.Sprintf("[request:%s] %s", r.ID, clean(r.Title, 80))
	if r.Year != "" {
		s += " (" + r.Year + ")"
	}
	if r.Kind == store.TV && len(r.Seasons) > 0 {
		s += " season " + joinInts(r.Seasons)
	}
	s += " · " + string(r.Stage)
	if r.Progress != nil && r.Stage == store.StageDownloading {
		s += fmt.Sprintf(" %.0f%%", *r.Progress)
	}
	if r.Detail != "" {
		s += " · " + Untrusted(r.Detail)
	}
	return s
}

func joinInts(ns []int) string {
	var parts []string
	for _, n := range ns {
		parts = append(parts, fmt.Sprint(n))
	}
	return strings.Join(parts, ", ")
}

// find_media

type findMedia struct{ Deps }

func (findMedia) Name() string { return "find_media" }
func (findMedia) Description() string {
	return `Search for a TV show or movie to request. Returns up to 5 matches with their tmdb ids. Example: {"query": "Black Clover", "kind": "tv"}`
}
func (findMedia) Schema() string {
	return `{"type":"object","properties":{
		"query":{"type":"string","description":"The title only, e.g. Black Clover"},
		"kind":{"type":"string","enum":["tv","movie","any"]},
		"year":{"type":"string","description":"Four-digit year, only if the user gave one"}},
		"required":["query","kind"],"additionalProperties":false}`
}

func (t findMedia) Run(ctx context.Context, c Call) (Result, error) {
	var a struct{ Query, Kind, Year string }
	if err := decode(c.Args, &a); err != nil {
		return Result{}, err
	}
	a.Query = strings.TrimSpace(a.Query)
	if a.Query == "" || len(a.Query) > 200 {
		return Result{}, &ValidationError{"query must be 1 to 200 characters"}
	}
	if a.Year != "" && !yearRe.MatchString(a.Year) {
		return Result{}, &ValidationError{"year must look like 2017"}
	}
	found, err := t.Media.Search(ctx, a.Query, a.Kind, a.Year)
	if err != nil {
		return Result{}, err
	}
	if len(found) == 0 {
		return Result{Text: fmt.Sprintf("No TV show or movie matches %q.", clean(a.Query, 80))}, nil
	}
	var lines []string
	choice := Choice{Prompt: "Which one do you mean?"}
	for _, m := range found {
		line := fmt.Sprintf("- [tmdb:%d] %s (%s) · %s", m.TmdbID, clean(m.Title, 80), m.Year, m.Kind)
		if m.Library != "" {
			line += " · " + m.Library
		}
		lines = append(lines, line)
		desc := string(m.Kind)
		if m.Library != "" {
			desc += " · " + m.Library
		}
		choice.Options = append(choice.Options, Option{
			Label: fmt.Sprintf("%s (%s)", m.Title, m.Year), Description: desc, ImageURL: m.PosterURL,
			Tool: "request_media", Args: args(map[string]any{"tmdb_id": m.TmdbID, "kind": m.Kind, "seasons": "first"}),
		})
	}
	if len(found) == 1 {
		choice.Prompt = "Is this the one?"
	}
	return Result{Text: strings.Join(lines, "\n") + "\nThe user sees these as cards and can pick one. If exactly one matches what they asked for, call request_media.", View: choice}, nil
}

// request_media

type requestMedia struct{ Deps }

func (requestMedia) Name() string { return "request_media" }
func (requestMedia) Description() string {
	return `Request a TV show or movie through Seerr for the user. Use a tmdb id from find_media. For TV, say which seasons. Example: {"tmdb_id": 73223, "kind": "tv", "seasons": "first"}`
}
func (requestMedia) Schema() string {
	return `{"type":"object","properties":{
		"tmdb_id":{"type":"integer"},
		"kind":{"type":"string","enum":["tv","movie"]},
		"seasons":{"type":"string","enum":["first","latest","all","list"],"description":"TV only. Use list with season_numbers for specific seasons"},
		"season_numbers":{"type":"array","items":{"type":"integer"}}},
		"required":["tmdb_id","kind"],"additionalProperties":false}`
}

func (t requestMedia) Run(ctx context.Context, c Call) (Result, error) {
	var a struct {
		TmdbID        int    `json:"tmdb_id"`
		Kind          string `json:"kind"`
		Seasons       string `json:"seasons"`
		SeasonNumbers []int  `json:"season_numbers"`
	}
	if err := decode(c.Args, &a); err != nil {
		return Result{}, err
	}
	if a.TmdbID <= 0 {
		return Result{}, &ValidationError{"tmdb_id must be a positive id from find_media"}
	}
	if a.Seasons == "list" && len(a.SeasonNumbers) == 0 {
		return Result{}, &ValidationError{"seasons is list but season_numbers is empty"}
	}
	r, err := t.Media.Request(ctx, c.Caller, a.TmdbID, store.Kind(a.Kind), media.Seasons{Which: a.Seasons, List: a.SeasonNumbers})
	if err != nil {
		return Result{}, err
	}
	return Result{
		Text: "Requested. " + describe(r) + "\n" + progressNote(c),
		View: Started{Requests: []store.Request{r}},
	}, nil
}

// find_book

type findBook struct{ Deps }

func (findBook) Name() string { return "find_book" }
func (findBook) Description() string {
	return `Find an ebook or audiobook, or every book of a series. Ask the user first if you can't tell which format they want. Example: {"title": "Project Hail Mary", "format": "ebook", "scope": "book"}`
}
func (findBook) Schema() string {
	return `{"type":"object","properties":{
		"title":{"type":"string","description":"Book title, or the series name when scope is series"},
		"author":{"type":"string","description":"Only if the user named one"},
		"format":{"type":"string","enum":["ebook","audiobook"]},
		"scope":{"type":"string","enum":["book","series"]},
		"language":{"type":"string","description":"Two-letter code, only if not English, e.g. de"}},
		"required":["title","format","scope"],"additionalProperties":false}`
}

func (t findBook) Run(ctx context.Context, c Call) (Result, error) {
	var a struct{ Title, Author, Format, Scope, Language string }
	if err := decode(c.Args, &a); err != nil {
		return Result{}, err
	}
	a.Title = strings.TrimSpace(a.Title)
	if a.Title == "" || len(a.Title) > 200 || len(a.Author) > 120 {
		return Result{}, &ValidationError{"title must be 1 to 200 characters"}
	}
	if a.Language != "" && !langRe.MatchString(a.Language) {
		return Result{}, &ValidationError{"language must be a two-letter code such as de"}
	}
	format := books.ContentType(a.Format)
	res, err := t.Books.Find(ctx, books.FindArgs{Title: a.Title, Author: a.Author, Format: format, Series: a.Scope == "series", Language: a.Language})
	if err != nil {
		return Result{}, err
	}
	owned := func(b books.SearchBook) bool { return format == books.Ebook && t.Books.Owned(b) != "" }
	get := func(ids ...string) json.RawMessage {
		m := map[string]any{"book_ids": ids, "format": a.Format}
		if a.Language != "" {
			m["language"] = a.Language
		}
		return args(m)
	}
	option := func(b books.SearchBook) Option {
		label := b.Title
		if b.Year != "" {
			label += " (" + b.Year + ")"
		}
		return Option{Label: label, Description: b.Author(), ImageURL: b.CoverURL, Tool: "get_book", Args: get(b.ID)}
	}
	line := func(b books.SearchBook) string {
		s := fmt.Sprintf("- [book:%s] %s by %s", b.ID, clean(b.Title, 100), clean(b.Author(), 80))
		if b.Year != "" {
			s += " (" + b.Year + ")"
		}
		if b.SeriesName != "" && b.SeriesPosition != nil {
			s += fmt.Sprintf(" · %s #%g", clean(b.SeriesName, 60), *b.SeriesPosition)
		}
		if owned(b) {
			s += " · already in the library"
		}
		return s
	}
	switch res.Kind {
	case "comic":
		return Result{Text: "Manga, comics and webtoons don't come from Shelfmark. Tell the user to add the series in Suwayomi."}, nil
	case "not_found":
		return Result{Text: fmt.Sprintf("No %s found for %q.", a.Format, clean(a.Title, 80))}, nil
	case "choose":
		ch := Choice{Prompt: "Several authors wrote a book with that title. Which one?"}
		var lines []string
		for _, b := range res.Options {
			ch.Options = append(ch.Options, option(b))
			lines = append(lines, line(b))
		}
		return Result{Text: "Different authors wrote a book with this title; the user must pick one from the cards:\n" + strings.Join(lines, "\n"), View: ch}, nil
	case "series":
		view := Series{Name: res.Series[0].SeriesName}
		var lines, missing []string
		for _, b := range res.Series {
			view.Books = append(view.Books, option(b))
			lines = append(lines, line(b))
			if !owned(b) {
				missing = append(missing, b.ID)
			}
		}
		text := "The series in reading order:\n" + strings.Join(lines, "\n")
		if o := res.Omnibus; o != nil {
			text += fmt.Sprintf("\nLeft out [book:%s] %s, a one-volume edition of the whole series. ", o.ID, clean(o.Title, 80))
			if len(res.Series) > 0 && res.Series[0].SeriesPosition != nil && *res.Series[0].SeriesPosition > 1 {
				text += "Book 1 wasn't found under its own title: search for it by title with scope book. "
			}
			text += "Only get the one-volume edition if the user asks for it."
		}
		switch {
		case len(missing) == 0:
			return Result{Text: text + "\nThe library already has every one of these, so there is nothing to get. Tell the user.", View: view}, nil
		case len(missing) < len(res.Series):
			text += "\nGet only the ones not already in the library."
		}
		view.GetAll = Option{Label: fmt.Sprintf("Get all %d", len(missing)), Tool: "get_book", Args: get(missing...)}
		return Result{Text: text + "\nIf the user asked for the whole series, call get_book with those ids; otherwise they can press Get all or pick books.", View: view}, nil
	}
	return Result{
		Text: "Found:\n" + line(res.Book) + "\nCall get_book with this id when the user wants it.",
		View: Choice{Prompt: "Is this the one?", Options: []Option{option(res.Book)}},
	}, nil
}

// progressNote tells the model where the user follows a request's progress.
func progressNote(c Call) string {
	if c.Caller.ThreadID != "" {
		return "Their cards in this thread show live progress; the user is pinged here when each is done."
	}
	return "Each request has its own thread with live progress; the user is pinged when it is done."
}

// get_book

type getBook struct{ Deps }

func (getBook) Name() string { return "get_book" }
func (getBook) Description() string {
	return `Download books found by find_book. Picks a safe release, downloads it and fixes the epub's metadata and cover automatically. Ebooks the library already has are skipped; set redownload only if the user asks for a fresh copy anyway. Example: {"book_ids": ["423"], "format": "ebook"}`
}
func (getBook) Schema() string {
	return `{"type":"object","properties":{
		"book_ids":{"type":"array","items":{"type":"string"},"description":"Ids from find_book"},
		"format":{"type":"string","enum":["ebook","audiobook"]},
		"language":{"type":"string"},
		"series":{"type":"string","description":"Only if the user corrected the series name"},
		"position":{"type":"number","description":"Only if the user corrected the number in the series"},
		"year":{"type":"string","description":"Only if the user corrected the year"},
		"redownload":{"type":"boolean","description":"Only if the user wants a fresh copy of an ebook the library already has"}},
		"required":["book_ids","format"],"additionalProperties":false}`
}

func (t getBook) Run(ctx context.Context, c Call) (Result, error) {
	var a struct {
		BookIDs    []string `json:"book_ids"`
		Format     string   `json:"format"`
		Language   string   `json:"language"`
		Series     string   `json:"series"`
		Position   *float64 `json:"position"`
		Year       string   `json:"year"`
		Redownload bool     `json:"redownload"`
	}
	if err := decode(c.Args, &a); err != nil {
		return Result{}, err
	}
	if len(a.BookIDs) == 0 || len(a.BookIDs) > 25 {
		return Result{}, &ValidationError{"book_ids must hold 1 to 25 ids"}
	}
	if a.Language != "" && !langRe.MatchString(a.Language) {
		return Result{}, &ValidationError{"language must be a two-letter code"}
	}
	if a.Year != "" && !yearRe.MatchString(a.Year) {
		return Result{}, &ValidationError{"year must look like 2016"}
	}
	if len(a.BookIDs) > 1 && (a.Series != "" || a.Position != nil || a.Year != "") {
		return Result{}, &ValidationError{"series, position and year corrections apply to one book at a time"}
	}
	got, err := t.Books.Get(ctx, c.Caller, a.BookIDs, books.ContentType(a.Format), a.Language,
		books.Overrides{Series: a.Series, Position: a.Position, Year: a.Year, Redownload: a.Redownload})
	if err != nil {
		return Result{}, err
	}
	reqs := got.Requests
	var owned []string
	for _, o := range got.Owned {
		owned = append(owned, clean(o.Title, 80))
	}
	ownedText := ""
	if len(owned) > 0 {
		ownedText = "Already in the library, so not downloaded again: " + strings.Join(owned, ", ") + "."
	}
	if len(reqs) == 0 {
		return Result{Text: ownedText}, nil
	}
	var lines []string
	for _, r := range reqs {
		lines = append(lines, "- "+describe(r))
	}
	if ownedText != "" {
		lines = append(lines, ownedText)
	}
	return Result{
		Text: "Started:\n" + strings.Join(lines, "\n") + "\n" + progressNote(c),
		View: Started{Requests: reqs},
	}, nil
}

// media_status

type mediaStatus struct{ Deps }

func (mediaStatus) Name() string { return "media_status" }
func (mediaStatus) Description() string {
	return `Say where a request is: waiting for approval, searching, downloading with progress, stuck and why, or done. Give a title or a request id. Example: {"title": "Black Clover"}`
}
func (mediaStatus) Schema() string {
	return `{"type":"object","properties":{
		"title":{"type":"string"},
		"request_id":{"type":"string"}},
		"additionalProperties":false}`
}

func (t mediaStatus) Run(ctx context.Context, c Call) (Result, error) {
	var a struct {
		Title     string `json:"title"`
		RequestID string `json:"request_id"`
	}
	if err := decode(c.Args, &a); err != nil {
		return Result{}, err
	}
	var reqs []store.Request
	switch {
	case a.RequestID != "":
		r, err := t.Store.GetRequest(ctx, a.RequestID)
		if err != nil {
			return Result{}, userErr("There is no request %s.", clean(a.RequestID, 40))
		}
		reqs = []store.Request{r}
	case strings.TrimSpace(a.Title) != "":
		found, err := t.Store.FindRequests(ctx, store.RequestFilter{Title: strings.TrimSpace(a.Title)})
		if err != nil {
			return Result{}, err
		}
		reqs = preferOwn(found, c.Caller.DiscordID)
	default:
		open, err := t.Store.UserRequests(ctx, c.Caller.DiscordID, true)
		if err != nil {
			return Result{}, err
		}
		reqs = open
	}
	if len(reqs) == 0 {
		if a.Title != "" {
			return Result{Text: fmt.Sprintf("Nobody has requested %q through me. Offer to request it.", clean(a.Title, 80))}, nil
		}
		return Result{Text: "The user has no open requests."}, nil
	}
	if len(reqs) > 5 {
		reqs = reqs[:5]
	}
	var lines []string
	view := Status{}
	for _, r := range reqs {
		rep, err := t.Media.Status(ctx, r)
		if err == nil {
			media.Apply(&r, rep)
		}
		lines = append(lines, "- "+describe(r)+etaText(r))
		view.Lines = append(view.Lines, StatusLine{Request: r})
	}
	return Result{Text: strings.Join(lines, "\n"), View: view}, nil
}

func etaText(r store.Request) string {
	if r.ETA == nil || r.Stage != store.StageDownloading {
		return ""
	}
	return " · finishes around " + r.ETA.Local().Format("15:04")
}

// preferOwn puts the caller's requests first, then open ones, newest first.
func preferOwn(rs []store.Request, user string) []store.Request {
	var own, open, done []store.Request
	for _, r := range rs {
		switch {
		case r.RequesterID == user:
			own = append(own, r)
		case !r.Stage.Done():
			open = append(open, r)
		default:
			done = append(done, r)
		}
	}
	return append(append(own, open...), done...)
}

// my_requests

type myRequests struct{ Deps }

func (myRequests) Name() string { return "my_requests" }
func (myRequests) Description() string {
	return "List the user's own recent requests and where each one is."
}
func (myRequests) Schema() string {
	return `{"type":"object","properties":{},"additionalProperties":false}`
}

func (t myRequests) Run(ctx context.Context, c Call) (Result, error) {
	reqs, err := t.Store.UserRequests(ctx, c.Caller.DiscordID, false)
	if err != nil {
		return Result{}, err
	}
	if len(reqs) == 0 {
		return Result{Text: "The user has not requested anything yet."}, nil
	}
	if len(reqs) > 10 {
		reqs = reqs[:10]
	}
	var lines []string
	view := Status{}
	for _, r := range reqs {
		lines = append(lines, "- "+describe(r))
		view.Lines = append(view.Lines, StatusLine{Request: r})
	}
	return Result{Text: strings.Join(lines, "\n"), View: view}, nil
}

// admin_action

type adminAction struct{ Deps }

func (adminAction) Name() string { return "admin_action" }
func (adminAction) Description() string {
	return `Admin only. Propose cancelling a request, blocklisting its download and searching again, or searching again. Nothing happens until the admin presses Confirm. Example: {"action": "search_again", "request_id": "..."}`
}
func (adminAction) Schema() string {
	return `{"type":"object","properties":{
		"action":{"type":"string","enum":["cancel","blocklist_and_search","search_again"]},
		"request_id":{"type":"string"}},
		"required":["action","request_id"],"additionalProperties":false}`
}

type actionTarget struct {
	RequestID string `json:"request_id"`
}

func (t adminAction) Run(ctx context.Context, c Call) (Result, error) {
	var a struct {
		Action    string `json:"action"`
		RequestID string `json:"request_id"`
	}
	if err := decode(c.Args, &a); err != nil {
		return Result{}, err
	}
	r, err := t.Store.GetRequest(ctx, a.RequestID)
	if err != nil {
		return Result{}, userErr("There is no request %s.", clean(a.RequestID, 40))
	}
	if r.Kind.IsBook() && a.Action != "cancel" {
		return Result{}, userErr("For books only cancel is supported; ask for the book again to retry it.")
	}
	// The token is bound to the caller, who is the admin: the policy table admits no one else.
	token, err := t.Confirm.Issue(ctx, a.Action, actionTarget{RequestID: r.ID}, c.Caller.DiscordID, c.Caller.DiscordID)
	if err != nil {
		return Result{}, err
	}
	summary := fmt.Sprintf("%s: %s", strings.ReplaceAll(a.Action, "_", " "), clean(r.Title, 80))
	return Result{
		Text: "Nothing has happened yet: the admin must press Confirm on the card. Proposed " + summary + ".",
		View: Confirm{Token: token, Summary: summary},
	}, nil
}

// ExecuteAction runs a confirmed admin action. Only the Discord adapter calls it, after
// Confirmations.Redeem accepted the admin's own button press.
func ExecuteAction(ctx context.Context, d Deps, a store.PendingAction) (string, error) {
	var target actionTarget
	if err := json.Unmarshal(a.Target, &target); err != nil {
		return "", err
	}
	r, err := d.Store.GetRequest(ctx, target.RequestID)
	if err != nil {
		return "", err
	}
	d.Store.Audit(ctx, store.AuditEntry{Actor: a.ConfirmBy, Action: a.Action, Target: r.ID, Result: "confirmed"})
	switch {
	case a.Action == "cancel" && r.Kind.IsBook():
		return "Cancelled.", d.Books.Cancel(ctx, r)
	case a.Action == "cancel":
		return "Cancelled.", d.Media.Cancel(ctx, r)
	case a.Action == "blocklist_and_search":
		return d.Media.BlocklistAndSearch(ctx, r)
	case a.Action == "search_again":
		return d.Media.SearchAgain(ctx, r)
	}
	return "", fmt.Errorf("unknown action %q", a.Action)
}
