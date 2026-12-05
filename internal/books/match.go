package books

import (
	"math"
	"sort"
	"strings"
)

// SearchBook is one line of Shelfmark's metadata search.
type SearchBook struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	Authors        []string `json:"authors"`
	Year           string   `json:"year"`
	SeriesName     string   `json:"series_name"`
	SeriesPosition *float64 `json:"series_position"`
	CoverURL       string   `json:"cover_url"`
	Description    string   `json:"description"`
}

func ParseSearchBook(v any) SearchBook {
	b := SearchBook{
		ID:          tostring(orElse(field(v, "provider_id"), "")),
		Title:       str(field(v, "title")),
		Authors:     strs(field(v, "authors")),
		SeriesName:  str(field(v, "series_name")),
		CoverURL:    PublicCover(str(field(v, "cover_url"))),
		Description: str(field(v, "description")),
	}
	if y := field(v, "publish_year"); y != nil {
		b.Year = tostring(y)
	}
	if p, ok := num(field(v, "series_position")); ok {
		b.SeriesPosition = &p
	}
	return b
}

func (b SearchBook) Author() string { return strings.Join(b.Authors, ", ") }

// excluded are the kinds of book the runbook never picks unless asked for.
var excluded = [][]string{
	{"summary"}, {"study", "guide"}, {"workbook"}, {"companion"}, {"graphic", "novel"}, {"box", "set"},
	{"boxed", "set"}, {"boxset"}, {"analysis"}, {"sparknotes"}, {"cliffsnotes"},
}

func containsSeq(hay, needle []string) bool {
	for i := 0; i+len(needle) <= len(hay); i++ {
		match := true
		for j := range needle {
			if hay[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func isExcluded(title, asked string) bool {
	t, a := words(title), words(asked)
	for _, e := range excluded {
		if containsSeq(t, e) && !containsSeq(a, e) {
			return true
		}
	}
	return false
}

func dropArticle(w []string) []string {
	if len(w) > 0 && (w[0] == "the" || w[0] == "a" || w[0] == "an") {
		return w[1:]
	}
	return w
}

func surname(name string) string {
	if before, _, ok := strings.Cut(name, ","); ok {
		name = before
		if w := words(name); len(w) > 0 {
			return w[len(w)-1]
		}
	}
	w := words(name)
	if len(w) == 0 {
		return ""
	}
	return w[len(w)-1]
}

func authorMatches(b SearchBook, author string) bool {
	want := surname(author)
	if want == "" {
		return true
	}
	for _, a := range b.Authors {
		if surname(a) == want {
			return true
		}
	}
	return false
}

type MatchKind string

const (
	Found    MatchKind = "found"
	Choose   MatchKind = "choose"
	NotFound MatchKind = "not_found"
)

type Match struct {
	Kind    MatchKind
	Book    SearchBook
	Options []SearchBook
	// Others are the remaining matching lines, tried in order when the chosen one has no
	// downloads.
	Others []SearchBook
}

// MatchBook is the runbook's step 1: choose the search line whose title and author match.
// An exact title beats a longer one ("Dune" is not "Dune Messiah"); summaries, study guides
// and the like are skipped unless asked for; the same title by two authors, with no author
// given, is a question for the user.
func MatchBook(results []SearchBook, title, author string) Match {
	want := strings.Join(dropArticle(words(title)), " ")
	var exact, prefixed []SearchBook
	for _, b := range results {
		if isExcluded(b.Title, title) {
			continue
		}
		if author != "" && !authorMatches(b, author) {
			continue
		}
		have := dropArticle(words(b.Title))
		h := strings.Join(have, " ")
		switch {
		case h == want:
			exact = append(exact, b)
		case strings.Contains(b.Title, ":") && strings.Join(dropArticle(words(strings.SplitN(b.Title, ":", 2)[0])), " ") == want:
			prefixed = append(prefixed, b)
		}
	}
	candidates := exact
	if len(candidates) == 0 {
		candidates = prefixed
	}
	if len(candidates) == 0 {
		return Match{Kind: NotFound}
	}
	if author == "" {
		byAuthor := map[string]SearchBook{}
		var order []string
		for _, b := range candidates {
			key := ""
			if len(b.Authors) > 0 {
				key = surname(b.Authors[0])
			}
			if _, seen := byAuthor[key]; !seen {
				byAuthor[key] = b
				order = append(order, key)
			}
		}
		if len(order) > 1 {
			m := Match{Kind: Choose}
			for _, k := range order {
				m.Options = append(m.Options, byAuthor[k])
			}
			return m
		}
	}
	return Match{Kind: Found, Book: candidates[0], Others: candidates[1:]}
}

// SeriesBooks picks one book per numbered position of a series, in reading order. Novellas
// with fractional positions are left out.
func SeriesBooks(results []SearchBook, series, author string) []SearchBook {
	want := strings.Join(dropArticle(words(series)), " ")
	byPos := map[int]SearchBook{}
	for _, b := range results {
		if b.SeriesPosition == nil || *b.SeriesPosition != math.Trunc(*b.SeriesPosition) || *b.SeriesPosition < 1 {
			continue
		}
		if strings.Join(dropArticle(words(b.SeriesName)), " ") != want {
			continue
		}
		if author != "" && !authorMatches(b, author) {
			continue
		}
		if isExcluded(b.Title, "") {
			continue
		}
		pos := int(*b.SeriesPosition)
		if _, ok := byPos[pos]; !ok {
			byPos[pos] = b
		}
	}
	var out []SearchBook
	for _, b := range byPos {
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return *out[i].SeriesPosition < *out[j].SeriesPosition })
	return out
}

var comicWords = []string{"manga", "manhwa", "manhua", "webtoon", "webtoons", "comic", "comics"}

// IsComic reports a request Shelfmark must not handle: manga and comics go through Suwayomi.
func IsComic(text string) bool {
	for _, w := range words(text) {
		if inlist(w, comicWords) {
			return true
		}
	}
	return false
}
