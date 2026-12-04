package jobs

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

func TestRunner(t *testing.T) {
	ctx := context.Background()
	s := store.NewMem()
	// The runner runs jobs in parallel, so the counter is locked.
	var mu sync.Mutex
	runs := map[string]int{}
	count := func(k string) int {
		mu.Lock()
		defer mu.Unlock()
		runs[k]++
		return runs[k]
	}
	r := &Runner{Store: s, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Handlers: map[string]Handler{
		"once":  func(context.Context, store.Job) Result { count("once"); return Finish() },
		"again": func(context.Context, store.Job) Result { return Again(0, map[string]int{"n": count("again")}) },
		"boom":  func(context.Context, store.Job) Result { count("boom"); panic("boom") },
		"err":   func(context.Context, store.Job) Result { count("err"); return Retry(time.Hour, errors.New("down")) },
	}}
	for _, k := range []string{"once", "again", "boom", "err", "unknown"} {
		s.EnqueueJob(ctx, store.Job{Kind: k})
	}
	r.Tick(ctx)
	r.Tick(ctx)
	if runs["once"] != 1 || runs["again"] != 2 || runs["err"] != 1 || runs["boom"] != 1 {
		t.Errorf("runs = %v", runs)
	}
	pending := s.PendingJobs()
	kinds := map[string]bool{}
	for _, j := range pending {
		kinds[j.Kind] = true
	}
	if kinds["once"] || kinds["unknown"] || !kinds["again"] || !kinds["err"] || !kinds["boom"] {
		t.Errorf("pending = %v", kinds)
	}
}
