// Package store is Streusel's state: user links, requests and their threads, jobs, pending
// admin confirmations, conversations, usage and the audit log. Postgres (pg.go) is the real
// store; Mem is an in-memory one for tests and for running without a database.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/llm"
)

var (
	ErrNotFound = errors.New("not found")
	// ErrUsed is returned for a confirmation that was already used or has expired.
	ErrUsed = errors.New("already used or expired")
)

type User struct {
	DiscordID      string
	DisplayName    string
	SeerrUserID    int
	JellyfinUserID string
	LinkedAt       *time.Time
	LinkedBy       string
}

type Kind string

const (
	TV        Kind = "tv"
	Movie     Kind = "movie"
	Book      Kind = "book"
	Audiobook Kind = "audiobook"
)

func (k Kind) IsBook() bool { return k == Book || k == Audiobook }

// Stage is where a request is. The status tracer and the book job both report one.
type Stage string

const (
	StageRequested       Stage = "requested"
	StageAwaitApproval   Stage = "awaiting_approval"
	StageDeclined        Stage = "declined"
	StageNotInArr        Stage = "not_in_arr"
	StageUnmonitored     Stage = "unmonitored"
	StageSearching       Stage = "searching"
	StageNoRelease       Stage = "no_release_found"
	StageNeedsChoice     Stage = "needs_choice"
	StageDownloading     Stage = "downloading"
	StageStalled         Stage = "stalled"
	StageImportBlocked   Stage = "import_blocked"
	StageFinishing       Stage = "finishing"
	StageMayBeWrong      Stage = "may_be_wrong"
	StageFailed          Stage = "failed"
	StageCancelled       Stage = "cancelled"
	StageAvailable       Stage = "available"
	StageStillWatching   Stage = "still_downloading"
	StagePartlyAvailable Stage = "partially_available"
)

// Done reports a stage after which nothing more will happen without someone acting.
func (s Stage) Done() bool {
	switch s {
	case StageAvailable, StageDeclined, StageFailed, StageCancelled, StageMayBeWrong:
		return true
	}
	return false
}

type Thread struct {
	ChannelID     string
	ThreadID      string
	CardMessageID string
	RenderHash    string
	LastEditAt    time.Time
}

type Request struct {
	ID          string
	Kind        Kind
	RequesterID string
	Title       string
	Year        string
	PosterURL   string
	TmdbID      int
	TvdbID      int
	BookID      string
	Seasons     []int

	SeerrRequestID  int
	ArrID           int
	ShelfmarkTaskID string

	Stage    Stage
	Detail   string
	App      string
	Progress *float64
	ETA      *time.Time

	Thread    Thread
	Notified  bool
	CreatedAt time.Time
	UpdatedAt time.Time
	DoneAt    *time.Time
}

// Job is durable background work: a book download, or reconciling one request.
type Job struct {
	ID        int64
	Kind      string
	RequestID string
	Payload   json.RawMessage
	Attempts  int
	RunAfter  time.Time
	LastError string
}

type PendingAction struct {
	TokenHash   string
	Action      string
	Target      json.RawMessage
	RequestedBy string
	ConfirmBy   string
	ExpiresAt   time.Time
}

type Conversation struct {
	ID        int64
	DiscordID string
	ChannelID string
	Provider  string
}

// ChatThread is a Discord thread Streusel opened for a conversation. Requests started in it
// post their cards there, and it is archived once all of them are done.
type ChatThread struct {
	ThreadID  string
	ChannelID string
	StarterID string
	CreatedAt time.Time
	ClosedAt  *time.Time
}

type Turn struct {
	ConversationID int64
	DiscordID      string
	TraceID        string
	Provider       string
	Usage          llm.Usage
	CostMicros     int64
	ToolCalls      int
	Stop           string
	Latency        time.Duration
}

type ToolCall struct {
	TraceID   string
	DiscordID string
	Tool      string
	Frontend  string
	Args      json.RawMessage
	Outcome   string
	Error     string
	Duration  time.Duration
}

type Usage struct {
	Turns      int
	TokensIn   int
	TokensOut  int
	CostMicros int64
	BookJobs   int
}

type AuditEntry struct {
	Actor  string
	Action string
	Target string
	Result string
}

type Users interface {
	GetUser(ctx context.Context, discordID string) (User, error)
	LinkUser(ctx context.Context, u User) error
}

type Requests interface {
	CreateRequest(ctx context.Context, r *Request) error
	GetRequest(ctx context.Context, id string) (Request, error)
	// UpdateRequest applies fn to the current row under a lock and saves the result.
	UpdateRequest(ctx context.Context, id string, fn func(*Request) error) (Request, error)
	OpenRequests(ctx context.Context) ([]Request, error)
	UserRequests(ctx context.Context, discordID string, openOnly bool) ([]Request, error)
	FindRequests(ctx context.Context, f RequestFilter) ([]Request, error)
}

// RequestFilter matches open requests by any one external id.
type RequestFilter struct {
	Kind           Kind
	TmdbID         int
	TvdbID         int
	SeerrRequestID int
	Title          string
}

type Jobs interface {
	EnqueueJob(ctx context.Context, j Job) (int64, error)
	// ClaimJobs leases up to n due jobs so no other runner takes them until the lease ends.
	ClaimJobs(ctx context.Context, n int, lease time.Duration) ([]Job, error)
	FinishJob(ctx context.Context, id int64) error
	RescheduleJob(ctx context.Context, id int64, runAfter time.Time, payload json.RawMessage, lastError string) error
	HasPendingJob(ctx context.Context, kind, requestID string) (bool, error)
	// PendingJob returns the oldest unfinished job of a kind for a request.
	PendingJob(ctx context.Context, kind, requestID string) (Job, error)
}

type Actions interface {
	SavePendingAction(ctx context.Context, a PendingAction) error
	// UsePendingAction marks the action used and returns it, once.
	UsePendingAction(ctx context.Context, tokenHash string, now time.Time) (PendingAction, error)
}

type Conversations interface {
	// Conversation returns the user's conversation in a channel, or starts a new one when the
	// last was idle longer than idle or used another provider.
	Conversation(ctx context.Context, discordID, channelID, provider string, idle time.Duration) (Conversation, error)
	// ThreadConversation returns the one conversation of a chat thread, shared by everyone in
	// it and never reset for being idle.
	ThreadConversation(ctx context.Context, threadID, starterID, provider string) (Conversation, error)
	AppendMessages(ctx context.Context, conversationID int64, msgs []llm.Message) error
	RecentMessages(ctx context.Context, conversationID int64, n int) ([]llm.Message, error)
	ForgetUser(ctx context.Context, discordID string) error
}

type ChatThreads interface {
	CreateChatThread(ctx context.Context, t ChatThread) error
	ChatThread(ctx context.Context, threadID string) (ChatThread, error)
	SetChatThreadClosed(ctx context.Context, threadID string, closed bool) error
	// AddThreadEvent queues a note, such as a button press, for the thread's next agent turn.
	AddThreadEvent(ctx context.Context, threadID, text string) error
	// TakeThreadEvents returns the queued notes and clears them.
	TakeThreadEvents(ctx context.Context, threadID string) ([]string, error)
	// ThreadRequests returns every request started in a thread, open or done.
	ThreadRequests(ctx context.Context, threadID string) ([]Request, error)
}

type Accounting interface {
	RecordTurn(ctx context.Context, t Turn) error
	RecordToolCall(ctx context.Context, t ToolCall) error
	AddUsage(ctx context.Context, discordID string, day time.Time, u Usage) error
	GetUsage(ctx context.Context, discordID string, day time.Time) (Usage, error)
	TotalCost(ctx context.Context, day time.Time) (int64, error)
	Audit(ctx context.Context, e AuditEntry) error
}

type Webhooks interface {
	// RecordWebhook stores a raw event; dup is true when the same payload was seen before.
	RecordWebhook(ctx context.Context, source, eventType string, payload []byte) (dup bool, err error)
}

type Store interface {
	Users
	Requests
	Jobs
	Actions
	Conversations
	ChatThreads
	Accounting
	Webhooks
	// Purge enforces retention: chat content after 30 days, raw webhooks after 7.
	Purge(ctx context.Context, now time.Time) error
	Ping(ctx context.Context) error
	Close()
}
