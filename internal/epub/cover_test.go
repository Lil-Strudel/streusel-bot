package epub

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeEpubFiles(t *testing.T, path string, files map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	w, _ := z.CreateHeader(&zip.FileHeader{Name: "mimetype", Method: zip.Store})
	w.Write([]byte("application/epub+zip"))
	files["META-INF/container.xml"] = container
	for name, body := range files {
		w, _ := z.Create(name)
		w.Write([]byte(body))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
}

const epub2Cover = `<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf" version="2.0">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Dune</dc:title><meta name="cover" content="img"/></metadata>
<manifest><item id="img" href="images/My%20Cover.jpg" media-type="image/jpeg"/><item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/></manifest>
<spine><itemref idref="c1"/></spine></package>`

const epub3Cover = `<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Dune</dc:title><meta name="cover" content="c1"/></metadata>
<manifest><item id="cv" href="art.png" media-type="image/png" properties="cover-image"/><item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/></manifest>
<spine><itemref idref="c1"/></spine></package>`

const noCover = `<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf" version="2.0">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Dune</dc:title></metadata>
<manifest><item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/></manifest>
<spine><itemref idref="c1"/></spine></package>`

// finsPackage is how a HarperCollins epub in the library declares its cover: a prefixed meta
// naming the item with id "cover-image", which is the imprint's logo, while the real cover is
// only shown on the cover page.
const finsPackage = `<?xml version="1.0" encoding="utf-8"?>
<package version="2.0" unique-identifier="a1" xmlns="http://www.idpf.org/2007/opf">
  <opf:metadata xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:opf="http://www.idpf.org/2007/opf">
    <dc:title>Fins are Forever</dc:title>
    <opf:meta name="cover" content="cover-image" />
  </opf:metadata>
  <manifest>
    <item id="cover" href="cover.html" media-type="application/xhtml+xml" />
    <item id="logo" href="images/cover.jpg" media-type="image/jpeg" />
    <item id="cover-image" href="images/logo.jpg" media-type="image/jpeg" />
  </manifest>
  <spine><itemref idref="cover" /></spine>
  <guide><reference type="cover" title="Cover" href="cover.html" /></guide>
</package>`

func finsFiles() map[string]string {
	return map[string]string{
		"OEBPS/content.opf":      finsPackage,
		"OEBPS/cover.html":       `<html><body><img class="img1" src="images/cover.jpg" alt=""/></body></html>`,
		"OEBPS/images/cover.jpg": "REAL COVER",
		"OEBPS/images/logo.jpg":  "LOGO",
	}
}

func TestCovers(t *testing.T) {
	dir := t.TempDir()
	for name, tc := range map[string]struct {
		files map[string]string
		want  []string
	}{
		"epub 2 meta with an escaped href": {map[string]string{"OEBPS/content.opf": epub2Cover, "OEBPS/images/My Cover.jpg": "J"}, []string{"*OEBPS/images/My Cover.jpg"}},
		"epub 3 property before meta":      {map[string]string{"OEBPS/content.opf": epub3Cover, "OEBPS/art.png": "P"}, []string{"*OEBPS/art.png"}},
		"no cover":                         {map[string]string{"OEBPS/content.opf": noCover}, nil},
		"prefixed meta and the cover page": {finsFiles(), []string{"*OEBPS/images/logo.jpg", "OEBPS/images/cover.jpg"}},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".epub")
			writeEpubFiles(t, path, tc.files)
			covers, err := Covers(path)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, c := range covers {
				s := c.Name
				if c.Declared {
					s = "*" + s
				}
				if len(c.Data) == 0 {
					s += " (no data)"
				}
				got = append(got, s)
			}
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("covers = %v, want %v", got, tc.want)
			}
		})
	}
}

func declaredName(t *testing.T, path string) string {
	t.Helper()
	c, ok, err := ReadCover(path)
	if err != nil || !ok {
		t.Fatalf("no declared cover: %v", err)
	}
	return c.Name + "=" + string(c.Data)
}

func TestUseCoverRepairsAWrongDeclaration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fins.epub")
	writeEpubFiles(t, path, finsFiles())
	if err := UseCover(path, "logo"); err != nil {
		t.Fatal(err)
	}
	if got := declaredName(t, path); got != "OEBPS/images/cover.jpg=REAL COVER" {
		t.Errorf("declared = %s", got)
	}
	opf, _ := ReadOPF(path)
	if strings.Count(opf, `name="cover"`) != 1 || strings.Count(opf, `properties="cover-image"`) != 1 || strings.Contains(opf, "<opf:meta ") {
		t.Errorf("package:\n%s", opf)
	}
	if err := wellFormed(opf); err != nil {
		t.Error(err)
	}
}

func TestAddCoverThenTheBooksOwn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fins.epub")
	writeEpubFiles(t, path, finsFiles())
	for i := 0; i < 2; i++ {
		if err := AddCover(path, []byte("METADATA"), "image/jpeg"); err != nil {
			t.Fatal(err)
		}
	}
	if got := declaredName(t, path); got != "OEBPS/streusel-cover.jpg=METADATA" {
		t.Errorf("declared = %s", got)
	}
	opf, _ := ReadOPF(path)
	if strings.Count(opf, newCoverID+`"`) != 2 || strings.Count(opf, `name="cover"`) != 1 {
		t.Errorf("added twice, or a second cover meta:\n%s", opf)
	}

	if err := UseCover(path, "logo"); err != nil {
		t.Fatal(err)
	}
	if got := declaredName(t, path); got != "OEBPS/images/cover.jpg=REAL COVER" {
		t.Errorf("declared = %s", got)
	}
	opf, _ = ReadOPF(path)
	z, _ := zip.OpenReader(path)
	defer z.Close()
	for _, f := range z.File {
		if strings.Contains(f.Name, newCoverID) {
			t.Errorf("added cover left in the archive: %s", f.Name)
		}
	}
	if strings.Contains(opf, newCoverID) {
		t.Errorf("added cover left in the package:\n%s", opf)
	}
}

func TestReplaceCoverImage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "b.epub")
	writeEpubFiles(t, path, map[string]string{"OEBPS/content.opf": epub2Cover, "OEBPS/images/My Cover.jpg": "OLD"})
	before, _ := ReadOPF(path)
	if err := ReplaceCoverImage(path, "OEBPS/images/My Cover.jpg", []byte("NEW")); err != nil {
		t.Fatal(err)
	}
	after, _ := ReadOPF(path)
	if got := declaredName(t, path); got != "OEBPS/images/My Cover.jpg=NEW" || after != before {
		t.Errorf("declared = %s, package changed = %v", got, after != before)
	}
}

func TestAddCoverToABookWithout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "b.epub")
	writeEpubFiles(t, path, map[string]string{"OEBPS/content.opf": noCover})
	if err := AddCover(path, []byte("JPEG"), "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	if got := declaredName(t, path); got != "OEBPS/streusel-cover.jpg=JPEG" {
		t.Errorf("declared = %s", got)
	}
}

func TestAddCoverRejectsUnknownTypes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "b.epub")
	writeEpubFiles(t, path, map[string]string{"OEBPS/content.opf": noCover})
	before, _ := os.ReadFile(path)
	if err := AddCover(path, []byte("x"), "image/tiff"); err == nil {
		t.Fatal("want an error")
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Error("file changed")
	}
}

// A library epub is often a hardlink to a file a torrent client is seeding. Writing into it
// in place would change the seeded data and fail the torrent's piece checks, so every change
// must leave the other link untouched.
func TestWritesLeaveHardlinkedCopiesAlone(t *testing.T) {
	dir := t.TempDir()
	seeded, library := filepath.Join(dir, "torrent.epub"), filepath.Join(dir, "library.epub")
	writeEpubFiles(t, seeded, map[string]string{"OEBPS/content.opf": epub2Cover, "OEBPS/images/My Cover.jpg": "OLD"})
	if err := os.Link(seeded, library); err != nil {
		t.Skip("hardlinks unsupported:", err)
	}
	original, _ := os.ReadFile(seeded)

	if _, err := Fix(library, Meta{Title: "New Title", Authors: []string{"Someone"}}); err != nil {
		t.Fatal(err)
	}
	if err := ReplaceCoverImage(library, "OEBPS/images/My Cover.jpg", []byte("NEW")); err != nil {
		t.Fatal(err)
	}

	if now, _ := os.ReadFile(seeded); string(now) != string(original) {
		t.Fatal("the seeded copy changed")
	}
	a, _ := os.Stat(seeded)
	b, _ := os.Stat(library)
	if os.SameFile(a, b) {
		t.Fatal("the library copy is still the seeded file")
	}
}
