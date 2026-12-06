package books

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lil-Strudel/streusel-bot/internal/epub"
)

func TestFixLibrary(t *testing.T) {
	sm := &fakeShelfmark{search: map[string][]any{
		"Project Hail Mary": {map[string]any{"provider_id": "hc-1", "title": "Project Hail Mary", "authors": []any{"Andy Weir"},
			"description": "An astronaut wakes alone.", "series_name": "Standalones", "series_position": 1.0,
			"cover_url": "/api/covers/hc_1?url=aGk="}},
		"Artemis": {map[string]any{"provider_id": "hc-2", "title": "Artemis", "authors": []any{"Andy Weir"}}},
	}}
	sm.cover = testJPEG(t, 600, 900)
	h := newHarness(t, sm)
	good := filepath.Join(h.root, "Andy Weir", "Project Hail Mary (2021).epub")
	wrong := filepath.Join(h.root, "Andy Weir", "Artemis (2017).epub")
	unknown := filepath.Join(h.root, "Nobody", "Mystery (2001).epub")
	writeEpub(t, good, "Project Hail Mary", "Weir, Andy")
	writeEpub(t, wrong, "The Martian", "Andy Weir")
	writeEpub(t, unknown, "Mystery", "Nobody")
	before, _ := os.ReadFile(good)

	run := func(apply bool) map[string]LibraryResult {
		got := map[string]LibraryResult{}
		if err := h.svc.FixLibrary(context.Background(), apply, 0, func(r LibraryResult) { got[r.Path] = r }); err != nil {
			t.Fatal(err)
		}
		return got
	}

	dry := run(false)
	if after, _ := os.ReadFile(good); string(after) != string(before) {
		t.Fatal("a dry run changed a file")
	}
	r := dry[filepath.Join("Andy Weir", "Project Hail Mary (2021).epub")]
	var fields []string
	for _, c := range r.Changes {
		fields = append(fields, c.Field)
	}
	if strings.Join(fields, ",") != "authors,series,series index,language,description" || !strings.Contains(r.Cover, "it was missing, now 600×900") {
		t.Errorf("dry run = %+v", r)
	}
	if s := dry[filepath.Join("Andy Weir", "Artemis (2017).epub")].Skipped; !strings.Contains(s, `different book: "The Martian"`) {
		t.Errorf("wrong book: %q", s)
	}
	if s := dry[filepath.Join("Nobody", "Mystery (2001).epub")].Skipped; s != "not found in the metadata" {
		t.Errorf("unknown book: %q", s)
	}

	run(true)
	opf, _ := epub.ReadOPF(good)
	rep, _ := epub.ReportOf(opf)
	if rep.Authors[0] != "Andy Weir" || rep.Series != "Standalones" || !rep.HasDescription {
		t.Errorf("not applied: %+v", rep)
	}
	if c, ok, _ := epub.ReadCover(good); !ok || coverProblem(c.Data) != "" {
		t.Error("cover not applied")
	}
	if again := run(false)[filepath.Join("Andy Weir", "Project Hail Mary (2021).epub")]; len(again.Changes) != 0 || again.Cover != "" {
		t.Errorf("a second run still wants changes: %+v", again)
	}
	opf, _ = epub.ReadOPF(wrong)
	if rep, _ := epub.ReportOf(opf); rep.Title != "The Martian" {
		t.Error("a file naming a different book was changed")
	}
}
