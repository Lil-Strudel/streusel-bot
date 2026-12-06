package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/Lil-Strudel/streusel-bot/internal/llm"
)

// Mem is an in-memory Store for tests and for running without Postgres.
type Mem struct {
	mu            sync.Mutex
	users         map[string]User
	requests      map[string]Request
	jobs          map[int64]*memJob
	nextJob       int64
	actions       map[string]memAction
	conversations []memConversation
	chatThreads   map[string]*memChatThread
	messages      map[int64][]memMessage
	turns         []Turn
	toolCalls     []ToolCall
	usage         map[string]Usage
	audit         []AuditEntry
	webhooks      map[[32]byte]time.Time
	Now           func() time.Time
}

type memJob struct {
	Job
	leasedUntil time.Time
	done        bool
}

type memAction struct {
	PendingAction
	used bool
}

type memConversation struct {
	Conversation
	last time.Time
}

type memChatThread struct {
	ChatThread
	events []string
}

type memMessage struct {
	msg llm.Message
	at  time.Time
}

func NewMem() *Mem {
	return &Mem{
		users: map[string]User{}, requests: map[string]Request{}, jobs: map[int64]*memJob{},
		actions: map[string]memAction{}, messages: map[int64][]memMessage{}, usage: map[string]Usage{}, chatThreads: map[string]*memChatThread{},
		webhooks: map[[32]byte]time.Time{}, Now: time.Now,
	}
}

func (m *Mem) GetUser(_ context.Context, id string) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[id]
	if !ok {
		return User{}, ErrNotFound
	}
	return u, nil
}

func (m *Mem) LinkUser(_ context.Context, u User) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.Now()
	u.LinkedAt = &now
	m.users[u.DiscordID] = u
	return nil
}

func (m *Mem) CreateRequest(_ context.Context, r *Request) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r.ID == "" {
		r.ID = uuid.NewString()
	}
	now := m.Now()
	r.CreatedAt, r.UpdatedAt = now, now
	if r.Stage == "" {
		r.Stage = StageRequested
	}
	m.requests[r.ID] = clone(*r)
	return nil
}

func clone(r Request) Request {
	r.Seasons = slices.Clone(r.Seasons)
	return r
}

func (m *Mem) GetRequest(_ context.Context, id string) (Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.requests[id]
	if !ok {
		return Request{}, ErrNotFound
	}
	return clone(r), nil
}

func (m *Mem) UpdateRequest(_ context.Context, id string, fn func(*Request) error) (Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.requests[id]
	if !ok {
		return Request{}, ErrNotFound
	}
	r = clone(r)
	if err := fn(&r); err != nil {
		return Request{}, err
	}
	r.UpdatedAt = m.Now()
	if r.Stage.Done() && r.DoneAt == nil {
		now := m.Now()
		r.DoneAt = &now
	}
	m.requests[id] = r
	return clone(r), nil
}

func (m *Mem) list(keep func(Request) bool) []Request {
	var out []Request
	for _, r := range m.requests {
		if keep(r) {
			out = append(out, clone(r))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

func (m *Mem) OpenRequests(_ context.Context) ([]Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.list(func(r Request) bool { return !r.Stage.Done() }), nil
}

func (m *Mem) UserRequests(_ context.Context, id string, openOnly bool) ([]Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.list(func(r Request) bool { return r.RequesterID == id && (!openOnly || !r.Stage.Done()) }), nil
}

func (m *Mem) FindRequests(_ context.Context, f RequestFilter) ([]Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.list(func(r Request) bool { return matches(r, f) }), nil
}

func matches(r Request, f RequestFilter) bool {
	if f.Kind != "" && r.Kind != f.Kind {
		return false
	}
	switch {
	case f.SeerrRequestID != 0:
		return r.SeerrRequestID == f.SeerrRequestID
	case f.TmdbID != 0:
		return r.TmdbID == f.TmdbID
	case f.TvdbID != 0:
		return r.TvdbID == f.TvdbID
	case f.Title != "":
		return strings.Contains(strings.ToLower(r.Title), strings.ToLower(f.Title))
	}
	return false
}

func (m *Mem) EnqueueJob(_ context.Context, j Job) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextJob++
	j.ID = m.nextJob
	if j.RunAfter.IsZero() {
		j.RunAfter = m.Now()
	}
	m.jobs[j.ID] = &memJob{Job: j}
	return j.ID, nil
}

func (m *Mem) ClaimJobs(_ context.Context, n int, lease time.Duration) ([]Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.Now()
	var ids []int64
	for id, j := range m.jobs {
		if !j.done && !j.RunAfter.After(now) && !j.leasedUntil.After(now) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	var out []Job
	for _, id := range ids {
		if len(out) == n {
			break
		}
		j := m.jobs[id]
		j.leasedUntil = now.Add(lease)
		j.Attempts++
		out = append(out, j.Job)
	}
	return out, nil
}

func (m *Mem) FinishJob(_ context.Context, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j, ok := m.jobs[id]; ok {
		j.done = true
	}
	return nil
}

func (m *Mem) RescheduleJob(_ context.Context, id int64, runAfter time.Time, payload json.RawMessage, lastError string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return ErrNotFound
	}
	j.RunAfter, j.leasedUntil, j.LastError = runAfter, time.Time{}, lastError
	if payload != nil {
		j.Payload = payload
	}
	return nil
}

func (m *Mem) HasPendingJob(_ context.Context, kind, requestID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.jobs {
		if !j.done && j.Kind == kind && j.RequestID == requestID {
			return true, nil
		}
	}
	return false, nil
}

func (m *Mem) PendingJob(_ context.Context, kind, requestID string) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var best *memJob
	for _, j := range m.jobs {
		if !j.done && j.Kind == kind && j.RequestID == requestID && (best == nil || j.ID < best.ID) {
			best = j
		}
	}
	if best == nil {
		return Job{}, ErrNotFound
	}
	return best.Job, nil
}

// PendingJobs lists unfinished jobs, for tests.
func (m *Mem) PendingJobs() []Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Job
	for _, j := range m.jobs {
		if !j.done {
			out = append(out, j.Job)
		}
	}
	sort.Slice(out, func(i, k int) bool { return out[i].ID < out[k].ID })
	return out
}

func (m *Mem) SavePendingAction(_ context.Context, a PendingAction) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.actions[a.TokenHash] = memAction{PendingAction: a}
	return nil
}

func (m *Mem) UsePendingAction(_ context.Context, hash string, now time.Time) (PendingAction, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.actions[hash]
	if !ok || a.used || now.After(a.ExpiresAt) {
		return PendingAction{}, ErrUsed
	}
	a.used = true
	m.actions[hash] = a
	return a.PendingAction, nil
}

func (m *Mem) Conversation(_ context.Context, discordID, channelID, provider string, idle time.Duration) (Conversation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.Now()
	for i := len(m.conversations) - 1; i >= 0; i-- {
		c := &m.conversations[i]
		if c.DiscordID == discordID && c.ChannelID == channelID {
			if c.Provider == provider && now.Sub(c.last) < idle {
				c.last = now
				return c.Conversation, nil
			}
			break
		}
	}
	c := memConversation{Conversation: Conversation{ID: int64(len(m.conversations) + 1), DiscordID: discordID, ChannelID: channelID, Provider: provider}, last: now}
	m.conversations = append(m.conversations, c)
	return c.Conversation, nil
}

func (m *Mem) ThreadConversation(_ context.Context, threadID, starterID, provider string) (Conversation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.Now()
	for i := len(m.conversations) - 1; i >= 0; i-- {
		c := &m.conversations[i]
		if c.ChannelID == threadID && c.Provider == provider {
			c.last = now
			return c.Conversation, nil
		}
	}
	c := memConversation{Conversation: Conversation{ID: int64(len(m.conversations) + 1), DiscordID: starterID, ChannelID: threadID, Provider: provider}, last: now}
	m.conversations = append(m.conversations, c)
	return c.Conversation, nil
}

func (m *Mem) CreateChatThread(_ context.Context, t ChatThread) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.chatThreads[t.ThreadID]; !ok {
		t.CreatedAt, t.ClosedAt = m.Now(), nil
		m.chatThreads[t.ThreadID] = &memChatThread{ChatThread: t}
	}
	return nil
}

func (m *Mem) ChatThread(_ context.Context, threadID string) (ChatThread, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.chatThreads[threadID]
	if !ok {
		return ChatThread{}, ErrNotFound
	}
	return t.ChatThread, nil
}

func (m *Mem) SetChatThreadClosed(_ context.Context, threadID string, closed bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t, ok := m.chatThreads[threadID]; ok {
		t.ClosedAt = nil
		if closed {
			now := m.Now()
			t.ClosedAt = &now
		}
	}
	return nil
}

func (m *Mem) AddThreadEvent(_ context.Context, threadID, text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t, ok := m.chatThreads[threadID]; ok {
		t.events = append(t.events, text)
	}
	return nil
}

func (m *Mem) TakeThreadEvents(_ context.Context, threadID string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.chatThreads[threadID]
	if !ok {
		return nil, nil
	}
	events := t.events
	t.events = nil
	return events, nil
}

func (m *Mem) ThreadRequests(_ context.Context, threadID string) ([]Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.list(func(r Request) bool { return threadID != "" && r.Thread.ThreadID == threadID }), nil
}

func (m *Mem) AppendMessages(_ context.Context, id int64, msgs []llm.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, msg := range msgs {
		m.messages[id] = append(m.messages[id], memMessage{msg: msg, at: m.Now()})
	}
	return nil
}

func (m *Mem) RecentMessages(_ context.Context, id int64, n int) ([]llm.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	all := m.messages[id]
	if len(all) > n {
		all = all[len(all)-n:]
	}
	out := make([]llm.Message, len(all))
	for i, mm := range all {
		out[i] = mm.msg
	}
	return out, nil
}

func (m *Mem) ForgetUser(_ context.Context, discordID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.conversations {
		if c.DiscordID == discordID {
			delete(m.messages, c.ID)
		}
	}
	return nil
}

func (m *Mem) RecordTurn(_ context.Context, t Turn) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.turns = append(m.turns, t)
	return nil
}

func (m *Mem) RecordToolCall(_ context.Context, t ToolCall) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.toolCalls = append(m.toolCalls, t)
	return nil
}

// ToolCalls returns recorded tool calls, for tests.
func (m *Mem) ToolCalls() []ToolCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.toolCalls)
}

func usageKey(id string, day time.Time) string { return id + "|" + day.UTC().Format(time.DateOnly) }

func (m *Mem) AddUsage(_ context.Context, id string, day time.Time, u Usage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := usageKey(id, day)
	cur := m.usage[k]
	cur.Turns += u.Turns
	cur.TokensIn += u.TokensIn
	cur.TokensOut += u.TokensOut
	cur.CostMicros += u.CostMicros
	cur.BookJobs += u.BookJobs
	m.usage[k] = cur
	return nil
}

func (m *Mem) GetUsage(_ context.Context, id string, day time.Time) (Usage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.usage[usageKey(id, day)], nil
}

func (m *Mem) TotalCost(_ context.Context, day time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	suffix := "|" + day.UTC().Format(time.DateOnly)
	var total int64
	for k, u := range m.usage {
		if strings.HasSuffix(k, suffix) {
			total += u.CostMicros
		}
	}
	return total, nil
}

func (m *Mem) Audit(_ context.Context, e AuditEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.audit = append(m.audit, e)
	return nil
}

// AuditLog returns the audit entries, for tests.
func (m *Mem) AuditLog() []AuditEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.audit)
}

func (m *Mem) RecordWebhook(_ context.Context, source, eventType string, payload []byte) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := sha256.Sum256(append([]byte(source+"\x00"), payload...))
	if _, ok := m.webhooks[k]; ok {
		return true, nil
	}
	m.webhooks[k] = m.Now()
	return false, nil
}

func (m *Mem) Purge(_ context.Context, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, msgs := range m.messages {
		kept := msgs[:0]
		for _, mm := range msgs {
			if now.Sub(mm.at) < 30*24*time.Hour {
				kept = append(kept, mm)
			}
		}
		m.messages[id] = kept
	}
	for k, at := range m.webhooks {
		if now.Sub(at) > 7*24*time.Hour {
			delete(m.webhooks, k)
		}
	}
	return nil
}

func (m *Mem) Ping(context.Context) error { return nil }
func (m *Mem) Close()                     {}

var _ Store = (*Mem)(nil)
