package books

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/epub"
)

// fileSuffix is what Shelfmark appends to a title in a file name: " (1955)", and "_1" for a
// second copy.
var fileSuffix = regexp.MustCompile(`(?:\s*\(\d{4}\))?(?:_\d+)?$`)

// Owned returns the path, relative to the library, of an epub that already holds book, or "".
// Books are filed as <author>/<folder>/<title> (<year>).epub, so the author folder and file
// name are enough; opening every epub would make each search slow.
func (s *Service) Owned(b SearchBook) string {
	if s.LibraryRoot == "" || b.Title == "" {
		return ""
	}
	authors, err := os.ReadDir(s.LibraryRoot)
	if err != nil {
		return ""
	}
	for _, a := range authors {
		if !a.IsDir() || !epub.Matches(epub.Report{Title: b.Title, Authors: []string{a.Name()}}, b.Title, b.Authors) {
			continue
		}
		found := ""
		filepath.WalkDir(filepath.Join(s.LibraryRoot, a.Name()), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.EqualFold(filepath.Ext(p), ".epub") {
				return nil
			}
			title := fileSuffix.ReplaceAllString(strings.TrimSuffix(d.Name(), filepath.Ext(d.Name())), "")
			if epub.Matches(epub.Report{Title: title}, b.Title, nil) {
				found, _ = filepath.Rel(s.LibraryRoot, p)
				return fs.SkipAll
			}
			return nil
		})
		if found != "" {
			return found
		}
	}
	return ""
}

// LibraryResult is what FixLibrary did, or would do, to one epub. Index counts from 1 up to
// Total, for progress.
type LibraryResult struct {
	Index   int
	Total   int
	Path    string
	Skipped string // why the file was left alone
	Note    string // how the file was matched, when not by its own title
	Changes []FieldChange
	Cover   string
	Err     error
}

type FieldChange struct{ Field, From, To string }

// FixLibrary runs the download job's metadata and cover checks over every ebook already in
// the library. Each book is looked up in Shelfmark's metadata by its file name and author
// folder; one that can't be found, or whose file names a different book, is left alone.
// Without apply nothing is written. pause spaces out the metadata searches, which Shelfmark
// forwards to Hardcover.
func (s *Service) FixLibrary(ctx context.Context, apply bool, pause time.Duration, report func(LibraryResult)) error {
	var files []string
	err := filepath.WalkDir(s.LibraryRoot, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.EqualFold(filepath.Ext(p), ".epub") {
			files = append(files, p)
		}
		return err
	})
	if err != nil {
		return err
	}
	search := func(q string) ([]SearchBook, map[string]string, error) {
		if err := sleep(ctx, pause); err != nil {
			return nil, nil, err
		}
		raw, err := s.Shelfmark.Search(ctx, q, string(Ebook), 10)
		if err != nil {
			return nil, nil, err
		}
		var books []SearchBook
		covers := map[string]string{}
		for _, v := range raw {
			b := ParseSearchBook(v)
			books = append(books, b)
			covers[b.ID] = str(field(v, "cover_url"))
		}
		return books, covers, nil
	}
	for i, p := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		r := s.fixLibraryFile(ctx, p, apply, search)
		r.Index, r.Total = i+1, len(files)
		report(r)
	}
	return nil
}

// LibrarySummary tallies FixLibrary's results and keeps a line for each file worth reading.
type LibrarySummary struct {
	Apply                                   bool
	Files, Changed, Covers, Skipped, Failed int
	Lines                                   []string
}

func (s *LibrarySummary) Add(r LibraryResult) {
	s.Files++
	switch {
	case r.Err != nil:
		s.Failed++
		s.Lines = append(s.Lines, fmt.Sprintf("error    %s: %v", r.Path, r.Err))
		return
	case r.Skipped != "":
		s.Skipped++
		s.Lines = append(s.Lines, fmt.Sprintf("skipped  %s: %s", r.Path, r.Skipped))
		return
	case len(r.Changes) == 0 && r.Cover == "":
		return
	}
	var parts []string
	for _, c := range r.Changes {
		parts = append(parts, fmt.Sprintf("%s %q → %q", c.Field, c.From, c.To))
	}
	if len(r.Changes) > 0 {
		s.Changed++
	}
	if r.Cover != "" {
		s.Covers++
		parts = append(parts, r.Cover)
	}
	if r.Note != "" {
		parts = append(parts, "("+r.Note+")")
	}
	label := "would"
	if s.Apply {
		label = "changed"
	}
	s.Lines = append(s.Lines, fmt.Sprintf("%-8s %s: %s", label, r.Path, strings.Join(parts, "; ")))
}

// Touched counts the files that were, or would be, written.
func (s *LibrarySummary) Touched() int {
	n := 0
	for _, l := range s.Lines {
		if strings.HasPrefix(l, "would") || strings.HasPrefix(l, "changed") {
			n++
		}
	}
	return n
}

func (s *LibrarySummary) String() string {
	verb := "would change"
	if s.Apply {
		verb = "changed"
	}
	return fmt.Sprintf("%d epubs: %s the metadata of %d and the cover of %d; %d skipped, %d errors", s.Files, verb, s.Changed, s.Covers, s.Skipped, s.Failed)
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

type searchFunc func(q string) ([]SearchBook, map[string]string, error)

func (s *Service) fixLibraryFile(ctx context.Context, path string, apply bool, search searchFunc) LibraryResult {
	rel, _ := filepath.Rel(s.LibraryRoot, path)
	res := LibraryResult{Path: rel}
	author := strings.SplitN(rel, string(filepath.Separator), 2)[0]
	title := fileSuffix.ReplaceAllString(strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)), "")

	opf, err := epub.ReadOPF(path)
	if err != nil {
		res.Err = err
		return res
	}
	before, err := epub.ReportOf(opf)
	if err != nil {
		res.Err = err
		return res
	}

	found, covers, err := search(title)
	if err != nil {
		res.Err = err
		return res
	}
	m := MatchBook(found, title, author)
	if m.Kind == NotFound {
		if found, covers, err = search(title + " " + author); err != nil {
			res.Err = err
			return res
		}
		m = MatchBook(found, title, author)
	}
	if m.Kind == Choose {
		for _, o := range m.Options {
			if epub.Matches(epub.Report{Title: o.Title, Authors: o.Authors}, o.Title, []string{author}) {
				m = Match{Kind: Found, Book: o}
				break
			}
		}
	}
	if m.Kind != Found {
		res.Skipped = "not found in the metadata"
		return res
	}
	b := m.Book

	cur := before
	switch {
	case epub.Matches(before, b.Title, b.Authors):
	case epub.MatchesSwapped(before, b.Title, b.Authors):
		cur.Title, cur.Authors = "", nil
		res.Note = "its title and author were swapped"
	default:
		alt, _, err := search(before.Title)
		if err != nil {
			res.Err = err
			return res
		}
		if before.Title == "" || !sameBookIn(alt, b) {
			res.Skipped = fmt.Sprintf("the file names a different book: %q by %s", before.Title, strings.Join(before.Authors, ", "))
			return res
		}
		res.Note = fmt.Sprintf("the file calls it %q", before.Title)
	}

	meta := reconcile(cur, epub.Meta{Title: b.Title, Authors: b.Authors, Series: b.SeriesName, Position: b.SeriesPosition,
		Year: b.Year, Description: b.Description, Language: "en"})
	fixed, err := epub.FixOPF(opf, meta)
	if err != nil {
		res.Err = err
		return res
	}
	after, err := epub.ReportOf(fixed)
	if err != nil {
		res.Err = err
		return res
	}
	res.Changes = reportChanges(before, after)
	if apply && len(res.Changes) > 0 {
		if _, err := epub.Fix(path, meta); err != nil {
			res.Err = err
			return res
		}
	}
	switch c := s.fixCover(ctx, rel, path, covers[b.ID], apply); {
	case c.fromBook:
		res.Cover = fmt.Sprintf("cover fixed: it was %s, now the book's own %s", c.problem, c.replaced)
	case c.replaced != "":
		res.Cover = fmt.Sprintf("cover replaced: it was %s, now %s", c.problem, c.replaced)
	}
	return res
}

func reportChanges(before, after epub.Report) []FieldChange {
	desc := func(r epub.Report) string {
		if r.HasDescription {
			return "yes"
		}
		return "none"
	}
	var out []FieldChange
	for _, f := range []FieldChange{
		{"title", before.Title, after.Title},
		{"authors", strings.Join(before.Authors, ", "), strings.Join(after.Authors, ", ")},
		{"series", before.Series, after.Series},
		{"series index", before.SeriesIndex, after.SeriesIndex},
		{"year", strings.Join(before.Years, ", "), strings.Join(after.Years, ", ")},
		{"language", strings.Join(before.Languages, ", "), strings.Join(after.Languages, ", ")},
		{"description", desc(before), desc(after)},
	} {
		if f.From != f.To {
			out = append(out, f)
		}
	}
	return out
}
