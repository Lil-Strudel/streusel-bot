// Package epub writes a book's title, authors, series, year, language and description into an
// epub's OPF package, so Kavita files it under the right title, author and series.
//
// It is a port of homelab's scripts/epub-metadata.py and must stay byte-for-byte compatible
// with it: testdata/epub-metadata.py is the oracle in the differential test.
package epub

import (
	"archive/zip"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type Meta struct {
	Title       string   `json:"title"`
	Authors     []string `json:"authors"`
	Series      string   `json:"series"`
	Position    *float64 `json:"position"`
	Year        string   `json:"year"`
	Description string   `json:"description"`
	Language    string   `json:"language"`
}

type Report struct {
	Title          string
	Authors        []string
	Series         string
	SeriesIndex    string
	Years          []string
	Languages      []string
	HasDescription bool
}

func (r Report) String() string {
	desc := "no"
	if r.HasDescription {
		desc = "yes"
	}
	return fmt.Sprintf("title\t%s\nauthors\t%s\nseries\t%s #%s\nyear\t%s\nlanguage\t%s\ndescription\t%s\n",
		r.Title, strings.Join(r.Authors, ", "), r.Series, r.SeriesIndex,
		strings.Join(r.Years, ", "), strings.Join(r.Languages, ", "), desc)
}

// Fix rewrites the epub at path in place. The file is replaced only if the rewritten package
// parses as XML; on any error it is left untouched.
func Fix(path string, meta Meta) (Report, error) {
	zin, err := zip.OpenReader(path)
	if err != nil {
		return Report{}, err
	}
	defer zin.Close()

	name, err := opfPath(&zin.Reader)
	if err != nil {
		return Report{}, err
	}
	raw, err := readEntry(&zin.Reader, name)
	if err != nil {
		return Report{}, err
	}
	if !utf8.Valid(raw) {
		return Report{}, fmt.Errorf("%s is not UTF-8", name)
	}
	opf, err := FixOPF(string(raw), meta)
	if err != nil {
		return Report{}, err
	}
	if err := wellFormed(opf); err != nil {
		return Report{}, fmt.Errorf("rewritten package does not parse: %w", err)
	}
	report, err := ReportOf(opf)
	if err != nil {
		return Report{}, err
	}

	if err := replaceFile(path, func(w io.Writer) error {
		return rewrite(w, &zin.Reader, map[string][]byte{name: []byte(opf)}, nil)
	}); err != nil {
		return Report{}, err
	}
	return report, nil
}

// replaceFile writes a new version of path through write and swaps it in, keeping the file's
// permissions; on any error path is left untouched.
func replaceFile(path string, write func(io.Writer) error) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "*.epub")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := write(tmp); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), info.Mode().Perm()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ReadOPF returns the package document of the epub at path.
func ReadOPF(path string) (string, error) {
	zin, err := zip.OpenReader(path)
	if err != nil {
		return "", err
	}
	defer zin.Close()
	name, err := opfPath(&zin.Reader)
	if err != nil {
		return "", err
	}
	raw, err := readEntry(&zin.Reader, name)
	return string(raw), err
}

type entry struct {
	name string
	data []byte
}

// rewrite copies the archive with some entries' contents replaced, entries mapped to nil left
// out, and new entries appended.
func rewrite(w io.Writer, zin *zip.Reader, replace map[string][]byte, add []entry) error {
	zout := zip.NewWriter(w)
	mimetype := []byte("application/epub+zip")
	for _, f := range zin.File {
		if f.Name == "mimetype" {
			b, err := readFile(f)
			if err != nil {
				return err
			}
			mimetype = b
		}
	}
	// Readers locate an epub by an uncompressed mimetype as the first entry.
	mw, err := zout.CreateHeader(&zip.FileHeader{Name: "mimetype", Method: zip.Store})
	if err != nil {
		return err
	}
	if _, err := mw.Write(mimetype); err != nil {
		return err
	}
	for _, f := range zin.File {
		if f.Name == "mimetype" {
			continue
		}
		data, ok := replace[f.Name]
		if ok && data == nil {
			continue
		}
		if !ok {
			if data, err = readFile(f); err != nil {
				return err
			}
		}
		ew, err := zout.CreateHeader(&zip.FileHeader{Name: f.Name, Method: zip.Deflate, Modified: f.Modified})
		if err != nil {
			return err
		}
		if _, err := ew.Write(data); err != nil {
			return err
		}
	}
	for _, e := range add {
		ew, err := zout.CreateHeader(&zip.FileHeader{Name: e.name, Method: zip.Deflate, Modified: time.Now()})
		if err != nil {
			return err
		}
		if _, err := ew.Write(e.data); err != nil {
			return err
		}
	}
	return zout.Close()
}

func readEntry(z *zip.Reader, name string) ([]byte, error) {
	for _, f := range z.File {
		if f.Name == name {
			return readFile(f)
		}
	}
	return nil, fmt.Errorf("%s not in archive", name)
}

func readFile(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

var fullPath = regexp.MustCompile(`full-path="([^"]+)"`)

func opfPath(z *zip.Reader) (string, error) {
	container, err := readEntry(z, "META-INF/container.xml")
	if err != nil {
		return "", err
	}
	m := fullPath.FindSubmatch(container)
	if m == nil {
		return "", errors.New("container.xml names no package document")
	}
	return string(m[1]), nil
}

func wellFormed(doc string) error {
	d := xml.NewDecoder(strings.NewReader(doc))
	d.Strict = true
	for {
		_, err := d.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

var (
	nonAlnum    = regexp.MustCompile(`[^a-z0-9]+`)
	anyTag      = regexp.MustCompile(`<[^>]+>`)
	idAttr      = regexp.MustCompile(`\bid="([^"]+)"`)
	contentAttr = regexp.MustCompile(`content="([^"]*)"`)
	nameCover   = regexp.MustCompile(`name="cover"`)
	seriesMeta  = regexp.MustCompile(`name="calibre:series(?:_index)?"`)
	metadataEl  = regexp.MustCompile(`(?s)(<(?:\w+:)?metadata\b[^>]*>)(.*?)(</(?:\w+:)?metadata>)`)
	metadataAll = regexp.MustCompile(`(?s)<(?:\w+:)?metadata\b.*?</(?:\w+:)?metadata>`)
	titleEl     = regexp.MustCompile(`(?s)(<dc:title\b[^>]*>).*?(</dc:title>)`)
	dateSelf    = regexp.MustCompile(`<dc:date\b([^>]*)/>`)
	dateOpen    = regexp.MustCompile(`<dc:date\b`)
	dateEl      = regexp.MustCompile(`(?s)(<dc:date\b[^>]*>).*?(</dc:date>)`)
	langOpen    = regexp.MustCompile(`<dc:language\b`)
	langEl      = regexp.MustCompile(`(<dc:language\b[^>]*>)[^<]*(</dc:language>)`)
	descSelf    = regexp.MustCompile(`\s*<dc:description\b[^>]*/>`)
	descEmpty   = regexp.MustCompile(`\s*<dc:description\b[^>]*>\s*</dc:description>`)
	descFilled  = regexp.MustCompile(`<dc:description\b[^>]*>\s*[^<\s]`)
	itemTag     = regexp.MustCompile(`<item\b[^>]*`)
	coverImage  = regexp.MustCompile(`properties="[^"]*cover-image`)
	imageType   = regexp.MustCompile(`media-type="image/`)
)

var tagPatterns = func() map[string]*regexp.Regexp {
	m := map[string]*regexp.Regexp{}
	for _, name := range []string{"dc:creator", "dc:title", "dc:date", "dc:language", "meta"} {
		q := regexp.QuoteMeta(name)
		m[name] = regexp.MustCompile(`(?s)<` + q + `\b[^>]*?(?:/>|>.*?</` + q + `>)`)
	}
	return m
}()

func tags(body, name string) [][2]int {
	re := tagPatterns[name]
	var spans [][2]int
	for _, m := range re.FindAllStringIndex(body, -1) {
		spans = append(spans, [2]int{m[0], m[1]})
	}
	return spans
}

func words(name string) []string {
	return strings.Fields(nonAlnum.ReplaceAllString(strings.ToLower(name), " "))
}

func text(tag string) string {
	return html.UnescapeString(strings.TrimSpace(anyTag.ReplaceAllString(tag, "")))
}

// escapeText matches Python's html.escape(s, quote=False).
func escapeText(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// escapeAttr matches Python's html.escape(s).
func escapeAttr(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#x27;").Replace(s)
}

func drop(body string, spans [][2]int) string {
	for i := len(spans) - 1; i >= 0; i-- {
		body = body[:spans[i][0]] + body[spans[i][1]:]
	}
	return body
}

func filter(body string, spans [][2]int, keep func(string) bool) [][2]int {
	var out [][2]int
	for _, s := range spans {
		if keep(body[s[0]:s[1]]) {
			out = append(out, s)
		}
	}
	return out
}

func idsIn(body string, spans [][2]int) []string {
	var ids []string
	for _, s := range spans {
		for _, m := range idAttr.FindAllStringSubmatch(body[s[0]:s[1]], -1) {
			ids = append(ids, m[1])
		}
	}
	return ids
}

func dropRefines(body string, ids []string) string {
	for _, id := range ids {
		re := regexp.MustCompile(`\s*<meta\b[^>]*refines="#` + regexp.QuoteMeta(id) + `"[^>]*>[^<]*</meta>`)
		body = re.ReplaceAllString(body, "")
	}
	return body
}

// keepNamedAuthors trusts only the database authors whose surname the file already carries,
// because the database also lists audiobook narrators as authors.
func keepNamedAuthors(wanted, present []string) []string {
	surnames := map[string]bool{}
	for _, name := range present {
		for _, w := range words(name) {
			surnames[w] = true
		}
	}
	var named []string
	for _, a := range wanted {
		if w := words(a); len(w) > 0 && surnames[w[len(w)-1]] {
			named = append(named, a)
		}
	}
	if len(named) > 0 {
		return named
	}
	return wanted[:1]
}

func setAuthors(body string, wanted []string) string {
	creators := tags(body, "dc:creator")
	var present []string
	for _, c := range creators {
		present = append(present, text(body[c[0]:c[1]]))
	}
	authors := keepNamedAuthors(wanted, present)
	body = dropRefines(body, idsIn(body, creators))
	body = drop(body, filter(body, tags(body, "meta"), func(t string) bool {
		return strings.Contains(t, `name="calibre:author_link_map"`)
	}))
	creators = tags(body, "dc:creator")
	lines := make([]string, len(authors))
	for i, a := range authors {
		lines[i] = "<dc:creator>" + escapeText(a) + "</dc:creator>"
	}
	repl := strings.Join(lines, "\n    ")
	if len(creators) == 0 {
		return body + "  " + repl + "\n  "
	}
	body = drop(body, creators[1:])
	first := creators[0]
	return body[:first[0]] + repl + body[first[1]:]
}

func formatIndex(p float64) string {
	if p == float64(int64(p)) {
		return strconv.FormatInt(int64(p), 10)
	}
	return strconv.FormatFloat(p, 'f', -1, 64)
}

func setSeries(body, series string, position *float64) string {
	body = drop(body, filter(body, tags(body, "meta"), seriesMeta.MatchString))
	isCollection := func(t string) bool { return strings.Contains(t, `property="belongs-to-collection"`) }
	body = dropRefines(body, idsIn(body, filter(body, tags(body, "meta"), isCollection)))
	body = drop(body, filter(body, tags(body, "meta"), isCollection))
	// Kavita groups a book into a series only when both the name and the index are present.
	if series == "" || position == nil {
		return body
	}
	return body + `  <meta name="calibre:series" content="` + escapeAttr(series) + `"/>` + "\n" +
		`    <meta name="calibre:series_index" content="` + formatIndex(*position) + `"/>` + "\n  "
}

func setYear(body, year string) string {
	body = dateSelf.ReplaceAllString(body, `<dc:date$1></dc:date>`)
	if !dateOpen.MatchString(body) {
		return body + "  <dc:date>" + year + "</dc:date>\n  "
	}
	return replaceInner(dateEl, body, year)
}

func setLanguage(body, language string) string {
	if !langOpen.MatchString(body) {
		return body + "  <dc:language>" + language + "</dc:language>\n  "
	}
	return replaceInner(langEl, body, language)
}

// replaceInner replaces what lies between each match's two groups with a literal value.
func replaceInner(re *regexp.Regexp, body, value string) string {
	return re.ReplaceAllStringFunc(body, func(m string) string {
		g := re.FindStringSubmatch(m)
		return g[1] + value + g[2]
	})
}

func addDescription(body, description string) string {
	body = descSelf.ReplaceAllString(body, "")
	body = descEmpty.ReplaceAllString(body, "")
	if descFilled.MatchString(body) {
		return body
	}
	return body + "  <dc:description>" + escapeText(description) + "</dc:description>\n  "
}

// lastID mirrors Python's greedy `[^>]*\bid="…"`, which settles on the last id-like attribute.
func lastID(tag string) (string, bool) {
	ms := idAttr.FindAllStringSubmatch(tag, -1)
	if len(ms) == 0 {
		return "", false
	}
	return ms[len(ms)-1][1], true
}

// fixCover repairs a cover meta that names no manifest item, which makes Kavita skip the book.
func fixCover(opf, body string) string {
	var cover *[2]int
	for _, t := range tags(body, "meta") {
		if nameCover.MatchString(body[t[0]:t[1]]) {
			cover = &t
			break
		}
	}
	if cover == nil {
		return body
	}
	items := itemTag.FindAllString(opf, -1)
	if target := contentAttr.FindStringSubmatch(body[cover[0]:cover[1]]); target != nil {
		for _, item := range items {
			if id, ok := lastID(item); ok && id == target[1] {
				return body
			}
		}
	}
	image := ""
	for _, item := range items {
		if coverImage.MatchString(item) {
			if id, ok := lastID(item); ok {
				image = id
				break
			}
		}
	}
	if image == "" {
		for _, item := range items {
			if imageType.MatchString(item) && strings.Contains(item[len("<item"):], "cover") {
				if id, ok := lastID(item); ok {
					image = id
					break
				}
			}
		}
	}
	if image == "" {
		return drop(body, [][2]int{*cover})
	}
	return body[:cover[0]] + `<meta name="cover" content="` + image + `"/>` + body[cover[1]:]
}

// FixOPF rewrites the metadata element of an OPF package document.
func FixOPF(opf string, meta Meta) (string, error) {
	m := metadataEl.FindStringSubmatchIndex(opf)
	if m == nil {
		return "", errors.New("package has no metadata element")
	}
	open, body, end := opf[m[2]:m[3]], opf[m[4]:m[5]], opf[m[6]:m[7]]
	if meta.Title != "" {
		if t := titleEl.FindStringSubmatchIndex(body); t != nil {
			body = body[:t[0]] + body[t[2]:t[3]] + escapeText(meta.Title) + body[t[4]:t[5]] + body[t[1]:]
		}
		body = drop(body, filter(body, tags(body, "meta"), func(t string) bool {
			return strings.Contains(t, `name="calibre:title_sort"`)
		}))
	}
	if len(meta.Authors) > 0 {
		body = setAuthors(body, meta.Authors)
	}
	body = setSeries(body, meta.Series, meta.Position)
	if meta.Year != "" {
		body = setYear(body, meta.Year)
	}
	if meta.Language != "" {
		body = setLanguage(body, meta.Language)
	}
	if meta.Description != "" {
		body = addDescription(body, meta.Description)
	}
	body = fixCover(opf, body)
	return opf[:m[0]] + open + body + end + opf[m[1]:], nil
}

// ReportOf reads back the metadata Kavita will see.
func ReportOf(opf string) (Report, error) {
	body := metadataAll.FindString(opf)
	if body == "" {
		return Report{}, errors.New("package has no metadata element")
	}
	metaValue := func(name string) string {
		for _, t := range tags(body, "meta") {
			tag := body[t[0]:t[1]]
			if strings.Contains(tag, `name="`+name+`"`) {
				if v := contentAttr.FindStringSubmatch(tag); v != nil {
					return html.UnescapeString(v[1])
				}
				return "-"
			}
		}
		return "-"
	}
	texts := func(name string) []string {
		var out []string
		for _, t := range tags(body, name) {
			out = append(out, text(body[t[0]:t[1]]))
		}
		return out
	}
	titles := texts("dc:title")
	if len(titles) == 0 {
		return Report{}, errors.New("package has no title")
	}
	return Report{
		Title:          titles[0],
		Authors:        texts("dc:creator"),
		Series:         metaValue("calibre:series"),
		SeriesIndex:    metaValue("calibre:series_index"),
		Years:          texts("dc:date"),
		Languages:      texts("dc:language"),
		HasDescription: descFilled.MatchString(body),
	}, nil
}

// Matches reports whether the file's own title and author plausibly name the wanted book:
// small differences such as a subtitle, a series prefix, a leading "The" or initials are allowed.
func Matches(r Report, title string, authors []string) bool {
	return titleMatches(r.Title, title) && (len(authors) == 0 || len(r.Authors) == 0 || authorMatches(r.Authors, authors))
}

// MatchesSwapped reports a file whose title and author fields hold each other, as some
// conversions write them ("J. R. R. Tolkien" by "The Silmarillion"). The book is right, and
// Fix puts the fields back.
func MatchesSwapped(r Report, title string, authors []string) bool {
	if r.Title == "" || len(r.Authors) == 0 || len(authors) == 0 {
		return false
	}
	return Matches(Report{Title: strings.Join(r.Authors, " "), Authors: []string{r.Title}}, title, authors)
}

// titleSeparator splits titles such as "The Lord of the Rings 3 - The Return of the King".
// Only an explicit separator counts, so "Before the Storm" never matches "Storm".
var titleSeparator = regexp.MustCompile(`\s+[-–—]\s+|:\s+`)

func titleMatches(have, want string) bool {
	if titleEqual(have, want) {
		return true
	}
	for _, part := range titleSeparator.Split(have, -1)[1:] {
		if titleEqual(part, want) {
			return true
		}
	}
	return false
}

func titleEqual(have, want string) bool {
	norm := func(s string) string {
		w := words(s)
		if len(w) > 0 && (w[0] == "the" || w[0] == "a" || w[0] == "an") {
			w = w[1:]
		}
		return strings.Join(w, " ")
	}
	h, w := norm(have), norm(want)
	if h == "" || w == "" {
		return false
	}
	return h == w || subtitled(h, w) || subtitled(w, h)
}

var seriesIndex = regexp.MustCompile(`^\d{1,3}\b`)

// subtitled reports long as short plus a subtitle. A short number right after short is a
// series index instead: "lord of the rings 3 the return of the king" is not "lord of the
// rings". A year, as in release names, still counts as junk after the title.
func subtitled(long, short string) bool {
	rest, ok := strings.CutPrefix(long, short+" ")
	return ok && !seriesIndex.MatchString(rest)
}

func authorMatches(have, want []string) bool {
	surnames := map[string]bool{}
	for _, a := range have {
		if w := words(a); len(w) > 0 {
			surnames[w[len(w)-1]] = true
		}
		// "Weir, Andy" puts the surname first.
		if i := strings.Index(a, ","); i > 0 {
			if w := words(a[:i]); len(w) > 0 {
				surnames[w[len(w)-1]] = true
			}
		}
	}
	for _, a := range want {
		if w := words(a); len(w) > 0 && surnames[w[len(w)-1]] {
			return true
		}
	}
	return false
}

// UnmarshalJSON accepts year and position as numbers or strings, as the Python script did.
func (m *Meta) UnmarshalJSON(b []byte) error {
	var raw struct {
		Title       string          `json:"title"`
		Authors     []string        `json:"authors"`
		Series      *string         `json:"series"`
		Position    json.RawMessage `json:"position"`
		Year        json.RawMessage `json:"year"`
		Description *string         `json:"description"`
		Language    *string         `json:"language"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	*m = Meta{Title: raw.Title, Authors: raw.Authors}
	if raw.Series != nil {
		m.Series = *raw.Series
	}
	if raw.Description != nil {
		m.Description = *raw.Description
	}
	if raw.Language != nil {
		m.Language = *raw.Language
	}
	if s := scalar(raw.Year); s != "" {
		m.Year = s
	}
	if s := scalar(raw.Position); s != "" {
		p, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return fmt.Errorf("position %q is not a number", s)
		}
		m.Position = &p
	}
	return nil
}

func scalar(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var f float64
	if json.Unmarshal(raw, &f) == nil {
		return formatIndex(f)
	}
	return ""
}
