// Package budget limits what each tier may spend and how fast it may ask. Free text costs
// model tokens; slash commands and buttons do not, so they keep working when a budget runs
// out.
package budget

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/authz"
	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

// Limits for one tier. Zero means no limit.
type Limits struct {
	DailyCostMicros   int64
	DailyTurns        int
	ChatPerMinute     float64
	CommandsPerMinute float64
	BookJobsPerDay    int
	BooksPerSeries    int
}

type Config struct {
	Tiers                 map[authz.Tier]Limits
	GlobalDailyCostMicros int64
}

func DefaultConfig() Config {
	return Config{
		Tiers: map[authz.Tier]Limits{
			authz.Friend:    {DailyCostMicros: 500_000, DailyTurns: 15, ChatPerMinute: 4, CommandsPerMinute: 15, BookJobsPerDay: 5, BooksPerSeries: 10},
			authz.Household: {DailyCostMicros: 2_000_000, DailyTurns: 60, ChatPerMinute: 10, CommandsPerMinute: 30, BookJobsPerDay: 20, BooksPerSeries: 25},
			authz.Admin:     {DailyCostMicros: 10_000_000, ChatPerMinute: 20},
		},
		GlobalDailyCostMicros: 15_000_000,
	}
}

var (
	ErrRateLimited = errors.New("too many requests, slow down a little")
	ErrBusy        = errors.New("still working on your last message")
)

// LimitError is a request bigger than the tier allows at once.
type LimitError struct{ Msg string }

func (e *LimitError) Error() string { return e.Msg }

// ExhaustedError is a spent daily allowance.
type ExhaustedError struct{ What string }

func (e *ExhaustedError) Error() string { return e.What + " used up for today" }

type Budget struct {
	cfg   Config
	store store.Accounting
	Now   func() time.Time

	mu       sync.Mutex
	buckets  map[string]*bucket
	inflight map[string]bool
}

func New(cfg Config, s store.Accounting) *Budget {
	return &Budget{cfg: cfg, store: s, Now: time.Now, buckets: map[string]*bucket{}, inflight: map[string]bool{}}
}

func (b *Budget) Limits(t authz.Tier) Limits { return b.cfg.Tiers[t] }

type bucket struct {
	tokens float64
	last   time.Time
}

func (b *Budget) take(key string, perMinute float64) bool {
	if perMinute <= 0 {
		return true
	}
	now := b.Now()
	bk, ok := b.buckets[key]
	if !ok {
		bk = &bucket{tokens: perMinute, last: now}
		b.buckets[key] = bk
	}
	bk.tokens = min(perMinute, bk.tokens+now.Sub(bk.last).Minutes()*perMinute)
	bk.last = now
	if bk.tokens < 1 {
		return false
	}
	bk.tokens--
	return true
}

// StartChat admits one free-text message. The returned func must be called when the turn
// ends; until then the user's next message gets ErrBusy.
func (b *Budget) StartChat(c authz.Caller) (func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.inflight[c.DiscordID] {
		return nil, ErrBusy
	}
	if !b.take("chat:"+c.DiscordID, b.cfg.Tiers[c.Tier].ChatPerMinute) {
		return nil, ErrRateLimited
	}
	b.inflight[c.DiscordID] = true
	return func() {
		b.mu.Lock()
		delete(b.inflight, c.DiscordID)
		b.mu.Unlock()
	}, nil
}

// AllowCommand admits one slash command, button or select.
func (b *Budget) AllowCommand(c authz.Caller) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.take("cmd:"+c.DiscordID, b.cfg.Tiers[c.Tier].CommandsPerMinute) {
		return ErrRateLimited
	}
	return nil
}

// CheckModel is called before every model call of a turn.
func (b *Budget) CheckModel(ctx context.Context, c authz.Caller, newTurn bool) error {
	day := b.Now()
	l := b.cfg.Tiers[c.Tier]
	u, err := b.store.GetUsage(ctx, c.DiscordID, day)
	if err != nil {
		return err
	}
	if l.DailyCostMicros > 0 && u.CostMicros >= l.DailyCostMicros {
		return &ExhaustedError{What: "your chat budget"}
	}
	if newTurn && l.DailyTurns > 0 && u.Turns >= l.DailyTurns {
		return &ExhaustedError{What: "your messages"}
	}
	if b.cfg.GlobalDailyCostMicros > 0 {
		total, err := b.store.TotalCost(ctx, day)
		if err != nil {
			return err
		}
		if total >= b.cfg.GlobalDailyCostMicros {
			return &ExhaustedError{What: "the shared chat budget"}
		}
	}
	return nil
}

// Charge records what a model call or turn cost.
func (b *Budget) Charge(ctx context.Context, c authz.Caller, u store.Usage) error {
	return b.store.AddUsage(ctx, c.DiscordID, b.Now(), u)
}

// ReserveBookJobs admits n new book downloads against the daily cap and counts them.
func (b *Budget) ReserveBookJobs(ctx context.Context, c authz.Caller, n int) error {
	l := b.cfg.Tiers[c.Tier]
	if l.BooksPerSeries > 0 && n > l.BooksPerSeries {
		return &LimitError{fmt.Sprintf("That is %d books; you can get up to %d at once.", n, l.BooksPerSeries)}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	u, err := b.store.GetUsage(ctx, c.DiscordID, b.Now())
	if err != nil {
		return err
	}
	if l.BookJobsPerDay > 0 && u.BookJobs+n > l.BookJobsPerDay {
		left := max(0, l.BookJobsPerDay-u.BookJobs)
		return &ExhaustedError{What: fmt.Sprintf("your book downloads (%d left today)", left)}
	}
	return b.store.AddUsage(ctx, c.DiscordID, b.Now(), store.Usage{BookJobs: n})
}
