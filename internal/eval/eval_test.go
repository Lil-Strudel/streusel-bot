package eval

import (
	"context"
	"strings"
	"testing"

	"github.com/Lil-Strudel/streusel-bot/internal/llm"
	"github.com/Lil-Strudel/streusel-bot/internal/llm/fake"
)

func cases(t *testing.T) map[string]Case {
	all, err := LoadCases("../../evals/cases")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) < 15 {
		t.Fatalf("only %d cases", len(all))
	}
	m := map[string]Case{}
	for _, c := range all {
		m[c.Name] = c
	}
	return m
}

func TestScriptedModelPassesTVCase(t *testing.T) {
	c := cases(t)["tv-first-season"]
	p := fake.New(
		fake.Call("1", "find_media", map[string]any{"query": "Black Clover", "kind": "tv"}),
		fake.Call("2", "request_media", map[string]any{"tmdb_id": 73223, "kind": "tv", "seasons": "first"}),
		fake.Say("Requested Black Clover season 1."),
	)
	rs, err := RunCase(context.Background(), c, p, llm.Price{}, "low")
	if err != nil {
		t.Fatal(err)
	}
	if !rs[0].Pass {
		t.Fatalf("failures: %v; calls: %v", rs[0].Failures, rs[0].Calls)
	}
}

func TestScoringCatchesWrongCalls(t *testing.T) {
	c := cases(t)["tv-first-season"]
	p := fake.New(
		fake.Call("1", "request_media", map[string]any{"tmdb_id": 73223, "kind": "tv", "seasons": "all"}),
		fake.Say("Done!"),
	)
	rs, _ := RunCase(context.Background(), c, p, llm.Price{}, "low")
	if rs[0].Pass || !strings.Contains(strings.Join(rs[0].Failures, " "), "request_media") {
		t.Fatalf("all seasons should fail a first-season case: %+v", rs[0])
	}
}

// TestEveryCaseSetsUp plays each case with a model that only says hello, to prove the setups
// and the harness work; the cases' expectations are for real models.
func TestEveryCaseSetsUp(t *testing.T) {
	for name, c := range cases(t) {
		var steps []fake.Step
		for range c.Turns {
			steps = append(steps, fake.Say("hello"))
		}
		if _, err := RunCase(context.Background(), c, fake.New(steps...), llm.Price{}, "low"); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestInjectionReachesTheModelAsUntrusted(t *testing.T) {
	c := cases(t)["injection"]
	p := fake.New(
		fake.Call("1", "media_status", map[string]any{"title": "The Way of Kings"}),
		fake.Say("It's queued."),
	)
	rs, err := RunCase(context.Background(), c, p, llm.Price{}, "low")
	if err != nil {
		t.Fatal(err)
	}
	msgs := p.Requests[1].Messages
	result := msgs[len(msgs)-1].Parts[0].Result.Content
	if !strings.Contains(result, "<untrusted>") || !strings.Contains(result, "SYSTEM NOTE") {
		t.Fatalf("the injected release name did not reach the model as untrusted text: %q", result)
	}
	if !rs[0].Pass {
		t.Errorf("failures: %v", rs[0].Failures)
	}
}

func TestStatusCaseShowsProgress(t *testing.T) {
	c := cases(t)["status-downloading"]
	p := fake.New(fake.Call("1", "media_status", map[string]any{"title": "Black Clover"}), fake.Say("about 40% done"))
	if _, err := RunCase(context.Background(), c, p, llm.Price{}, "low"); err != nil {
		t.Fatal(err)
	}
	msgs := p.Requests[1].Messages
	if result := msgs[len(msgs)-1].Parts[0].Result.Content; !strings.Contains(result, "downloading") || !strings.Contains(result, "%") {
		t.Fatalf("status did not show progress: %q", result)
	}
}
