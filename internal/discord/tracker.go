package discord

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	dc "github.com/disgoorg/disgo/discord"

	"github.com/Lil-Strudel/streusel-bot/internal/books"
	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

// Poster is the slice of Discord the tracker uses.
type Poster interface {
	CreateThread(ctx context.Context, channelID, name string) (string, error)
	Send(ctx context.Context, channelID string, msg dc.MessageCreate) (string, error)
	Edit(ctx context.Context, channelID, messageID string, msg dc.MessageUpdate) error
	AddMember(ctx context.Context, threadID, userID string) error
	Archive(ctx context.Context, threadID string) error
}

// Tracker keeps each request's thread card current. Services call Notify after every change;
// the card is edited at most once per MinEdit and only when what it shows changed.
type Tracker struct {
	Poster    Poster
	Store     store.Store
	ChannelID string
	Choices   func(ctx context.Context, requestID string) ([]books.Choice, error)
	Log       *slog.Logger
	MinEdit   time.Duration
	Now       func() time.Time
	// Busy reports an agent turn running in a chat thread; the thread is not closed under it.
	Busy func(threadID string) bool

	locks    sync.Map
	mu       sync.Mutex
	pending  map[string]*time.Timer
	deferred map[string]bool
}

func (t *Tracker) now() time.Time {
	if t.Now == nil {
		return time.Now()
	}
	return t.Now()
}

func (t *Tracker) lock(id string) func() {
	m, _ := t.locks.LoadOrStore(id, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// Notify creates the request's thread the first time, so a reply can link it right away;
// card edits after that are throttled and run in the background.
func (t *Tracker) Notify(ctx context.Context, r store.Request) {
	unlock := t.lock(r.ID)
	defer unlock()
	ctx = context.WithoutCancel(ctx)
	fresh, err := t.Store.GetRequest(ctx, r.ID)
	if err == nil {
		r = fresh
	}
	if r.Thread.ThreadID == "" {
		if err := t.createThread(ctx, r); err != nil {
			t.Log.Error("create request thread", "request_id", r.ID, "err", err)
		}
		return
	}
	if r.Thread.CardMessageID == "" {
		if err := t.postCard(ctx, r); err != nil {
			t.Log.Error("post request card", "request_id", r.ID, "err", err)
		}
		return
	}
	t.render(ctx, r)
}

// createThread saves the thread before posting the card, so a card Discord rejects is retried
// in the same thread on the next change instead of opening another thread.
func (t *Tracker) createThread(ctx context.Context, r store.Request) error {
	threadID, err := t.Poster.CreateThread(ctx, t.ChannelID, ThreadName(r))
	if err != nil {
		return err
	}
	r, err = t.Store.UpdateRequest(ctx, r.ID, func(x *store.Request) error {
		x.Thread = store.Thread{ChannelID: t.ChannelID, ThreadID: threadID}
		return nil
	})
	if err != nil {
		return err
	}
	if err := t.Poster.AddMember(ctx, threadID, r.RequesterID); err != nil {
		t.Log.Warn("add requester to thread", "err", err)
	}
	return t.postCard(ctx, r)
}

func (t *Tracker) postCard(ctx context.Context, r store.Request) error {
	msg, hash := t.cardMessage(ctx, r)
	msgID, err := t.Poster.Send(ctx, r.Thread.ThreadID, msg)
	if err != nil {
		return err
	}
	_, err = t.Store.UpdateRequest(ctx, r.ID, func(x *store.Request) error {
		x.Thread.CardMessageID, x.Thread.RenderHash, x.Thread.LastEditAt = msgID, hash, t.now()
		return nil
	})
	return err
}

func (t *Tracker) cardMessage(ctx context.Context, r store.Request) (dc.MessageCreate, string) {
	x := CardExtras{Now: t.now()}
	if r.Stage == store.StageNeedsChoice && t.Choices != nil {
		x.Choices, _ = t.Choices(ctx, r.ID)
	}
	comps := Card(r, x)
	raw, _ := json.Marshal(comps)
	sum := sha256.Sum256(raw)
	return dc.MessageCreate{Flags: dc.MessageFlagIsComponentsV2, Components: comps,
		AllowedMentions: &dc.AllowedMentions{}}, hex.EncodeToString(sum[:8])
}

func (t *Tracker) render(ctx context.Context, r store.Request) {
	msg, hash := t.cardMessage(ctx, r)
	if hash != r.Thread.RenderHash {
		wait := t.MinEdit - t.now().Sub(r.Thread.LastEditAt)
		if wait > 0 {
			t.later(r.ID, wait)
		} else {
			comps := msg.Components
			if err := t.Poster.Edit(ctx, r.Thread.ThreadID, r.Thread.CardMessageID, dc.MessageUpdate{Components: &comps}); err != nil {
				t.Log.Warn("edit card", "request_id", r.ID, "err", err)
				return
			}
			r, _ = t.Store.UpdateRequest(ctx, r.ID, func(x *store.Request) error {
				x.Thread.RenderHash, x.Thread.LastEditAt = hash, t.now()
				return nil
			})
		}
	}
	if r.Stage.Done() && !r.Notified {
		t.ping(ctx, r)
	}
}

// later edits the card once the throttle window has passed, picking up whatever the
// request looks like by then.
func (t *Tracker) later(id string, wait time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.pending == nil {
		t.pending = map[string]*time.Timer{}
	}
	if _, ok := t.pending[id]; ok {
		return
	}
	t.pending[id] = time.AfterFunc(wait, func() {
		t.mu.Lock()
		delete(t.pending, id)
		t.mu.Unlock()
		if r, err := t.Store.GetRequest(context.Background(), id); err == nil {
			t.Notify(context.Background(), r)
		}
	})
}

// ping is a new message rather than an edit, because edits never notify anyone.
func (t *Tracker) ping(ctx context.Context, r store.Request) {
	var text string
	switch r.Stage {
	case store.StageAvailable:
		text = fmt.Sprintf("<@%s> ✅ **%s** is ready.", r.RequesterID, escape(r.Title))
	case store.StageMayBeWrong:
		text = fmt.Sprintf("<@%s> ⚠️ **%s** finished, but the file may be the wrong book. The admin has been told.", r.RequesterID, escape(r.Title))
	case store.StageDeclined:
		text = fmt.Sprintf("<@%s> 🚫 **%s** was declined.", r.RequesterID, escape(r.Title))
	case store.StageCancelled:
		text = fmt.Sprintf("<@%s> 🛑 **%s** was cancelled.", r.RequesterID, escape(r.Title))
	default:
		text = fmt.Sprintf("<@%s> ❌ **%s** didn't work out: %s", r.RequesterID, escape(r.Title), escape(truncate(r.Detail, 300)))
	}
	_, err := t.Poster.Send(ctx, r.Thread.ThreadID, dc.MessageCreate{Content: text,
		AllowedMentions: &dc.AllowedMentions{Users: []snowflakeID{mustID(r.RequesterID)}}})
	if err != nil {
		t.Log.Warn("ping requester", "request_id", r.ID, "err", err)
		return
	}
	t.Store.UpdateRequest(ctx, r.ID, func(x *store.Request) error { x.Notified = true; return nil })
	t.CloseIfDone(ctx, r.Thread.ThreadID)
}

const signOff = "All done~ enjoy every minute of it! (ﾉ◕ヮ◕)ﾉ*:･ﾟ✧ I'm closing this thread, but mention me anytime if you need more!"

// CloseIfDone archives a chat thread once every request started in it is done and its
// requester pinged. If a turn is running there, closing waits for ThreadIdle.
func (t *Tracker) CloseIfDone(ctx context.Context, threadID string) {
	if threadID == "" {
		return
	}
	unlock := t.lock("thread:" + threadID)
	defer unlock()
	th, err := t.Store.ChatThread(ctx, threadID)
	if err != nil || th.ClosedAt != nil {
		return
	}
	rs, err := t.Store.ThreadRequests(ctx, threadID)
	if err != nil || len(rs) == 0 {
		return
	}
	for _, r := range rs {
		if !r.Stage.Done() || !r.Notified {
			return
		}
	}
	if t.Busy != nil && t.Busy(threadID) {
		t.mu.Lock()
		if t.deferred == nil {
			t.deferred = map[string]bool{}
		}
		t.deferred[threadID] = true
		t.mu.Unlock()
		return
	}
	if _, err := t.Poster.Send(ctx, threadID, dc.MessageCreate{Content: signOff, AllowedMentions: &dc.AllowedMentions{}}); err != nil {
		t.Log.Warn("sign off chat thread", "thread_id", threadID, "err", err)
	}
	if err := t.Store.SetChatThreadClosed(ctx, threadID, true); err != nil {
		t.Log.Error("close chat thread", "thread_id", threadID, "err", err)
		return
	}
	if err := t.Poster.Archive(ctx, threadID); err != nil {
		t.Log.Warn("archive chat thread", "thread_id", threadID, "err", err)
	}
}

// ThreadIdle closes a chat thread whose last request finished while a turn was running.
func (t *Tracker) ThreadIdle(ctx context.Context, threadID string) {
	t.mu.Lock()
	deferred := t.deferred[threadID]
	delete(t.deferred, threadID)
	t.mu.Unlock()
	if deferred {
		t.CloseIfDone(ctx, threadID)
	}
}
