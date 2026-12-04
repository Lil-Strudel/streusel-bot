// Package jobs runs durable background work stored in Postgres: book downloads that take
// hours, and reconciling a request after a webhook. A job survives restarts; each run either
// finishes it or reschedules it with new state.
package jobs

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

// Result is what one run of a job decided.
type Result struct {
	Done     bool
	RunAfter time.Time
	Payload  json.RawMessage
	Err      error
}

func Finish() Result { return Result{Done: true} }

func Again(after time.Duration, payload any) Result {
	raw, err := json.Marshal(payload)
	if err != nil {
		return Result{Done: true, Err: err}
	}
	return Result{RunAfter: time.Now().Add(after), Payload: raw}
}

// Retry reschedules without changing state, after an error worth trying again.
func Retry(after time.Duration, err error) Result {
	return Result{RunAfter: time.Now().Add(after), Err: err}
}

type Handler func(ctx context.Context, j store.Job) Result

// Observer is told how every run ended, for metrics.
type Observer func(kind, outcome string, d time.Duration)

type Runner struct {
	Store    store.Jobs
	Handlers map[string]Handler
	Log      *slog.Logger
	Observe  Observer
	// Parallel is how many jobs run at once.
	Parallel int
	Poll     time.Duration
	Lease    time.Duration
}

// Run claims and runs due jobs until ctx ends.
func (r *Runner) Run(ctx context.Context) {
	poll := r.Poll
	if poll == 0 {
		poll = 2 * time.Second
	}
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		r.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick runs one batch of due jobs and waits for them.
func (r *Runner) Tick(ctx context.Context) {
	lease := r.Lease
	if lease == 0 {
		lease = 15 * time.Minute
	}
	n := r.Parallel
	if n == 0 {
		n = 8
	}
	jobs, err := r.Store.ClaimJobs(ctx, n, lease)
	if err != nil {
		r.Log.Error("claim jobs", "err", err)
		return
	}
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func(j store.Job) {
			defer wg.Done()
			r.run(ctx, j)
		}(j)
	}
	wg.Wait()
}

func (r *Runner) run(ctx context.Context, j store.Job) {
	log := r.Log.With("job", j.ID, "kind", j.Kind, "request_id", j.RequestID)
	h, ok := r.Handlers[j.Kind]
	if !ok {
		log.Error("no handler for job")
		r.Store.FinishJob(ctx, j.ID)
		return
	}
	start := time.Now()
	res := func() (res Result) {
		defer func() {
			if p := recover(); p != nil {
				log.Error("job panicked", "panic", p)
				res = Retry(time.Minute, nil)
			}
		}()
		return h(ctx, j)
	}()
	outcome := "done"
	switch {
	case res.Done:
		if res.Err != nil {
			outcome = "failed"
			log.Warn("job finished with error", "err", res.Err)
		}
		if err := r.Store.FinishJob(ctx, j.ID); err != nil {
			log.Error("finish job", "err", err)
		}
	default:
		outcome = "rescheduled"
		msg := ""
		if res.Err != nil {
			outcome = "retry"
			msg = res.Err.Error()
			log.Warn("job will retry", "err", res.Err, "at", res.RunAfter)
		}
		if err := r.Store.RescheduleJob(ctx, j.ID, res.RunAfter, res.Payload, msg); err != nil {
			log.Error("reschedule job", "err", err)
		}
	}
	if r.Observe != nil {
		r.Observe(j.Kind, outcome, time.Since(start))
	}
}
