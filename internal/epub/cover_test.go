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
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Dune</dc:title></metadata>
<manifest><item id="cv" href="cover.png" media-type="image/png" properties="cover-image"/><item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/></manifest>
<spine><itemref idref="c1"/></spine></package>`

const noCover = `<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf" version="2.0">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Dune</dc:title></metadata>
<manifest><item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/></manifest>
<spine><itemref idref="c1"/></spine></package>`

func TestReadCover(t *testing.T) {
	dir := t.TempDir()
	for name, tc := range map[string]struct {
		files     map[string]string
		ok        bool
		entry     string
		mediaType string
	}{
		"epub 2 meta with an escaped href": {map[string]string{"OEBPS/content.opf": epub2Cover, "OEBPS/images/My Cover.jpg": "JPEG"}, true, "OEBPS/images/My Cover.jpg", "image/jpeg"},
		"epub 3 cover-image property":      {map[string]string{"OEBPS/content.opf": epub3Cover, "OEBPS/cover.png": "PNG"}, true, "OEBPS/cover.png", "image/png"},
		"no cover":                         {map[string]string{"OEBPS/content.opf": noCover}, false, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".epub")
			writeEpubFiles(t, path, tc.files)
			c, ok, err := ReadCover(path)
			if err != nil || ok != tc.ok || c.Name != tc.entry || c.MediaType != tc.mediaType {
				t.Fatalf("cover = %+v, ok = %v, err = %v", c, ok, err)
			}
			if ok && len(c.Data) == 0 {
				t.Error("cover data not read")
			}
		})
	}
}

func TestSetCoverOverwritesACoverOfTheSameType(t *testing.T) {
	path := filepath.Join(t.TempDir(), "b.epub")
	writeEpubFiles(t, path, map[string]string{"OEBPS/content.opf": epub2Cover, "OEBPS/images/My Cover.jpg": "OLD"})
	before, _ := ReadOPF(path)
	if err := SetCover(path, []byte("NEW"), "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	c, _, _ := ReadCover(path)
	after, _ := ReadOPF(path)
	if string(c.Data) != "NEW" || c.Name != "OEBPS/images/My Cover.jpg" || after != before {
		t.Fatalf("cover = %+v, package changed = %v", c, after != before)
	}
}

func TestSetCoverAddsAnItemForANewType(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"replacing an epub 3 png": {"OEBPS/content.opf": epub3Cover, "OEBPS/cover.png": "PNG"},
		"where there was none":    {"OEBPS/content.opf": noCover},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "b.epub")
			writeEpubFiles(t, path, files)
			if err := SetCover(path, []byte("JPEG"), "image/jpeg"); err != nil {
				t.Fatal(err)
			}
			c, ok, err := ReadCover(path)
			if err != nil || !ok || string(c.Data) != "JPEG" || c.Name != "OEBPS/streusel-cover.jpg" || c.ID != newCoverID {
				t.Fatalf("cover = %+v, ok = %v, err = %v", c, ok, err)
			}
			opf, _ := ReadOPF(path)
			if strings.Count(opf, "cover-image") != 1 || strings.Count(opf, `name="cover"`) != 1 || !strings.Contains(opf, `content="streusel-cover"`) {
				t.Errorf("package:\n%s", opf)
			}
			if err := wellFormed(opf); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestSetCoverRejectsUnknownTypes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "b.epub")
	writeEpubFiles(t, path, map[string]string{"OEBPS/content.opf": noCover})
	before, _ := os.ReadFile(path)
	if err := SetCover(path, []byte("x"), "image/tiff"); err == nil {
		t.Fatal("want an error")
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Error("file changed")
	}
}
