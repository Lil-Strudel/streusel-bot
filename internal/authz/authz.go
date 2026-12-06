// Package authz decides who may do what. A caller's tier comes only from Discord: the admin is
// one user ID pinned in config, and the other tiers are server roles. Nothing a user or the
// model says can change it.
package authz

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

type Tier int

const (
	None Tier = iota
	Friend
	Household
	Admin
)

func (t Tier) String() string {
	switch t {
	case Friend:
		return "friend"
	case Household:
		return "household"
	case Admin:
		return "admin"
	}
	return "none"
}

// Caller is the person behind an interaction.
type Caller struct {
	DiscordID   string
	Name        string
	Tier        Tier
	SeerrUserID int
	// ThreadID is the Streusel chat thread the caller is talking in, if any; requests they
	// start there post their cards in it. ThreadParentID is the channel that thread is in.
	ThreadID       string
	ThreadParentID string
}

// ErrDenied is returned when the caller's tier is too low.
var ErrDenied = errors.New("not allowed")

// DeniedError says what tier an action needed.
type DeniedError struct {
	Tool string
	Have Tier
	Need Tier
}

func (e *DeniedError) Error() string {
	return fmt.Sprintf("%s needs %s, caller is %s", e.Tool, e.Need, e.Have)
}

func (e *DeniedError) Unwrap() error { return ErrDenied }

// policy is the single table of which tier each tool needs. Registering a tool that is not
// listed here panics, so every tool has a decision.
var policy = map[string]Tier{
	"find_media":    Friend,
	"request_media": Friend,
	"find_book":     Friend,
	"get_book":      Friend,
	"media_status":  Friend,
	"my_requests":   Friend,
	"admin_action":  Admin,
}

// Required returns the tier a tool needs, and whether the tool has a policy at all.
func Required(tool string) (Tier, bool) {
	t, ok := policy[tool]
	return t, ok
}

func Check(c Caller, tool string) error {
	need, ok := policy[tool]
	if !ok {
		return &DeniedError{Tool: tool, Have: c.Tier, Need: Admin + 1}
	}
	if c.Tier < need || c.Tier == None {
		return &DeniedError{Tool: tool, Have: c.Tier, Need: need}
	}
	return nil
}

// Members looks up a member's role IDs in the server.
type Members interface {
	MemberRoles(ctx context.Context, guildID, userID string) ([]string, error)
}

type Resolver struct {
	GuildID       string
	AdminID       string
	HouseholdRole string
	FriendRole    string
	Members       Members
	TTL           time.Duration

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	tier Tier
	at   time.Time
}

// Resolve returns a user's tier. roles are the member's roles when the interaction carried
// them (anything in the server does); for a DM they are nil and fetched from Discord.
func (r *Resolver) Resolve(ctx context.Context, userID string, roles []string) (Tier, error) {
	if userID != "" && userID == r.AdminID {
		return Admin, nil
	}
	if roles != nil {
		return r.fromRoles(roles), nil
	}
	r.mu.Lock()
	if c, ok := r.cache[userID]; ok && time.Since(c.at) < r.ttl() {
		r.mu.Unlock()
		return c.tier, nil
	}
	r.mu.Unlock()
	roles, err := r.Members.MemberRoles(ctx, r.GuildID, userID)
	if err != nil {
		return None, err
	}
	tier := r.fromRoles(roles)
	r.mu.Lock()
	if r.cache == nil {
		r.cache = map[string]cached{}
	}
	r.cache[userID] = cached{tier, time.Now()}
	r.mu.Unlock()
	return tier, nil
}

func (r *Resolver) ttl() time.Duration {
	if r.TTL == 0 {
		return 5 * time.Minute
	}
	return r.TTL
}

func (r *Resolver) fromRoles(roles []string) Tier {
	switch {
	case r.HouseholdRole != "" && slices.Contains(roles, r.HouseholdRole):
		return Household
	case r.FriendRole != "" && slices.Contains(roles, r.FriendRole):
		return Friend
	}
	return None
}
