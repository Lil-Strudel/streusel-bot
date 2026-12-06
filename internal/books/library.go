package books

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Lil-Strudel/streusel-bot/internal/epub"
)

// fileSuffix is what Shelfmark appends to a title in a file name: " (1955)", and "_1" for a
// second copy.
var fileSuffix = regexp.MustCompile(`(?:\s*\(\d{4}\))?(?:_\d+)?$`)

// Owned returns the path, relative to the library, of an epub that already holds book, or "".
// Books are filed as <author>/<folder>/<title> (<year>).epub, so the author folder and file
// name are enough; opening every epub would make each search slow.
func (s *Service) Owned(b SearchBook) string {
	if s.LibraryRoot == "" || b.Title == "" {
		return ""
	}
	authors, err := os.ReadDir(s.LibraryRoot)
	if err != nil {
		return ""
	}
	for _, a := range authors {
		if !a.IsDir() || !epub.Matches(epub.Report{Title: b.Title, Authors: []string{a.Name()}}, b.Title, b.Authors) {
			continue
		}
		found := ""
		filepath.WalkDir(filepath.Join(s.LibraryRoot, a.Name()), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.EqualFold(filepath.Ext(p), ".epub") {
				return nil
			}
			title := fileSuffix.ReplaceAllString(strings.TrimSuffix(d.Name(), filepath.Ext(d.Name())), "")
			if epub.Matches(epub.Report{Title: title}, b.Title, nil) {
				found, _ = filepath.Rel(s.LibraryRoot, p)
				return fs.SkipAll
			}
			return nil
		})
		if found != "" {
			return found
		}
	}
	return ""
}
