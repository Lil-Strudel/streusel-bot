package budget

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/authz"
	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

func TestChatRateAndBusy(t *testing.T) {
	now := time.Now()
	b := New(DefaultConfig(), store.NewMem())
	b.Now = func() time.Time { return now }
	friend := authz.Caller{DiscordID: "f", Tier: authz.Friend}
	done, err := b.StartChat(friend)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.StartChat(friend); !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v, want busy", err)
	}
	done()
	for i := 0; i < 3; i++ {
		d, err := b.StartChat(friend)
		if err != nil {
			t.Fatalf("message %d: %v", i+2, err)
		}
		d()
	}
	if _, err := b.StartChat(friend); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("fifth message in a minute: err = %v", err)
	}
	now = now.Add(15 * time.Second)
	if d, err := b.StartChat(friend); err != nil {
		t.Fatalf("after refill: %v", err)
	} else {
		d()
	}
}

func TestDailyBudgets(t *testing.T) {
	ctx := context.Background()
	s := store.NewMem()
	b := New(DefaultConfig(), s)
	friend := authz.Caller{DiscordID: "f", Tier: authz.Friend}
	if err := b.CheckModel(ctx, friend, true); err != nil {
		t.Fatal(err)
	}
	b.Charge(ctx, friend, store.Usage{Turns: 1, CostMicros: 500_000})
	var ex *ExhaustedError
	if err := b.CheckModel(ctx, friend, false); !errors.As(err, &ex) {
		t.Fatalf("err = %v", err)
	}
	household := authz.Caller{DiscordID: "h", Tier: authz.Household}
	b.Charge(ctx, household, store.Usage{CostMicros: 1_000_000})
	b.Charge(ctx, authz.Caller{DiscordID: "a", Tier: authz.Admin}, store.Usage{CostMicros: 9_000_000})
	b.Charge(ctx, authz.Caller{DiscordID: "h2", Tier: authz.Household}, store.Usage{CostMicros: 5_000_000})
	if err := b.CheckModel(ctx, household, true); !errors.As(err, &ex) || ex.What != "the shared chat budget" {
		t.Fatalf("global cap: err = %v", err)
	}
}

func TestBookJobs(t *testing.T) {
	ctx := context.Background()
	b := New(DefaultConfig(), store.NewMem())
	friend := authz.Caller{DiscordID: "f", Tier: authz.Friend}
	if err := b.ReserveBookJobs(ctx, friend, 11); err == nil {
		t.Error("series over the cap allowed")
	}
	if err := b.ReserveBookJobs(ctx, friend, 4); err != nil {
		t.Fatal(err)
	}
	if err := b.ReserveBookJobs(ctx, friend, 2); err == nil {
		t.Error("daily cap not enforced")
	}
	if err := b.ReserveBookJobs(ctx, friend, 1); err != nil {
		t.Errorf("last allowed job refused: %v", err)
	}
	if err := b.ReserveBookJobs(ctx, authz.Caller{DiscordID: "a", Tier: authz.Admin}, 100); err != nil {
		t.Errorf("admin limited: %v", err)
	}
}
