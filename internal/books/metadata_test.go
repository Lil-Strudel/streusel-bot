package books

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lil-Strudel/streusel-bot/internal/clients/shelfmark"
	"github.com/Lil-Strudel/streusel-bot/internal/epub"
	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

func pos(p float64) *float64 { return &p }

func TestReconcileKeepsWhatTheMetadataWouldLose(t *testing.T) {
	for name, tc := range map[string]struct {
		cur  epub.Report
		meta epub.Meta
		want epub.Meta
	}{
		"author spelling wins": {
			epub.Report{Title: "The Two Towers", Authors: []string{"J. R. R. Tolkien"}},
			epub.Meta{Title: "The Two Towers", Authors: []string{"J.R.R. Tolkien"}},
			epub.Meta{Title: "The Two Towers", Authors: []string{"J.R.R. Tolkien"}},
		},
		"co-author kept, repeats dropped": {
			epub.Report{Title: "Remain", Authors: []string{"Nicholas Sparks", "M. Night Shyamalan"}},
			epub.Meta{Title: "Remain", Authors: []string{"Nicholas Sparks", "Nicholas Sparks"}},
			epub.Meta{Title: "Remain", Authors: []string{"Nicholas Sparks", "M. Night Shyamalan"}},
		},
		"brothers stay two people": {
			epub.Report{Title: "Three Weeks with My Brother", Authors: []string{"Nicholas Sparks", "Micah Sparks"}},
			epub.Meta{Title: "Three Weeks with My Brother", Authors: []string{"Nicholas Sparks"}},
			epub.Meta{Title: "Three Weeks with My Brother", Authors: []string{"Nicholas Sparks", "Micah Sparks"}},
		},
		"file order kept, new authors after": {
			epub.Report{Title: "Harry Potter and the Cursed Child", Authors: []string{"Rowling, J.K.", "John Tiffany"}},
			epub.Meta{Title: "Harry Potter and the Cursed Child", Authors: []string{"Jack Thorne", "John Tiffany", "J.K. Rowling"}},
			epub.Meta{Title: "Harry Potter and the Cursed Child", Authors: []string{"J.K. Rowling", "John Tiffany", "Jack Thorne"}},
		},
		"casing and punctuation kept": {
			epub.Report{Title: "(Don't) Call Me Crazy"},
			epub.Meta{Title: "[Don't] call me crazy"},
			epub.Meta{Title: "(Don't) Call Me Crazy"},
		},
		"no subtitle added": {
			epub.Report{Title: "Counting Miracles"},
			epub.Meta{Title: "Counting Miracles: A Novel"},
			epub.Meta{Title: "Counting Miracles"},
		},
		"release junk replaced": {
			epub.Report{Title: "Project.Hail.Mary.2021.RETAIL"},
			epub.Meta{Title: "Project Hail Mary"},
			epub.Meta{Title: "Project Hail Mary"},
		},
		"junk punctuation tidied": {
			epub.Report{Title: "Lion, Vol. 2 (draft)"},
			epub.Meta{Title: "The Unselected Journals of Emma M. Lion:, Vol. 2"},
			epub.Meta{Title: "The Unselected Journals of Emma M. Lion, Vol. 2"},
		},
		"series renamed": {
			epub.Report{Title: "Blue Christmas", Series: "Weezie & BeBe", SeriesIndex: "3"},
			epub.Meta{Title: "Blue Christmas", Series: "Weezie and Bebe Mysteries", Position: pos(3)},
			epub.Meta{Title: "Blue Christmas", Series: "Weezie and Bebe Mysteries", Position: pos(3)},
		},
		"series never removed": {
			epub.Report{Title: "Harry Potter and the Cursed Child", Series: "Harry Potter", SeriesIndex: "8"},
			epub.Meta{Title: "Harry Potter and the Cursed Child"},
			epub.Meta{Title: "Harry Potter and the Cursed Child", Series: "Harry Potter", Position: pos(8)},
		},
		"series without an index keeps the file's index": {
			epub.Report{Title: "Leave the Window Open", Series: "The Archived", SeriesIndex: "2.5"},
			epub.Meta{Title: "Leave the Window Open", Series: "The Archived"},
			epub.Meta{Title: "Leave the Window Open", Series: "The Archived", Position: pos(2.5)},
		},
		"series spacing tidied": {
			epub.Report{Title: "Shadows of Self", Series: "The Mistborn Saga: Wax & Wayne"},
			epub.Meta{Title: "Shadows of Self", Series: "The Mistborn Saga : Wax & Wayne", Position: pos(2)},
			epub.Meta{Title: "Shadows of Self", Series: "The Mistborn Saga: Wax & Wayne", Position: pos(2)},
		},
		"year kept": {
			epub.Report{Title: "The Fellowship of the Ring", Years: []string{"1954-07-29"}},
			epub.Meta{Title: "The Fellowship of the Ring", Year: "1937"},
			epub.Meta{Title: "The Fellowship of the Ring"},
		},
		"missing year filled": {
			epub.Report{Title: "Dune"},
			epub.Meta{Title: "Dune", Year: "1965"},
			epub.Meta{Title: "Dune", Year: "1965"},
		},
		"specific language kept": {
			epub.Report{Title: "Iron Gold", Languages: []string{"en-US"}},
			epub.Meta{Title: "Iron Gold", Language: "en"},
			epub.Meta{Title: "Iron Gold", Language: "en-US"},
		},
		"three-letter language": {
			epub.Report{Title: "Golden Son", Languages: []string{"eng"}},
			epub.Meta{Title: "Golden Son", Language: "en"},
			epub.Meta{Title: "Golden Son", Language: "eng"},
		},
		"other language replaced": {
			epub.Report{Title: "Dune", Languages: []string{"de"}},
			epub.Meta{Title: "Dune", Language: "en"},
			epub.Meta{Title: "Dune", Language: "en"},
		},
	} {
		got := reconcile(tc.cur, tc.meta)
		if js(got) != js(tc.want) {
			t.Errorf("%s:\n got  %s\n want %s", name, js(got), js(tc.want))
		}
	}
}

func TestFinishAcceptsAnotherTitleOfTheSameBook(t *testing.T) {
	sm := hailMary()
	h := newHarness(t, sm)
	path := filepath.Join(h.root, "Andy Weir", "Project Hail Mary (2021)", "Project Hail Mary.epub")
	sm.cover = testJPEG(t, 600, 900)
	sm.inspect = func(map[string]any) map[string]any {
		return map[string]any{"inspected": true, "files": []any{map[string]any{"path": "Project Hail Mary.epub"}}, "plan": map[string]any{"is_pack": false}}
	}
	sm.search["Hail Mary Project"] = []any{
		map[string]any{"provider_id": "hc-1", "title": "Project Hail Mary", "authors": []any{"Andy Weir"}},
	}
	ctx := context.Background()
	h.svc.Find(ctx, FindArgs{Title: "Project Hail Mary", Format: Ebook})
	reqs, _ := h.get(ctx, friend, []string{"hc-1"}, Ebook, "", Overrides{})
	writeEpub(t, path, "Hail Mary Project", "Andy Weir")
	sm.statuses = []shelfmark.Status{{}, {"complete": {"$LAST": {Title: "Project Hail Mary", Progress: 100, DownloadPath: path}}}}
	h.run()

	r := h.request(reqs[0].ID)
	if r.Stage != store.StageAvailable || !strings.Contains(r.Detail, `the file called it "Hail Mary Project"`) || len(h.alerts) != 0 {
		t.Fatalf("request = %s %q, alerts = %v", r.Stage, r.Detail, h.alerts)
	}
}

func TestFinishStillFlagsADifferentBook(t *testing.T) {
	sm := hailMary()
	h := newHarness(t, sm)
	path := filepath.Join(h.root, "Andy Weir", "Project Hail Mary (2021)", "Project Hail Mary.epub")
	sm.inspect = func(map[string]any) map[string]any {
		return map[string]any{"inspected": true, "files": []any{map[string]any{"path": "Project Hail Mary.epub"}}, "plan": map[string]any{"is_pack": false}}
	}
	sm.search["Artemis"] = []any{map[string]any{"provider_id": "hc-9", "title": "Artemis", "authors": []any{"Andy Weir"}}}
	ctx := context.Background()
	h.svc.Find(ctx, FindArgs{Title: "Project Hail Mary", Format: Ebook})
	reqs, _ := h.get(ctx, friend, []string{"hc-1"}, Ebook, "", Overrides{})
	writeEpub(t, path, "Artemis", "Andy Weir")
	sm.statuses = []shelfmark.Status{{}, {"complete": {"$LAST": {Title: "Project Hail Mary", Progress: 100, DownloadPath: path}}}}
	h.run()

	if r := h.request(reqs[0].ID); r.Stage != store.StageMayBeWrong || len(h.alerts) != 1 {
		t.Fatalf("request = %s %q, alerts = %v", r.Stage, r.Detail, h.alerts)
	}
}

func js(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
