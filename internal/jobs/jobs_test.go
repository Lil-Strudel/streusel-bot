package jobs

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

func TestRunner(t *testing.T) {
	ctx := context.Background()
	s := store.NewMem()
	runs := map[string]int{}
	r := &Runner{Store: s, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Handlers: map[string]Handler{
		"once":  func(context.Context, store.Job) Result { runs["once"]++; return Finish() },
		"again": func(context.Context, store.Job) Result { runs["again"]++; return Again(0, map[string]int{"n": runs["again"]}) },
		"boom":  func(context.Context, store.Job) Result { runs["boom"]++; panic("boom") },
		"err":   func(context.Context, store.Job) Result { runs["err"]++; return Retry(time.Hour, errors.New("down")) },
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
