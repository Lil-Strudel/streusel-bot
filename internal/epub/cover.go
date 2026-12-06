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

// Cover is the image an epub's package names as its cover.
type Cover struct {
	ID        string
	Name      string
	MediaType string
	Data      []byte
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

// coverItem finds the cover the way readers and Kavita do: the EPUB 3 cover-image property
// first, then the EPUB 2 <meta name="cover">.
func coverItem(opf string) (manifestItem, bool) {
	items := manifest(opf)
	for _, it := range items {
		if strings.Contains(" "+it.properties+" ", " cover-image ") {
			return it, true
		}
	}
	body := metadataAll.FindString(opf)
	for _, t := range tags(body, "meta") {
		tag := body[t[0]:t[1]]
		if !nameCover.MatchString(tag) {
			continue
		}
		want := attr(contentAttr, tag)
		for _, it := range items {
			if it.id == want && strings.HasPrefix(it.mediaType, "image/") {
				return it, true
			}
		}
	}
	return manifestItem{}, false
}

// entryName resolves a manifest href, which is relative to the package and URL-escaped.
func entryName(opfName, href string) string {
	if u, err := url.PathUnescape(href); err == nil {
		href = u
	}
	return path.Join(path.Dir(opfName), href)
}

// ReadCover returns the epub's cover image; ok is false when the package names none.
func ReadCover(file string) (c Cover, ok bool, err error) {
	zin, err := zip.OpenReader(file)
	if err != nil {
		return Cover{}, false, err
	}
	defer zin.Close()
	opfName, err := opfPath(&zin.Reader)
	if err != nil {
		return Cover{}, false, err
	}
	opf, err := readEntry(&zin.Reader, opfName)
	if err != nil {
		return Cover{}, false, err
	}
	it, found := coverItem(string(opf))
	if !found {
		return Cover{}, false, nil
	}
	name := entryName(opfName, it.href)
	data, err := readEntry(&zin.Reader, name)
	if err != nil {
		return Cover{ID: it.id, Name: name, MediaType: it.mediaType}, true, nil
	}
	return Cover{ID: it.id, Name: name, MediaType: it.mediaType, Data: data}, true, nil
}

const newCoverID = "streusel-cover"

var coverExt = map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif", "image/webp": ".webp"}

// SetCover makes data the epub's cover. A cover of the same type is overwritten in place, so
// a title page that shows it changes too; otherwise the image is added as a new manifest item
// and the package is pointed at it. On any error the file is left untouched.
func SetCover(file string, data []byte, mediaType string) error {
	ext, ok := coverExt[mediaType]
	if !ok {
		return fmt.Errorf("unsupported cover type %q", mediaType)
	}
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
	opf := string(raw)

	if it, found := coverItem(opf); found && it.mediaType == mediaType {
		name := entryName(opfName, it.href)
		if _, err := readEntry(&zin.Reader, name); err == nil {
			return replaceFile(file, func(w io.Writer) error {
				return rewrite(w, &zin.Reader, map[string][]byte{name: data}, nil)
			})
		}
	}

	href := newCoverID + ext
	for _, it := range manifest(opf) {
		if it.id == newCoverID || it.href == href {
			return errors.New("the package already has a streusel-cover item")
		}
	}
	opf, err = pointCoverAt(opf, href, mediaType)
	if err != nil {
		return err
	}
	if err := wellFormed(opf); err != nil {
		return fmt.Errorf("rewritten package does not parse: %w", err)
	}
	return replaceFile(file, func(w io.Writer) error {
		return rewrite(w, &zin.Reader, map[string][]byte{opfName: []byte(opf)}, []entry{{entryName(opfName, href), data}})
	})
}

// pointCoverAt adds the new cover item, takes the cover-image property off any other item
// and makes <meta name="cover"> name the new item.
func pointCoverAt(opf, href, mediaType string) (string, error) {
	for _, it := range manifest(opf) {
		if !strings.Contains(" "+it.properties+" ", " cover-image ") {
			continue
		}
		props := strings.Join(strings.Fields(strings.ReplaceAll(" "+it.properties+" ", " cover-image ", " ")), " ")
		tag := propertiesAttr.ReplaceAllString(it.tag, "")
		if props != "" {
			tag += ` properties="` + props + `"`
		}
		opf = strings.Replace(opf, it.tag, tag, 1)
	}
	opf = manifestEmpty.ReplaceAllString(opf, "<$1$2></$1>")
	end := manifestEnd.FindStringIndex(opf)
	if end == nil {
		return "", errors.New("package has no manifest")
	}
	item := `<item id="` + newCoverID + `" href="` + href + `" media-type="` + mediaType + `" properties="cover-image"/>`
	opf = opf[:end[0]] + item + opf[end[0]:]

	m := metadataEl.FindStringSubmatchIndex(opf)
	if m == nil {
		return "", errors.New("package has no metadata element")
	}
	body := opf[m[4]:m[5]]
	body = drop(body, filter(body, tags(body, "meta"), func(t string) bool { return nameCover.MatchString(t) }))
	body += `<meta name="cover" content="` + newCoverID + `"/>`
	return opf[:m[4]] + body + opf[m[5]:], nil
}
