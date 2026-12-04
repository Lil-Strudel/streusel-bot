package authz

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

type members map[string][]string

func (m members) MemberRoles(_ context.Context, _, user string) ([]string, error) {
	r, ok := m[user]
	if !ok {
		return nil, errors.New("unknown member")
	}
	return r, nil
}

func TestResolve(t *testing.T) {
	r := &Resolver{GuildID: "g", AdminID: "admin", HouseholdRole: "rh", FriendRole: "rf",
		Members: members{"dm-friend": {"rf"}, "dm-none": {}}}
	ctx := context.Background()
	for _, tc := range []struct {
		user  string
		roles []string
		want  Tier
	}{
		{"admin", nil, Admin},
		{"admin", []string{}, Admin},
		{"x", []string{"rh", "rf"}, Household},
		{"x", []string{"rf"}, Friend},
		{"x", []string{"something"}, None},
		{"dm-friend", nil, Friend},
		{"dm-none", nil, None},
	} {
		got, err := r.Resolve(ctx, tc.user, tc.roles)
		if err != nil || got != tc.want {
			t.Errorf("Resolve(%s, %v) = %v, %v; want %v", tc.user, tc.roles, got, err, tc.want)
		}
	}
	if _, err := r.Resolve(ctx, "stranger", nil); err == nil {
		t.Error("unknown member should error")
	}
}

func TestCheckMatrix(t *testing.T) {
	for tool, need := range policy {
		for tier := None; tier <= Admin; tier++ {
			err := Check(Caller{DiscordID: "u", Tier: tier}, tool)
			allowed := tier >= need && tier != None
			if (err == nil) != allowed {
				t.Errorf("Check(%v, %s) = %v; allowed should be %v", tier, tool, err, allowed)
			}
			if err != nil && !errors.Is(err, ErrDenied) {
				t.Errorf("error does not wrap ErrDenied: %v", err)
			}
		}
	}
	if Check(Caller{Tier: Admin}, "unlisted_tool") == nil {
		t.Error("a tool without policy must be denied even to the admin")
	}
}

func TestConfirmations(t *testing.T) {
	ctx := context.Background()
	c := &Confirmations{Key: []byte("k"), Store: store.NewMem()}
	token, err := c.Issue(ctx, "cancel", map[string]string{"request": "r1"}, "admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Redeem(ctx, token, "friend"); !errors.Is(err, ErrBadToken) {
		t.Errorf("someone else redeemed: %v", err)
	}
	a, err := c.Redeem(ctx, token, "admin")
	if err != nil || a.Action != "cancel" {
		t.Fatalf("redeem = %+v, %v", a, err)
	}
	if _, err := c.Redeem(ctx, token, "admin"); !errors.Is(err, ErrBadToken) {
		t.Error("token redeemed twice")
	}
	if _, err := c.Redeem(ctx, "forged.token", "admin"); !errors.Is(err, ErrBadToken) {
		t.Error("forged token accepted")
	}
	old := &Confirmations{Key: []byte("k"), Store: c.Store, Now: func() time.Time { return time.Now().Add(-time.Hour) }}
	token, _ = old.Issue(ctx, "cancel", nil, "admin", "admin")
	if _, err := c.Redeem(ctx, token, "admin"); !errors.Is(err, ErrBadToken) {
		t.Error("expired token accepted")
	}
}
