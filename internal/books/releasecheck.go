package books

import (
	"fmt"

	"github.com/dlclark/regexp2"
	"math"
	"sort"
	"strconv"
	"strings"
)

// ContentType is what Shelfmark calls an ebook or an audiobook download.
type ContentType string

const (
	Ebook     ContentType = "ebook"
	Audiobook ContentType = "audiobook"
)

// Candidate is one release with what the checks found wrong with it. A release with no
// problems is safe to download.
type Candidate struct {
	Index    int
	Format   any
	Release  map[string]any
	Problems []string
	rank     int
}

func (c Candidate) OK() bool { return len(c.Problems) == 0 }

// SoftOnly reports whether every problem is one a requester may knowingly accept. Anything
// that suggests a different book, several books, a bad copy or another language is not.
func (c Candidate) SoftOnly() bool {
	for _, p := range c.Problems {
		if p != "author not in name" && p != "smaller than other copies" {
			return false
		}
	}
	return true
}

// Row is the runbook's TSV line: index, format, protocol, seeders, size, check, release name.
func (c Candidate) Row() string {
	check := "OK"
	if !c.OK() {
		check = strings.Join(c.Problems, "; ")
	}
	r := c.Release
	return tsv(c.Index, orElse(c.Format, "?"), r["protocol"], orElse(r["seeders"], "-"), orElse(r["size"], "?"), check, r["title"])
}

var (
	reAmp        = rx(`&amp;`)
	reAnd        = rx(`\s*&\s*`)
	reA          = rx(`[àáâãäå]`)
	reE          = rx(`[èéêë]`)
	reI          = rx(`[ìíîï]`)
	reO          = rx(`[òóôõöø]`)
	reU          = rx(`[ùúûü]`)
	reN          = rx(`ñ`)
	reC          = rx(`ç`)
	reQuote      = rx(`\\?[\x27’` + "`" + `]`)
	reSpace      = rx(`[._\s]+`)
	reNonAlnum   = rx(`[^a-z0-9]+`)
	reEpubWord   = rx(`\bepub\b`)
	reFormatWord = rx(`\b(epub|azw3|mobi|pdf|m4b|mp3|m4a|cbz|cbr|djvu|fb2)\b`)
	reNumbered   = rx(`(?:#|\bbook ?|\bbk ?|\bvol(?:ume)? ?)(\d+)`)
	reRange      = rx(`(\bbooks?|\bvols?|\bvolumes?|#) ?\d+ ?(-|to|&|and) ?\d+|complete (series|collection|saga|set)`)
	reWebSerial  = rx(`royalroad|wattpad|archiveofourown|fanfiction|scribblehub`)
)

func norm(s string) string {
	s = asciiDowncase(s)
	s = gsub(reAmp, s, "&")
	s = gsub(reAnd, s, " and ")
	s = gsub(reA, s, "a")
	s = gsub(reE, s, "e")
	s = gsub(reI, s, "i")
	s = gsub(reO, s, "o")
	s = gsub(reU, s, "u")
	s = gsub(reN, s, "n")
	s = gsub(reC, s, "c")
	s = gsub(reQuote, s, "")
	return gsub(reSpace, s, " ")
}

func words(s string) []string {
	var out []string
	for _, w := range strings.Split(gsub(reNonAlnum, norm(s), " "), " ") {
		if w != "" {
			out = append(out, w)
		}
	}
	return out
}

func stop(w string) bool {
	return inlist(w, []string{"the", "a", "an", "of", "and", "to", "in", "on", "for", "by"})
}

// phrase matches a title's words in order, with any punctuation between them and stop words
// optional.
func phrase(s string) string {
	ws := words(s)
	var b strings.Builder
	for k, w := range ws {
		switch {
		case k == len(ws)-1:
			b.WriteString(w)
		case stop(w):
			b.WriteString("(?:" + w + "[^a-z0-9]+)?")
		default:
			b.WriteString(w + "[^a-z0-9]+")
		}
	}
	return b.String()
}

// tagged reports whether s names language word w as a tag, like "(German Edition)" or
// "SWEDISH.RETAIL", rather than as part of a title.
func tagged(s, w string) bool { return test(taggedRes[w], s) }

var taggedRes = func() map[string]*regexp2.Regexp {
	m := map[string]*regexp2.Regexp{}
	for _, ws := range languageWords {
		for _, w := range ws {
			m[w] = rx(`(?:^|[-–—:()\[\]{}|,/~+]\s*)` + w + `\b|\b` + w + `(?=\s*(?:$|[-–—()\[\]{}|,/~+]|\d` +
				`|(?:edition|version|ebook|epub|mobi|azw3|pdf|retail|translation|language|audiobook|m4b|mp3|unabridged)\b))`)
		}
	}
	return m
}()

// A trilogy's volume 3 is one book; the series kind only marks a pack when no single volume
// is named. Metadata often files the series under a translated name, so the word cannot be
// expected among the book's own.
var seriesKinds = []string{"trilogy", "duology"}

var (
	generic   = []string{"edition", "deluxe", "illustrated", "anniversary", "annotated", "novel", "special", "collector", "collectors", "unabridged", "book", "volume", "vol", "part"}
	packWords = []string{"collection", "coleccion", "omnibus", "boxset", "box", "boxed", "bundle", "books", "tomos", "integrale", "trilogy", "duology", "anthology", "compendium"}
	badWords  = []string{"sample", "excerpt", "preview", "teaser", "summary", "sparknotes", "cliffsnotes", "workbook", "guide", "analysis",
		"abridged", "condensed", "dramatized", "dramatised", "dramatization", "dramatisation", "radio", "bbc", "cast",
		"graphic", "graphicaudio", "comic", "comics", "manga", "adaptation", "dcp", "webp", "ocr", "scan", "scanned",
		"discussion", "720p", "1080p", "2160p", "x264", "x265", "hevc", "bluray", "webrip", "season"}
	languageWords = map[string][]string{
		"en": {"english", "eng"}, "de": {"german", "deutsch", "ger"}, "fr": {"french", "francais", "vf"},
		"es": {"spanish", "espanol", "espa", "castellano", "spa"}, "it": {"italian", "italiano", "ita"}, "nl": {"dutch", "nederlands"},
		"pt": {"portuguese", "portugues"}, "ru": {"russian"}, "pl": {"polish", "polski"}, "ca": {"catalan", "catala", "catal"},
		"sv": {"swedish", "svenska"}, "da": {"danish", "dansk"}, "no": {"norwegian", "norsk"}, "fi": {"finnish", "suomi"},
		"cs": {"czech", "cesky"}, "hu": {"hungarian", "magyar"}, "tr": {"turkish", "turkce"},
	}
)

type similar struct {
	title string
	words []string
}

// CheckReleases is the runbook's step 2. book is the `book` object of /api/releases, releases
// its `releases` array and search the `books` of the step 1 search. It drops releases in the
// wrong format, dead torrents and releases tagged with another language, then sorts the rest
// best first. The best release is the first one whose OK() is true.
func CheckReleases(ct ContentType, lang string, book map[string]any, releases []any, search []any) []Candidate {
	var authors [][]string
	for _, a := range strs(book["authors"]) {
		var long []string
		for _, w := range words(a) {
			if len(w) >= 3 {
				long = append(long, w)
			}
		}
		if len(long) > 0 {
			authors = append(authors, long)
		}
	}

	title := str(book["title"])
	seriesName, hasSeries := book["series_name"].(string)
	parts := strings.Split(title, ":")
	var phrases []string
	sources := []string{title}
	if len(parts) == 2 && len(words(parts[0])) > 0 && allin(words(parts[0]), words(seriesName)) {
		sources = append(sources, parts[1])
	}
	for _, s := range sources {
		if p := phrase(s); p != "" {
			phrases = append(phrases, p)
		}
	}

	before := `(?:^|[-–—:()\[\]{}|,/~+]\s*`
	after := `(?=\s*[-–—()\[\]{}|,/~+]|\s*$|\s*:\s*(?:(?:book|bk|vol|volume|(?:an? )?(?:novel|novella|short story|fable|memoir))\b|[(\[])` +
		`|\s*:[^:]*\b(?:book|bk|vol|volume) ?\d` +
		`|\s+(?:by|epub|mobi|azw3|ebook|retail|unabridged|audiobook|m4b|mp3|\d+ ?kbps|(?:19|20)\d\d)\b`
	for _, a := range authors {
		for _, w := range a {
			before += `|\b` + w + `\s+`
			after += `|\s+(?:and |& )?` + w + `\b`
		}
	}
	before += ")"
	after += ")"
	var titleRes []func(string) bool
	for _, p := range phrases {
		re := rx(before + p + after)
		titleRes = append(titleRes, func(s string) bool { return test(re, s) })
	}

	ours := words(strings.Join([]string{title, seriesName, strings.Join(strs(book["authors"]), " ")}, " "))

	var similars []similar
	for _, other := range search {
		if jqEqual(field(other, "provider_id"), book["provider_id"]) {
			continue
		}
		t := str(field(other, "title"))
		var ws []string
		for _, w := range words(t) {
			if !stop(w) {
				ws = append(ws, w)
			}
		}
		for _, w := range ws {
			if !inlist(w, ours) && !inlist(w, generic) {
				similars = append(similars, similar{t, ws})
				break
			}
		}
	}

	var foreign []string
	for code, ws := range languageWords {
		if code != lang {
			foreign = append(foreign, ws...)
		}
	}

	rank := map[string]int{"epub": 0}
	if ct == Audiobook {
		rank = map[string]int{"m4b": 0, "mp3": 1, "m4a": 2}
	}

	var seriesNums func(string) []float64
	if hasSeries {
		re := rx(phrase(seriesName) + ` (\d{1,2})\b`)
		seriesNums = func(raw string) []float64 { return numbers(scan(re, raw)) }
	}
	position, hasPosition := num(book["series_position"])

	var cands []Candidate
	for i, v := range releases {
		r, _ := v.(map[string]any)
		if r == nil {
			continue
		}
		rtitle := str(r["title"])
		var format any
		if ct == Ebook && test(reEpubWord, asciiDowncase(rtitle)) {
			format = "epub"
		} else if f := orElse(r["format"], nil); f != nil {
			format = f
		} else if m := scan(reFormatWord, asciiDowncase(rtitle)); len(m) > 0 {
			format = m[0]
		}
		rk := 5
		if format != nil {
			k, ok := rank[asciiDowncase(tostring(format))]
			if !ok {
				continue
			}
			rk = k
		}
		if seeders, _ := num(orElse(r["seeders"], 0.0)); r["protocol"] == "torrent" && seeders < 1 {
			continue
		}
		if l := r["language"]; l != nil && l != lang {
			continue
		}

		names := []string{rtitle, tostring(orElse(field(r, "extra", "book_title"), ""))}
		text := strings.Join([]string{names[0], names[1], tostring(orElse(field(r, "extra", "author"), ""))}, " ")
		hay := words(text)
		raw := norm(text)
		nums := numbers(scan(reNumbered, raw))
		if seriesNums != nil {
			nums = append(nums, seriesNums(raw)...)
		}

		var problems []string
		titleFound := false
		for _, match := range titleRes {
			for _, n := range names {
				if match(norm(n)) {
					titleFound = true
				}
			}
		}
		if !titleFound {
			problems = append(problems, "title not in name")
		}
		authorFound := len(authors) == 0
		for _, a := range authors {
			if allin(a, hay) {
				authorFound = true
			}
		}
		if !authorFound {
			problems = append(problems, "author not in name")
		}
		for _, s := range similars {
			if allin(s.words, hay) {
				problems = append(problems, "looks like "+s.title)
			}
		}
		if hasPosition && len(nums) > 0 && !containsNum(nums, math.Floor(position)) {
			got := make([]string, len(nums))
			for k, n := range nums {
				got[k] = formatNumber(n)
			}
			want := position
			if want == math.Floor(want) {
				want = math.Floor(want)
			}
			problems = append(problems, fmt.Sprintf("series #%s, want #%s", strings.Join(got, ","), formatNumber(want)))
		}
		several := test(reRange, raw)
		oneVolume := hasPosition && len(nums) > 0 && allEqual(nums, math.Floor(position))
		for _, w := range packWords {
			if inlist(w, hay) && !inlist(w, ours) && !(oneVolume && inlist(w, seriesKinds)) {
				several = true
			}
		}
		if several {
			problems = append(problems, "several books")
		}
		for _, w := range badWords {
			if inlist(w, hay) && !inlist(w, ours) {
				problems = append(problems, "bad copy: "+w)
			}
		}
		otherLanguage := false
		for _, w := range foreign {
			if inlist(w, ours) {
				continue
			}
			for _, n := range names {
				if tagged(norm(n), w) {
					otherLanguage = true
				}
			}
		}
		if otherLanguage {
			problems = append(problems, "other language")
		}
		if files, ok := tonumber(orElse(field(r, "extra", "files"), 0.0)); ct == Ebook && ok && files > float64(ebookFileLimit(r)) {
			problems = append(problems, fmt.Sprintf("several books (%s files)", tostring(field(r, "extra", "files"))))
		}
		if test(reWebSerial, asciiDowncase(tostring(orElse(field(r, "extra", "publisher"), "")))) {
			problems = append(problems, "bad copy: web serial")
		}
		cands = append(cands, Candidate{Index: i, Format: format, Release: r, Problems: problems, rank: rk})
	}

	var sizes []float64
	for _, c := range cands {
		if s, ok := num(c.Release["size_bytes"]); c.OK() && ok && s > 0 {
			sizes = append(sizes, s)
		}
	}
	sort.Float64s(sizes)
	var median, ref float64
	if len(sizes) > 0 {
		median = sizes[len(sizes)/2]
		ref = math.Inf(-1)
		for _, s := range sizes {
			if s <= 2.5*median && s > ref {
				ref = s
			}
		}
	}
	for i := range cands {
		size, ok := num(cands[i].Release["size_bytes"])
		if !ok {
			continue
		}
		var p string
		switch {
		case ct == Ebook && size < 100000:
			p = "too small"
		case ct == Ebook && size > 100000000:
			p = "too big for one ebook"
		case ct == Audiobook && size < 100000000:
			p = "small for an audiobook"
		case ct == Audiobook && len(sizes) >= 2 && size < 0.67*ref:
			p = "smaller than other copies"
		case ct == Audiobook && len(sizes) >= 3 && size > 3*median:
			p = "much bigger than other copies"
		}
		if p != "" {
			cands[i].Problems = append(cands[i].Problems, p)
		}
	}

	sort.SliceStable(cands, func(a, b int) bool {
		x, y := cands[a], cands[b]
		if x.OK() != y.OK() {
			return x.OK()
		}
		if x.rank != y.rank {
			return x.rank < y.rank
		}
		if xt, yt := x.Release["protocol"] == "torrent", y.Release["protocol"] == "torrent"; xt != yt {
			return !xt
		}
		xs, _ := num(orElse(x.Release["seeders"], 0.0))
		ys, _ := num(orElse(y.Release["seeders"], 0.0))
		if xs != ys {
			return xs > ys
		}
		xd, _ := num(orElse(field(x.Release, "extra", "downloads"), 0.0))
		yd, _ := num(orElse(field(y.Release, "extra", "downloads"), 0.0))
		return xd > yd
	})
	return cands
}

func strs(v any) []string {
	l, _ := v.([]any)
	out := make([]string, 0, len(l))
	for _, x := range l {
		out = append(out, tostring(x))
	}
	return out
}

func numbers(ss []string) []float64 {
	var out []float64
	for _, s := range ss {
		if n, err := strconv.ParseFloat(s, 64); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func allEqual(ns []float64, x float64) bool {
	for _, n := range ns {
		if n != x {
			return false
		}
	}
	return true
}

func containsNum(ns []float64, x float64) bool {
	for _, n := range ns {
		if n == x {
			return true
		}
	}
	return false
}

// InspectProblems is the runbook's step 3 check of what Shelfmark found inside a download.
// It returns "UNCHECKED" when the download cannot be looked inside, "OK" when it looks right,
// and the problems otherwise.
func InspectProblems(ct ContentType, inspect map[string]any) string {
	if e := inspect["error"]; truthy(e) {
		return "error: " + tostring(e)
	}
	if inspect["inspected"] != true {
		return "UNCHECKED"
	}
	good := []string{"epub"}
	if ct == Audiobook {
		good = []string{"m4b", "mp3", "m4a", "mp4", "flac", "ogg", "opus", "aac", "wma", "wav"}
	}
	danger := []string{"exe", "msi", "bat", "cmd", "scr", "com", "lnk", "js", "vbs", "ps1", "jar", "apk", "dll", "iso", "sh"}
	var exts []string
	files, _ := inspect["files"].([]any)
	for _, f := range files {
		parts := strings.Split(asciiDowncase(tostring(field(f, "path"))), ".")
		if len(parts) > 1 {
			exts = append(exts, parts[len(parts)-1])
		} else {
			exts = append(exts, "")
		}
	}
	found := map[string]bool{}
	for _, e := range exts {
		if inlist(e, danger) {
			found[e] = true
		}
	}
	var problems []string
	if len(found) > 0 {
		var fs []string
		for e := range found {
			fs = append(fs, e)
		}
		sort.Strings(fs)
		problems = append(problems, "dangerous files: "+strings.Join(fs, ","))
	}
	hasBook := false
	for _, e := range exts {
		if inlist(e, good) {
			hasBook = true
		}
	}
	if !hasBook {
		problems = append(problems, "no book file inside")
	}
	plan := field(inspect, "plan")
	if truthy(field(plan, "is_pack")) {
		books, _ := field(plan, "books").([]any)
		positions := map[string]bool{}
		for _, b := range books {
			if p := field(b, "series_position"); p != nil {
				positions[tostring(p)] = true
			}
		}
		if ct == Ebook || len(positions) >= 2 {
			problems = append(problems, fmt.Sprintf("contains %d books", len(books)))
		}
	}
	if len(problems) == 0 {
		return "OK"
	}
	return strings.Join(problems, "; ")
}

// ebookFileLimit is how many files one ebook's release may hold before it looks like several
// books. Private trackers ship one book in every format they have (epub, mobi, azw3, pdf),
// so each format the indexer lists allows one more file.
func ebookFileLimit(r map[string]any) int {
	formats, _ := field(r, "extra", "formats").([]any)
	return max(3, len(formats)+2)
}
