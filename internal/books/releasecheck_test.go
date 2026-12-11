package books

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type fixture struct {
	CT       ContentType `json:"ct"`
	Lang     string      `json:"lang"`
	Search   json.RawMessage
	Releases json.RawMessage
}

func loadFixture(t *testing.T, path string) (fixture, map[string]any, []any, []any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f fixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	var rel struct {
		Book     map[string]any `json:"book"`
		Releases []any          `json:"releases"`
	}
	var search struct {
		Books []any `json:"books"`
	}
	if err := json.Unmarshal(f.Releases, &rel); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(f.Search, &search); err != nil {
		t.Fatal(err)
	}
	return f, rel.Book, rel.Releases, search.Books
}

func rows(cands []Candidate) string {
	var b strings.Builder
	for i, c := range cands {
		if i == 10 {
			break
		}
		b.WriteString(c.Row() + "\n")
	}
	return b.String()
}

// TestMatchesRunbookJQ runs the runbook's own jq program on each fixture and requires the
// Go port to print exactly the same lines.
func TestMatchesRunbookJQ(t *testing.T) {
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Skip("jq not installed; the differential test needs it")
	}
	program, err := os.ReadFile("testdata/releasecheck.jq")
	if err != nil {
		t.Fatal(err)
	}
	paths, _ := filepath.Glob("testdata/releases-*.json")
	if len(paths) == 0 {
		t.Fatal("no fixtures")
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			f, book, releases, search := loadFixture(t, path)
			dir := t.TempDir()
			searchPath, releasesPath := filepath.Join(dir, "search.json"), filepath.Join(dir, "releases.json")
			os.WriteFile(searchPath, f.Search, 0o600)
			os.WriteFile(releasesPath, f.Releases, 0o600)
			want, err := exec.Command(jq, "-r", "--arg", "ct", string(f.CT), "--arg", "lang", f.Lang,
				"--slurpfile", "search", searchPath, string(program), releasesPath).CombinedOutput()
			if err != nil {
				t.Fatalf("jq: %v\n%s", err, want)
			}
			got := rows(CheckReleases(f.CT, f.Lang, book, releases, search))
			if got != string(want) {
				t.Errorf("rows differ\n--- go\n%s--- jq\n%s", got, want)
			}
		})
	}
}

func TestBestReleaseForHailMary(t *testing.T) {
	_, book, releases, search := loadFixture(t, "testdata/releases-hail-mary-ebook.json")
	cands := CheckReleases(Ebook, "en", book, releases, search)
	if !cands[0].OK() {
		t.Fatalf("first candidate has problems: %v", cands[0].Problems)
	}
	if got := cands[0].Release["title"]; got != "Andy Weir - Project Hail Mary (2021) [EPUB]" {
		t.Errorf("best = %q", got)
	}
}

// Hardcover files Emerald Green under its German series name, Edelstein-Trilogie, while every
// English copy calls itself "The Ruby Red Trilogy, vol. 3".
func TestTrilogyVolumeIsOneBook(t *testing.T) {
	_, book, releases, search := loadFixture(t, "testdata/releases-series-name-translated.json")
	verdicts := map[string]bool{}
	for _, c := range CheckReleases(Ebook, "en", book, releases, search) {
		verdicts[tostring(c.Release["title"])] = c.OK()
	}
	for title, want := range map[string]bool{
		"Emerald green. (The ruby red trilogy, vol. 3.)": true,
		"Emerald green : the Ruby Red Trilogy, Book 3":   true,
		"Emerald Green (Ruby Red Trilogy Book 3)":        true,
		"Ruby Red Trilogy Books 1-3":                     false,
		"The Ruby Red Trilogy (Box Set)":                 false,
		"Sapphire blue. (The ruby red trilogy, vol. 2.)": false,
	} {
		if got, ok := verdicts[title]; !ok || got != want {
			t.Errorf("%q: OK = %v, want %v", title, got, want)
		}
	}
}

func TestSoftOnly(t *testing.T) {
	for _, tc := range []struct {
		problems []string
		want     bool
	}{
		{[]string{"author not in name"}, true},
		{[]string{"author not in name", "smaller than other copies"}, true},
		{[]string{"other language"}, false},
		{[]string{"author not in name", "several books"}, false},
	} {
		if got := (Candidate{Problems: tc.problems}).SoftOnly(); got != tc.want {
			t.Errorf("SoftOnly(%v) = %v", tc.problems, got)
		}
	}
}

func TestInspectMatchesRunbookJQ(t *testing.T) {
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Skip("jq not installed")
	}
	program, _ := os.ReadFile("testdata/inspect.jq")
	cases := []struct {
		ct   ContentType
		body string
	}{
		{Ebook, `{"error":"boom"}`},
		{Ebook, `{"inspected":false}`},
		{Ebook, `{"inspected":true,"files":[{"path":"Book/Thing.EPUB"},{"path":"Book/cover.jpg"}],"plan":{"is_pack":false}}`},
		{Ebook, `{"inspected":true,"files":[{"path":"a.mobi"},{"path":"setup.exe"},{"path":"run.sh"},{"path":"x.exe"}],"plan":{"is_pack":false}}`},
		{Ebook, `{"inspected":true,"files":[{"path":"a.epub"},{"path":"b.epub"}],"plan":{"is_pack":true,"books":[{"series_position":1},{"series_position":2}]}}`},
		{Audiobook, `{"inspected":true,"files":[{"path":"01.mp3"},{"path":"README"}],"plan":{"is_pack":true,"books":[{"series_position":1},{"series_position":null}]}}`},
		{Audiobook, `{"inspected":true,"files":[{"path":"a.m4b"},{"path":"b.m4b"}],"plan":{"is_pack":true,"books":[{"series_position":1},{"series_position":2.5}]}}`},
	}
	for _, tc := range cases {
		cmd := exec.Command(jq, "-r", "--arg", "ct", string(tc.ct), string(program))
		cmd.Stdin = strings.NewReader(tc.body)
		want, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("jq: %v\n%s", err, want)
		}
		var v map[string]any
		json.Unmarshal([]byte(tc.body), &v)
		if got := InspectProblems(tc.ct, v); got+"\n" != string(want) {
			t.Errorf("%s: got %q, jq %q", tc.body, got, want)
		}
	}
}

func TestOneBookInSeveralFormatsIsNotSeveralBooks(t *testing.T) {
	release := func(files float64, formats []any) any {
		extra := map[string]any{"files": files}
		if formats != nil {
			extra["formats"] = formats
		}
		return map[string]any{"title": "Andy Weir - Project Hail Mary (2021) [EPUB]", "protocol": "usenet", "size_bytes": 5e6, "extra": extra}
	}
	three := []any{"epub", "mobi", "azw3"}
	cands := CheckReleases(Ebook, "en", hailMary().book, []any{release(4, three), release(4, nil), release(6, three)}, nil)
	several := map[int]bool{}
	for _, c := range cands {
		several[c.Index] = strings.Contains(strings.Join(c.Problems, ";"), "several books")
	}
	if several[0] || !several[1] || !several[2] {
		t.Errorf("several books by index = %v", several)
	}
}
