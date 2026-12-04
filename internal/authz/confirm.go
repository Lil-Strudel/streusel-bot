package authz

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

// Confirmations hands out single-use tokens for actions that need a person to press Confirm.
// A token is bound to the one user who may confirm it; the model can ask for one but can
// never use it.
type Confirmations struct {
	Key   []byte
	Store store.Actions
	TTL   time.Duration
	Now   func() time.Time
}

var ErrBadToken = errors.New("confirmation is not valid")

// Issue stores a pending action and returns its token.
func (c *Confirmations) Issue(ctx context.Context, action string, target any, requestedBy, confirmBy string) (string, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	raw, err := json.Marshal(target)
	if err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(nonce)
	token += "." + c.sign(token, confirmBy)
	err = c.Store.SavePendingAction(ctx, store.PendingAction{
		TokenHash: hash(token), Action: action, Target: raw,
		RequestedBy: requestedBy, ConfirmBy: confirmBy, ExpiresAt: c.now().Add(c.ttl()),
	})
	return token, err
}

// Redeem checks the token was issued for clicker and uses it up.
func (c *Confirmations) Redeem(ctx context.Context, token, clicker string) (store.PendingAction, error) {
	nonce, sig, ok := strings.Cut(token, ".")
	if !ok || !hmac.Equal([]byte(sig), []byte(c.sign(nonce, clicker))) {
		return store.PendingAction{}, ErrBadToken
	}
	a, err := c.Store.UsePendingAction(ctx, hash(token), c.now())
	if err != nil {
		return store.PendingAction{}, ErrBadToken
	}
	if a.ConfirmBy != clicker {
		return store.PendingAction{}, ErrBadToken
	}
	return a, nil
}

func (c *Confirmations) sign(nonce, user string) string {
	m := hmac.New(sha256.New, c.Key)
	m.Write([]byte(nonce + "|" + user))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil)[:18])
}

func hash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

func (c *Confirmations) ttl() time.Duration {
	if c.TTL == 0 {
		return 10 * time.Minute
	}
	return c.TTL
}

func (c *Confirmations) now() time.Time {
	if c.Now == nil {
		return time.Now()
	}
	return c.Now()
}
