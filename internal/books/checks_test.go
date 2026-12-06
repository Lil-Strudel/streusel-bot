package books

import (
	"archive/zip"
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lil-Strudel/streusel-bot/internal/clients/shelfmark"
	"github.com/Lil-Strudel/streusel-bot/internal/epub"
	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

func testJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h)), nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCoverProblem(t *testing.T) {
	var pngBuf bytes.Buffer
	png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 800, 1200)))
	for name, tc := range map[string]struct {
		data []byte
		want string
	}{
		"good jpeg":   {testJPEG(t, 600, 900), ""},
		"good png":    {pngBuf.Bytes(), ""},
		"thumbnail":   {testJPEG(t, 200, 300), "only 200×300"},
		"landscape":   {testJPEG(t, 1200, 800), "not cover-shaped at 1200×800"},
		"not a image": {[]byte("<svg/>"), "unreadable"},
		"none":        {nil, "missing"},
	} {
		if got := coverProblem(tc.data); got != tc.want {
			t.Errorf("%s: coverProblem = %q, want %q", name, got, tc.want)
		}
	}
	if got := imageType(pngBuf.Bytes()); got != "image/png" {
		t.Errorf("imageType = %q", got)
	}
}

func touch(t *testing.T, root, rel string) {
	t.Helper()
	p := filepath.Join(root, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestOwned(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{
		"J.R.R. Tolkien/The Lord of the Rings/The Return of the King (1955)_1.epub",
		"J.R.R. Tolkien/Middle Earth/The Hobbit, or There and Back Again (1937).epub",
		"Brandon Sanderson/The Stormlight Archive/The Way of Kings (2010).epub",
		"Frank Herbert/Dune (1965)/notes.txt",
	} {
		touch(t, root, rel)
	}
	s := &Service{LibraryRoot: root}
	tolkien := []string{"J. R. R. Tolkien"}
	for _, tc := range []struct {
		book SearchBook
		want string
	}{
		{SearchBook{Title: "The Return of the King", Authors: tolkien}, "J.R.R. Tolkien/The Lord of the Rings/The Return of the King (1955)_1.epub"},
		{SearchBook{Title: "The Hobbit", Authors: tolkien}, "J.R.R. Tolkien/Middle Earth/The Hobbit, or There and Back Again (1937).epub"},
		{SearchBook{Title: "The Two Towers", Authors: tolkien}, ""},
		{SearchBook{Title: "The Lord of the Rings", Authors: tolkien}, ""},
		{SearchBook{Title: "The Way of Kings", Authors: []string{"Someone Else"}}, ""},
		{SearchBook{Title: "Dune", Authors: []string{"Frank Herbert"}}, ""},
	} {
		if got := s.Owned(tc.book); got != tc.want {
			t.Errorf("Owned(%q) = %q, want %q", tc.book.Title, got, tc.want)
		}
	}
}

func TestGetSkipsEbooksTheLibraryHas(t *testing.T) {
	sm := hailMary()
	h := newHarness(t, sm)
	touch(t, h.root, "Andy Weir/Project Hail Mary (2021)/Project Hail Mary (2021).epub")
	ctx := context.Background()
	h.svc.Find(ctx, FindArgs{Title: "Project Hail Mary", Format: Ebook})

	res, err := h.svc.Get(ctx, friend, []string{"hc-1"}, Ebook, "", Overrides{})
	if err != nil || len(res.Requests) != 0 || len(res.Owned) != 1 || !strings.Contains(res.Owned[0].Path, "Andy Weir") {
		t.Fatalf("get = %+v, %v", res, err)
	}
	res, err = h.svc.Get(ctx, friend, []string{"hc-1"}, Ebook, "", Overrides{Redownload: true})
	if err != nil || len(res.Requests) != 1 || len(res.Owned) != 0 {
		t.Fatalf("redownload = %+v, %v", res, err)
	}

	h.svc.Find(ctx, FindArgs{Title: "Project Hail Mary", Format: Audiobook})
	res, err = h.svc.Get(ctx, friend, []string{"hc-1"}, Audiobook, "", Overrides{})
	if err != nil || len(res.Requests) != 1 {
		t.Fatalf("an owned ebook blocked the audiobook: %+v, %v", res, err)
	}
}

func lotr(title string, pos float64) any {
	return map[string]any{"provider_id": title, "title": title, "authors": []any{"J.R.R. Tolkien"},
		"series_name": "The Lord of the Rings", "series_position": pos}
}

func TestFindSeriesSetsTheOmnibusAside(t *testing.T) {
	for name, tc := range map[string]struct {
		results []any
		want    []string
	}{
		"the real book 1 is in the results": {
			[]any{lotr("The Lord of the Rings", 1), lotr("The Fellowship of the Ring", 1), lotr("The Two Towers", 2), lotr("The Return of the King", 3)},
			[]string{"The Fellowship of the Ring", "The Two Towers", "The Return of the King"},
		},
		"book 1 is missing": {
			[]any{lotr("The Lord of the Rings", 1), lotr("The Two Towers", 2), lotr("The Return of the King", 3)},
			[]string{"The Two Towers", "The Return of the King"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			sm := &fakeShelfmark{search: map[string][]any{"The Lord of the Rings": tc.results}}
			h := newHarness(t, sm)
			res, err := h.svc.Find(context.Background(), FindArgs{Title: "The Lord of the Rings", Format: Ebook, Series: true})
			if err != nil || res.Kind != "series" || res.Omnibus == nil || res.Omnibus.Title != "The Lord of the Rings" {
				t.Fatalf("find = %+v, %v", res, err)
			}
			var got []string
			for _, b := range res.Series {
				got = append(got, b.Title)
			}
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("series = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCheckCover(t *testing.T) {
	h := newHarness(t, &fakeShelfmark{})
	st := state{Book: map[string]any{"cover_url": "/api/covers/hc_1?url=aGk="}}
	path := filepath.Join(h.root, "b.epub")

	writeEpub(t, path, "Dune", "Frank Herbert")
	h.sm.cover = testJPEG(t, 200, 300)
	if note := h.svc.checkCover(context.Background(), store.Request{ID: "r"}, path, st); note != "; cover replaced (it was missing)" {
		t.Errorf("a small cover should still beat none: %q", note)
	}

	h.sm.cover = testJPEG(t, 250, 375)
	if note := h.svc.checkCover(context.Background(), store.Request{ID: "r"}, path, st); !strings.Contains(note, "metadata cover is only 250×375") {
		t.Errorf("a barely bigger cover replaced a small one: %q", note)
	}

	h.sm.cover = testJPEG(t, 300, 450)
	if note := h.svc.checkCover(context.Background(), store.Request{ID: "r"}, path, st); note != "; cover replaced (it was only 200×300)" {
		t.Errorf("a cover half as tall again was not taken: %q", note)
	}

	h.sm.cover = testJPEG(t, 1000, 1500)
	if note := h.svc.checkCover(context.Background(), store.Request{ID: "r"}, path, st); note != "; cover replaced (it was only 300×450)" {
		t.Errorf("low-resolution cover kept: %q", note)
	}
	calls := len(h.sm.coverURLs)
	if note := h.svc.checkCover(context.Background(), store.Request{ID: "r"}, path, st); note != "" || len(h.sm.coverURLs) != calls {
		t.Errorf("a good cover was touched: %q", note)
	}
	if c, _, _ := epub.ReadCover(path); coverProblem(c.Data) != "" || h.sm.coverURLs[0] != "/api/covers/hc_1?url=aGk=" {
		t.Errorf("cover = %s, fetched %v", c.Name, h.sm.coverURLs)
	}
}

func TestFinishRepairsSwappedTitleAndAuthor(t *testing.T) {
	sm := hailMary()
	h := newHarness(t, sm)
	path := filepath.Join(h.root, "Andy Weir", "Project Hail Mary (2021)", "Project Hail Mary.epub")
	sm.cover = testJPEG(t, 600, 900)
	sm.inspect = func(map[string]any) map[string]any {
		return map[string]any{"inspected": true, "files": []any{map[string]any{"path": "Project Hail Mary.epub"}}, "plan": map[string]any{"is_pack": false}}
	}
	ctx := context.Background()
	h.svc.Find(ctx, FindArgs{Title: "Project Hail Mary", Format: Ebook})
	reqs, err := h.get(ctx, friend, []string{"hc-1"}, Ebook, "", Overrides{})
	if err != nil || len(reqs) != 1 {
		t.Fatalf("get = %+v, %v", reqs, err)
	}
	writeEpub(t, path, "Andy Weir", "Project Hail Mary: A Novel")
	sm.statuses = []shelfmark.Status{
		{},
		{"complete": {"$LAST": {Title: "Project Hail Mary", Progress: 100, DownloadPath: path}}},
	}
	h.run()

	r := h.request(reqs[0].ID)
	if r.Stage != store.StageAvailable || !strings.Contains(r.Detail, "title and author were swapped") || len(h.alerts) != 0 {
		t.Fatalf("request = %s %q, alerts = %v", r.Stage, r.Detail, h.alerts)
	}
	opf, _ := epub.ReadOPF(path)
	rep, _ := epub.ReportOf(opf)
	if rep.Title != "Project Hail Mary" || len(rep.Authors) != 1 || rep.Authors[0] != "Andy Weir" {
		t.Errorf("not repaired: %q by %v", rep.Title, rep.Authors)
	}
}

func TestBetterCover(t *testing.T) {
	for name, tc := range map[string]struct {
		cur, repl []byte
		want      bool
	}{
		"midnight sun":               {testJPEG(t, 100, 151), testJPEG(t, 311, 500), true},
		"same size":                  {testJPEG(t, 321, 500), testJPEG(t, 321, 500), false},
		"thumbnail for a cover":      {testJPEG(t, 330, 500), testJPEG(t, 128, 201), false},
		"square for a small cover":   {testJPEG(t, 175, 280), testJPEG(t, 500, 500), false},
		"good for a small cover":     {testJPEG(t, 318, 474), testJPEG(t, 1500, 2265), true},
		"anything readable for none": {nil, testJPEG(t, 128, 192), true},
		"unreadable replacement":     {nil, []byte("x"), false},
	} {
		if got := betterCover(tc.cur, tc.repl); got != tc.want {
			t.Errorf("%s: betterCover = %v, want %v", name, got, tc.want)
		}
	}
}

// writeMisdeclaredEpub writes an epub that declares a logo as its cover, through a prefixed
// meta, and shows the real cover only on its cover page.
func writeMisdeclaredEpub(t *testing.T, path string, cover, logo []byte) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	f, _ := os.Create(path)
	z := zip.NewWriter(f)
	w, _ := z.CreateHeader(&zip.FileHeader{Name: "mimetype", Method: zip.Store})
	w.Write([]byte("application/epub+zip"))
	for name, body := range map[string][]byte{
		"META-INF/container.xml": []byte(`<container><rootfiles><rootfile full-path="OEBPS/content.opf"/></rootfiles></container>`),
		"OEBPS/content.opf": []byte(`<package version="2.0" xmlns="http://www.idpf.org/2007/opf">
  <opf:metadata xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:opf="http://www.idpf.org/2007/opf">
    <dc:title>Fins are Forever</dc:title><dc:creator>Tera Lynn Childs</dc:creator>
    <opf:meta name="cover" content="cover-image" />
  </opf:metadata>
  <manifest>
    <item id="cover" href="cover.html" media-type="application/xhtml+xml" />
    <item id="logo" href="images/cover.jpg" media-type="image/jpeg" />
    <item id="cover-image" href="images/logo.jpg" media-type="image/jpeg" />
  </manifest>
  <guide><reference type="cover" title="Cover" href="cover.html" /></guide>
</package>`),
		"OEBPS/cover.html":       []byte(`<html><body><img src="images/cover.jpg"/></body></html>`),
		"OEBPS/images/cover.jpg": cover,
		"OEBPS/images/logo.jpg":  logo,
	} {
		w, _ := z.Create(name)
		w.Write(body)
	}
	z.Close()
	f.Close()
}

func TestCheckCoverPrefersTheBooksOwnCover(t *testing.T) {
	h := newHarness(t, &fakeShelfmark{})
	path := filepath.Join(h.root, "fins.epub")
	writeMisdeclaredEpub(t, path, testJPEG(t, 843, 1275), testJPEG(t, 287, 43))
	h.sm.cover = testJPEG(t, 331, 500)
	st := state{Book: map[string]any{"cover_url": "/api/covers/hc_1?url=aGk="}}

	if note := h.svc.checkCover(context.Background(), store.Request{ID: "r"}, path, st); note != "; cover fixed (it was only 287×43; now the book's own)" {
		t.Fatalf("note = %q", note)
	}
	if len(h.sm.coverURLs) != 0 {
		t.Error("fetched a metadata cover although the book had a good one")
	}
	c, _, _ := epub.ReadCover(path)
	if w, h, _ := coverSize(c.Data); c.Name != "OEBPS/images/cover.jpg" || w != 843 || h != 1275 {
		t.Errorf("declared = %s %d×%d", c.Name, w, h)
	}
}

func TestCheckCoverTakesABetterMetadataCoverOverTheBooksSmallOne(t *testing.T) {
	h := newHarness(t, &fakeShelfmark{})
	path := filepath.Join(h.root, "fins.epub")
	writeMisdeclaredEpub(t, path, testJPEG(t, 200, 300), testJPEG(t, 287, 43))
	h.sm.cover = testJPEG(t, 1000, 1500)
	st := state{Book: map[string]any{"cover_url": "/api/covers/hc_1?url=aGk="}}

	if note := h.svc.checkCover(context.Background(), store.Request{ID: "r"}, path, st); note != "; cover replaced (it was only 287×43)" {
		t.Fatalf("note = %q", note)
	}
	c, _, _ := epub.ReadCover(path)
	if w, _, _ := coverSize(c.Data); c.Name != "OEBPS/streusel-cover.jpg" || w != 1000 {
		t.Errorf("declared = %s, width %d", c.Name, w)
	}
	covers, _ := epub.Covers(path)
	for _, cv := range covers {
		if cv.Name == "OEBPS/images/logo.jpg" {
			if w, _, _ := coverSize(cv.Data); w != 287 {
				t.Error("the logo was overwritten")
			}
		}
	}
}
