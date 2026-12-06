package books

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/Lil-Strudel/streusel-bot/internal/epub"
)

// reconcile adjusts metadata before it is written over a file's own. The metadata's spelling
// of authors and series wins, since it is usually the cleaner one, but an audit of the
// library showed where it loses information, and there the file keeps its own: a series the
// metadata has no index for, a co-author it leaves out, a title that differs only in casing,
// punctuation or a subtitle, a year (often another edition's, as often wrong as right), and a
// more specific language tag.
func reconcile(cur epub.Report, m epub.Meta) epub.Meta {
	m.Title, m.Series = tidy(m.Title), tidy(m.Series)
	if cur.Title != "" {
		have, want := strings.Join(words(cur.Title), " "), strings.Join(words(m.Title), " ")
		if have == want || (strings.Contains(m.Title, ":") && strings.HasPrefix(want, have+" ")) {
			m.Title = cur.Title
		}
	}
	if len(m.Authors) > 0 {
		m.Authors = mergeAuthors(m.Authors, cur.Authors)
	}
	// Without an index the series is written nowhere, so the file's own would be lost.
	if m.Position == nil && cur.Series != "" {
		if p, err := strconv.ParseFloat(cur.SeriesIndex, 64); err == nil {
			if strings.Join(dropArticle(words(m.Series)), " ") != strings.Join(dropArticle(words(cur.Series)), " ") {
				m.Series = cur.Series
			}
			m.Position = &p
		}
	}
	if firstYear(cur.Years) != 0 {
		m.Year = ""
	}
	if len(cur.Languages) > 0 && m.Language != "" && primaryLanguage(cur.Languages[0]) == primaryLanguage(m.Language) {
		m.Language = cur.Languages[0]
	}
	return m
}

var (
	spaceBeforeColon = regexp.MustCompile(`\s+:`)
	colonComma       = regexp.MustCompile(`:\s*,`)
)

// tidy fixes punctuation metadata sources get wrong: "Saga : Wax" and "Lion:, Vol. 2".
func tidy(s string) string {
	s = colonComma.ReplaceAllString(s, ",")
	s = spaceBeforeColon.ReplaceAllString(s, ":")
	return strings.TrimRight(strings.Join(strings.Fields(s), " "), ":")
}

// mergeAuthors keeps the file's authors in its order but the metadata's spelling, adds the
// metadata's other authors after them, and drops repeats.
func mergeAuthors(meta, file []string) []string {
	spelling := map[string]string{}
	var order []string
	for _, a := range meta {
		if k := authorKey(a); k != "" && spelling[k] == "" {
			spelling[k] = a
			order = append(order, k)
		}
	}
	var out []string
	seen := map[string]bool{}
	add := func(k, name string) {
		if k == "" || seen[k] {
			return
		}
		seen[k] = true
		if s := spelling[k]; s != "" {
			name = s
		}
		out = append(out, name)
	}
	for _, a := range file {
		add(authorKey(a), a)
	}
	for _, k := range order {
		add(k, spelling[k])
	}
	return out
}

// authorKey tells authors apart by surname and first initial, so "J. R. R. Tolkien" and
// "Tolkien, J.R.R." are one person but Nicholas and Micah Sparks are two.
func authorKey(name string) string {
	last := surname(name)
	if last == "" {
		return ""
	}
	given := name
	if _, after, ok := strings.Cut(name, ","); ok {
		given = after
	}
	for _, w := range words(given) {
		if w != last {
			return last + " " + w[:1]
		}
	}
	return last
}

func firstYear(years []string) int {
	for _, y := range years {
		if len(y) >= 4 {
			if n, err := strconv.Atoi(y[:4]); err == nil {
				return n
			}
		}
	}
	return 0
}

// threeLetter maps the ISO 639-2 codes epubs use instead of two-letter ones.
var threeLetter = map[string]string{"eng": "en", "spa": "es", "fre": "fr", "fra": "fr", "ger": "de", "deu": "de", "ita": "it", "por": "pt", "dut": "nl", "nld": "nl", "jpn": "ja"}

func primaryLanguage(tag string) string {
	parts := strings.FieldsFunc(tag, func(r rune) bool { return r == '-' || r == '_' })
	if len(parts) == 0 {
		return ""
	}
	p := strings.ToLower(parts[0])
	if two, ok := threeLetter[p]; ok {
		return two
	}
	return p
}
