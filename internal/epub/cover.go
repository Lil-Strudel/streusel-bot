package epub

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"strings"
)

// Cover is an image in an epub that is, or may be, its cover.
type Cover struct {
	ID        string
	Name      string
	MediaType string
	Data      []byte
	// Declared is the cover the package names, which is what Kavita shows.
	Declared bool
}

type manifestItem struct {
	tag        string
	id         string
	href       string
	mediaType  string
	properties string
}

var (
	hrefAttr       = regexp.MustCompile(`\bhref="([^"]*)"`)
	mediaTypeAttr  = regexp.MustCompile(`\bmedia-type="([^"]*)"`)
	propertiesAttr = regexp.MustCompile(`\s*\bproperties="([^"]*)"`)
	manifestEnd    = regexp.MustCompile(`</(?:\w+:)?manifest>`)
	manifestEmpty  = regexp.MustCompile(`<((?:\w+:)?manifest)\b([^>]*?)\s*/>`)
	packageVersion = regexp.MustCompile(`<(?:\w+:)?package\b[^>]*\bversion="([^"]*)"`)
	// Publishers' packages often prefix the tag: <opf:meta name="cover" …/>.
	coverMeta  = regexp.MustCompile(`(?s)\s*<(?:\w+:)?meta\b[^>]*\bname="cover"[^>]*?(?:/>|>.*?</(?:\w+:)?meta>)`)
	guideCover = regexp.MustCompile(`<(?:\w+:)?reference\b[^>]*\btype="cover"[^>]*>`)
	pageImage  = regexp.MustCompile(`<(?:img\b[^>]*\bsrc|(?:\w+:)?image\b[^>]*\b(?:xlink:)?href)="([^"]+)"`)
)

func attr(re *regexp.Regexp, tag string) string {
	if m := re.FindStringSubmatch(tag); m != nil {
		return m[1]
	}
	return ""
}

func manifest(opf string) []manifestItem {
	var items []manifestItem
	for _, tag := range itemTag.FindAllString(opf, -1) {
		id, _ := lastID(tag)
		items = append(items, manifestItem{tag: tag, id: id, href: attr(hrefAttr, tag),
			mediaType: attr(mediaTypeAttr, tag), properties: attr(propertiesAttr, tag)})
	}
	return items
}

func isCoverImage(it manifestItem) bool {
	return strings.Contains(" "+it.properties+" ", " cover-image ")
}

// declaredCover finds the cover the way Kavita's epub reader does: an EPUB 2 package by its
// first <meta name="cover">, an EPUB 3 package by the cover-image property first.
func declaredCover(opf string) (manifestItem, bool) {
	items := manifest(opf)
	byMeta := func() (manifestItem, bool) {
		m := coverMeta.FindString(metadataAll.FindString(opf))
		if m == "" {
			return manifestItem{}, false
		}
		want := attr(contentAttr, m)
		for _, it := range items {
			if it.id == want && strings.HasPrefix(it.mediaType, "image/") {
				return it, true
			}
		}
		return manifestItem{}, false
	}
	byProperty := func() (manifestItem, bool) {
		for _, it := range items {
			if isCoverImage(it) {
				return it, true
			}
		}
		return manifestItem{}, false
	}
	first, second := byMeta, byProperty
	if strings.HasPrefix(attr(packageVersion, opf), "3") {
		first, second = byProperty, byMeta
	}
	if it, ok := first(); ok {
		return it, true
	}
	return second()
}

// entryName resolves an href, which is relative to the document holding it and URL-escaped.
func entryName(from, href string) string {
	if u, err := url.PathUnescape(href); err == nil {
		href = u
	}
	return path.Join(path.Dir(from), href)
}

// Covers lists the images that may be the epub's cover: the declared one first, then the
// picture on the cover page the guide names, then images named like a cover. Packages often
// declare the wrong image, such as a publisher's logo, while the real cover sits beside it.
func Covers(file string) ([]Cover, error) {
	zin, err := zip.OpenReader(file)
	if err != nil {
		return nil, err
	}
	defer zin.Close()
	opfName, err := opfPath(&zin.Reader)
	if err != nil {
		return nil, err
	}
	raw, err := readEntry(&zin.Reader, opfName)
	if err != nil {
		return nil, err
	}
	opf := string(raw)
	items := manifest(opf)

	var out []Cover
	seen := map[string]bool{}
	add := func(it manifestItem, declared bool) {
		name := entryName(opfName, it.href)
		if seen[name] || !strings.HasPrefix(it.mediaType, "image/") {
			return
		}
		seen[name] = true
		data, _ := readEntry(&zin.Reader, name)
		out = append(out, Cover{ID: it.id, Name: name, MediaType: it.mediaType, Data: data, Declared: declared})
	}
	if it, ok := declaredCover(opf); ok {
		add(it, true)
	}
	if ref := guideCover.FindString(opf); ref != "" {
		page := entryName(opfName, attr(hrefAttr, ref))
		if html, err := readEntry(&zin.Reader, strings.SplitN(page, "#", 2)[0]); err == nil {
			if src := attr(pageImage, string(html)); src != "" {
				want := entryName(page, src)
				for _, it := range items {
					if entryName(opfName, it.href) == want {
						add(it, false)
					}
				}
			}
		}
	}
	for _, it := range items {
		base := strings.ToLower(path.Base(it.href))
		if strings.Contains(base, "cover") && !strings.Contains(base, "back") {
			add(it, false)
		}
	}
	return out, nil
}

// ReadCover returns the declared cover; ok is false when the package names none.
func ReadCover(file string) (Cover, bool, error) {
	covers, err := Covers(file)
	if err != nil || len(covers) == 0 || !covers[0].Declared {
		return Cover{}, false, err
	}
	return covers[0], true, nil
}

const newCoverID = "streusel-cover"

var coverExt = map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif", "image/webp": ".webp"}

// UseCover declares an image already in the epub as its cover, and removes a cover an earlier
// run added if it is no longer the one.
func UseCover(file, id string) error {
	return editPackage(file, func(opf string, opfName string, zin *zip.Reader) (string, map[string][]byte, []entry, error) {
		found := false
		for _, it := range manifest(opf) {
			if it.id == id && strings.HasPrefix(it.mediaType, "image/") {
				found = true
			}
		}
		if !found {
			return "", nil, nil, fmt.Errorf("no image item %q", id)
		}
		opf, removed := dropAddedCover(opf, opfName, id)
		opf, err := declare(opf, id)
		return opf, removed, nil, err
	})
}

// ReplaceCoverImage overwrites one image in the epub, so a cover page that shows it changes too.
func ReplaceCoverImage(file, name string, data []byte) error {
	zin, err := zip.OpenReader(file)
	if err != nil {
		return err
	}
	defer zin.Close()
	if _, err := readEntry(&zin.Reader, name); err != nil {
		return err
	}
	return replaceFile(file, func(w io.Writer) error {
		return rewrite(w, &zin.Reader, map[string][]byte{name: data}, nil)
	})
}

// AddCover adds data as a new image and declares it the cover, replacing one an earlier run
// added. On any error the file is left untouched.
func AddCover(file string, data []byte, mediaType string) error {
	ext, ok := coverExt[mediaType]
	if !ok {
		return fmt.Errorf("unsupported cover type %q", mediaType)
	}
	return editPackage(file, func(opf string, opfName string, zin *zip.Reader) (string, map[string][]byte, []entry, error) {
		opf, removed := dropAddedCover(opf, opfName, "")
		href := newCoverID + ext
		for _, it := range manifest(opf) {
			if it.id == newCoverID || it.href == href {
				return "", nil, nil, errors.New("the package already has an item named like streusel's cover")
			}
		}
		opf = manifestEmpty.ReplaceAllString(opf, "<$1$2></$1>")
		end := manifestEnd.FindStringIndex(opf)
		if end == nil {
			return "", nil, nil, errors.New("package has no manifest")
		}
		opf = opf[:end[0]] + `<item id="` + newCoverID + `" href="` + href + `" media-type="` + mediaType + `"/>` + opf[end[0]:]
		opf, err := declare(opf, newCoverID)
		return opf, removed, []entry{{entryName(opfName, href), data}}, err
	})
}

// editPackage rewrites the package document and the archive entries edit returns; an entry
// mapped to nil is removed.
func editPackage(file string, edit func(opf, opfName string, zin *zip.Reader) (string, map[string][]byte, []entry, error)) error {
	zin, err := zip.OpenReader(file)
	if err != nil {
		return err
	}
	defer zin.Close()
	opfName, err := opfPath(&zin.Reader)
	if err != nil {
		return err
	}
	raw, err := readEntry(&zin.Reader, opfName)
	if err != nil {
		return err
	}
	opf, replace, add, err := edit(string(raw), opfName, &zin.Reader)
	if err != nil {
		return err
	}
	if err := wellFormed(opf); err != nil {
		return fmt.Errorf("rewritten package does not parse: %w", err)
	}
	if replace == nil {
		replace = map[string][]byte{}
	}
	replace[opfName] = []byte(opf)
	return replaceFile(file, func(w io.Writer) error { return rewrite(w, &zin.Reader, replace, add) })
}

// dropAddedCover removes the item and image an earlier run added, unless it is keep.
func dropAddedCover(opf, opfName, keep string) (string, map[string][]byte) {
	removed := map[string][]byte{}
	if keep == newCoverID {
		return opf, removed
	}
	for _, it := range manifest(opf) {
		if it.id == newCoverID {
			opf = strings.Replace(opf, it.tag+">", "", 1)
			removed[entryName(opfName, it.href)] = nil
		}
	}
	return opf, removed
}

// declare makes id the only cover: the one cover-image property and the one cover meta.
func declare(opf, id string) (string, error) {
	for _, it := range manifest(opf) {
		if it.id != id && !isCoverImage(it) {
			continue
		}
		props := strings.Fields(strings.ReplaceAll(" "+it.properties+" ", " cover-image ", " "))
		if it.id == id {
			props = append(props, "cover-image")
		}
		tag := strings.TrimRight(propertiesAttr.ReplaceAllString(it.tag, ""), " /")
		if len(props) > 0 {
			tag += ` properties="` + strings.Join(props, " ") + `"`
		}
		if strings.HasSuffix(strings.TrimSpace(it.tag), "/") {
			tag += "/"
		}
		opf = strings.Replace(opf, it.tag, tag, 1)
	}
	m := metadataEl.FindStringSubmatchIndex(opf)
	if m == nil {
		return "", errors.New("package has no metadata element")
	}
	body := coverMeta.ReplaceAllString(opf[m[4]:m[5]], "")
	body += `<meta name="cover" content="` + id + `"/>`
	return opf[:m[4]] + body + opf[m[5]:], nil
}
