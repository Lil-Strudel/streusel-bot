package epub

import (
	"archive/zip"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const container = `<?xml version="1.0"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles>
</container>`

func pkg(metadata, manifest string) string {
	return `<?xml version="1.0" encoding="utf-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="uid">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:opf="http://www.idpf.org/2007/opf">
` + metadata + `
  </metadata>
  <manifest>
` + manifest + `
  </manifest>
  <spine><itemref idref="c1"/></spine>
</package>`
}

func pos(f float64) *float64 { return &f }

var cases = []struct {
	name string
	opf  string
	meta Meta
}{
	{
		name: "release name as title, narrator listed as author",
		opf: pkg(`    <dc:title>Project.Hail.Mary.2021.RETAIL.EPUB</dc:title>
    <dc:creator id="cre1">Andy Weir</dc:creator>
    <meta refines="#cre1" property="role">aut</meta>
    <dc:language>en-US</dc:language>
    <meta name="calibre:title_sort" content="Project Hail Mary"/>`,
			`    <item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/>`),
		meta: Meta{Title: "Project Hail Mary", Authors: []string{"Andy Weir", "Ray Porter"}, Year: "2021", Language: "en",
			Description: "A lone astronaut & a mystery <in space>."},
	},
	{
		name: "series from calibre metas and collections replaced",
		opf: pkg(`    <dc:title>Let the Sky Fall</dc:title>
    <dc:creator>Shannon Messenger</dc:creator>
    <dc:creator>Someone Else</dc:creator>
    <meta name="calibre:series" content="Wrong Series"/>
    <meta name="calibre:series_index" content="9"/>
    <meta property="belongs-to-collection" id="col1">Old Collection</meta>
    <meta refines="#col1" property="collection-type">series</meta>
    <dc:date/>
    <dc:description></dc:description>`,
			`    <item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/>`),
		meta: Meta{Title: "Let the Sky Fall", Authors: []string{"Shannon Messenger"}, Series: "Sky Fall", Position: pos(1),
			Year: "2012", Language: "en", Description: "Vane survives a tornado."},
	},
	{
		name: "fractional position, author link map, quotes in series",
		opf: pkg(`    <dc:title>Novella</dc:title>
    <dc:creator opf:role="aut">Brandon Sanderson</dc:creator>
    <meta name="calibre:author_link_map" content="{}"/>
    <dc:date>2019-01-01T00:00:00+00:00</dc:date>
    <dc:date>2020</dc:date>
    <dc:description>Already has one.</dc:description>`,
			`    <item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/>`),
		meta: Meta{Title: "Edgedancer", Authors: []string{"Brandon Sanderson"}, Series: `The "Stormlight" Archive`, Position: pos(2.5),
			Year: "2016", Language: "en", Description: "Should not replace."},
	},
	{
		name: "standalone removes series, no matching surname keeps first author",
		opf: pkg(`    <dc:title>Thing</dc:title>
    <dc:creator>Unknown</dc:creator>
    <meta name="calibre:series" content="Bogus"/>`,
			`    <item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/>`),
		meta: Meta{Title: "The Thing", Authors: []string{"Jane Doe", "John Roe"}, Language: "de"},
	},
	{
		name: "no creators at all, no date, no language",
		opf: pkg(`    <dc:title>Bare</dc:title>`,
			`    <item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/>`),
		meta: Meta{Title: "Bare Book", Authors: []string{"A. N. Author"}, Series: "S", Position: pos(0), Year: "1999", Language: "fr"},
	},
	{
		name: "broken cover meta repaired from cover-image property",
		opf: pkg(`    <dc:title>Cover</dc:title>
    <dc:creator>Ann Leckie</dc:creator>
    <meta name="cover" content="missing"/>`,
			`    <item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/>
    <item href="img.jpg" id="img-cover" media-type="image/jpeg" properties="cover-image"/>`),
		meta: Meta{Title: "Ancillary Justice", Authors: []string{"Ann Leckie"}},
	},
	{
		name: "broken cover meta repaired from image named cover",
		opf: pkg(`    <dc:title>Cover</dc:title>
    <meta content="nothing" name="cover"/>`,
			`    <item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/>
    <item id="pic" href="images/cover.png" media-type="image/png"/>`),
		meta: Meta{Title: "Cover Two"},
	},
	{
		name: "broken cover meta with no image is dropped",
		opf: pkg(`    <dc:title>Cover</dc:title>
    <meta name="cover" content="nothing"/>`,
			`    <item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/>`),
		meta: Meta{Title: "No Cover"},
	},
	{
		name: "valid cover left alone, prefixed metadata element",
		opf: strings.Replace(strings.Replace(pkg(`    <dc:title>Ok</dc:title>
    <meta name="cover" content="c1"/>`,
			`    <item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/>`), "<metadata", "<opf:metadata", 1), "</metadata>", "</opf:metadata>", 1),
		meta: Meta{Title: "Ok & Fine", Authors: []string{"Ursula K. Le Guin"}, Language: "en"},
	},
	{
		name: "unicode and entities",
		opf: pkg(`    <dc:title>Der Schwarm</dc:title>
    <dc:creator>Frank Sch&#228;tzing</dc:creator>
    <dc:language>de</dc:language>`,
			`    <item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/>`),
		meta: Meta{Title: "Der Schwarm", Authors: []string{"Frank Schätzing"}, Year: "2004", Language: "de", Description: "Meer — Tiefe."},
	},
}

func writeEpub(t *testing.T, path, opf string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	w, _ := z.CreateHeader(&zip.FileHeader{Name: "mimetype", Method: zip.Store})
	w.Write([]byte("application/epub+zip"))
	for name, body := range map[string]string{
		"META-INF/container.xml": container,
		"OEBPS/content.opf":      opf,
		"OEBPS/c1.xhtml":         "<html><body><p>hi</p></body></html>",
	} {
		w, _ := z.Create(name)
		w.Write([]byte(body))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
}

func pythonMeta(m Meta) string {
	v := map[string]any{"title": m.Title, "authors": m.Authors, "series": nil, "position": nil, "year": nil,
		"description": m.Description, "language": m.Language}
	if m.Series != "" {
		v["series"] = m.Series
	}
	if m.Position != nil {
		v["position"] = *m.Position
	}
	if m.Year != "" {
		v["year"] = m.Year
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func TestMatchesPython(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed; the differential test needs it")
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			goPath, pyPath := filepath.Join(dir, "go.epub"), filepath.Join(dir, "py.epub")
			writeEpub(t, goPath, tc.opf)
			writeEpub(t, pyPath, tc.opf)

			report, err := Fix(goPath, tc.meta)
			if err != nil {
				t.Fatalf("Fix: %v", err)
			}
			out, err := exec.Command(python, "-I", "testdata/epub-metadata.py", pyPath, pythonMeta(tc.meta)).CombinedOutput()
			if err != nil {
				t.Fatalf("python: %v\n%s", err, out)
			}

			goOPF, err := ReadOPF(goPath)
			if err != nil {
				t.Fatal(err)
			}
			pyOPF, err := ReadOPF(pyPath)
			if err != nil {
				t.Fatal(err)
			}
			if goOPF != pyOPF {
				t.Errorf("OPF differs\n--- go\n%s\n--- python\n%s", goOPF, pyOPF)
			}
			if report.String() != string(out) {
				t.Errorf("report differs\n--- go\n%s--- python\n%s", report, out)
			}
		})
	}
}

func TestFixKeepsMimetypeFirstAndStored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "b.epub")
	writeEpub(t, path, cases[0].opf)
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := Fix(path, cases[0].meta); err != nil {
		t.Fatal(err)
	}
	z, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	if first := z.File[0]; first.Name != "mimetype" || first.Method != zip.Store {
		t.Errorf("first entry = %s (method %d), want stored mimetype", first.Name, first.Method)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, want 0640", info.Mode().Perm())
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Errorf("temp file left behind: %v", entries)
	}
}

func TestFixLeavesFileOnBadPackage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "b.epub")
	writeEpub(t, path, `<package><nometadata/></package>`)
	before, _ := os.ReadFile(path)
	if _, err := Fix(path, Meta{Title: "x"}); err == nil {
		t.Fatal("want error for a package without metadata")
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Error("file changed despite the error")
	}
}

func TestMatches(t *testing.T) {
	r := Report{Title: "The Martian: A Novel", Authors: []string{"Weir, Andy"}}
	for _, tc := range []struct {
		title   string
		authors []string
		want    bool
	}{
		{"Martian", []string{"Andy Weir"}, true},
		{"The Martian", []string{"A. Weir"}, true},
		{"Artemis", []string{"Andy Weir"}, false},
		{"The Martian", []string{"Matt Damon"}, false},
	} {
		if got := Matches(r, tc.title, tc.authors); got != tc.want {
			t.Errorf("Matches(%q, %v) = %v, want %v", tc.title, tc.authors, got, tc.want)
		}
	}
}

func TestMatchesSeriesPrefix(t *testing.T) {
	tolkien := []string{"J.R.R. Tolkien"}
	for _, tc := range []struct {
		have, want string
		ok         bool
	}{
		{"The Lord of the Rings 3 - The Return of the King", "The Return of the King", true},
		{"Stormlight Archive 1: The Way of Kings", "The Way of Kings", true},
		{"The Lord of the Rings 3 – The Return of the King", "The Two Towers", false},
		{"Before the Storm", "Storm", false},
		{"Last-Minute Plans", "Minute Plans", false},
		{"The Lord of the Rings 3 - The Return of the King", "The Lord of the Rings", false},
		{"The Hobbit, or There and Back Again", "The Hobbit", true},
		{"The.Lord.of.the.Rings.1954.RETAIL", "The Lord of the Rings", true},
	} {
		r := Report{Title: tc.have, Authors: []string{"J. R. R. Tolkien"}}
		if got := Matches(r, tc.want, tolkien); got != tc.ok {
			t.Errorf("Matches(%q, %q) = %v, want %v", tc.have, tc.want, got, tc.ok)
		}
	}
}

func TestMetaJSON(t *testing.T) {
	var m Meta
	if err := json.Unmarshal([]byte(`{"title":"X","authors":["A"],"series":"S","position":2,"year":2016,"description":null,"language":"en"}`), &m); err != nil {
		t.Fatal(err)
	}
	if m.Year != "2016" || m.Position == nil || *m.Position != 2 || m.Series != "S" {
		t.Errorf("meta = %+v", m)
	}
	if err := json.Unmarshal([]byte(`{"title":"X","position":"1.5","year":"2001","series":null}`), &m); err != nil || *m.Position != 1.5 || m.Year != "2001" || m.Series != "" {
		t.Errorf("meta = %+v, %v", m, err)
	}
}

func TestMatchesSwapped(t *testing.T) {
	swapped := Report{Title: "J. R. R. Tolkien", Authors: []string{"The Silmarillion Illustrated by Ted Nasmith"}}
	tolkien := []string{"J.R.R. Tolkien"}
	if Matches(swapped, "The Silmarillion", tolkien) || !MatchesSwapped(swapped, "The Silmarillion", tolkien) {
		t.Error("swapped title and author not recognised")
	}
	if MatchesSwapped(swapped, "The Hobbit", tolkien) || MatchesSwapped(swapped, "The Silmarillion", []string{"Ted Nasmith"}) {
		t.Error("a different book passed as swapped")
	}
	if MatchesSwapped(swapped, "The Silmarillion", nil) {
		t.Error("swapped without a wanted author to check")
	}
}
