package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/llm"
)

// suite runs against every Store implementation, so the in-memory store used in tests
// behaves like Postgres.
func suite(t *testing.T, s Store) {
	ctx := context.Background()

	t.Run("users", func(t *testing.T) {
		if _, err := s.GetUser(ctx, "nobody"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("err = %v", err)
		}
		if err := s.LinkUser(ctx, User{DiscordID: "u1", DisplayName: "Ann", SeerrUserID: 4, LinkedBy: "self"}); err != nil {
			t.Fatal(err)
		}
		u, err := s.GetUser(ctx, "u1")
		if err != nil || u.SeerrUserID != 4 || u.LinkedAt == nil {
			t.Fatalf("user = %+v, %v", u, err)
		}
	})

	t.Run("requests", func(t *testing.T) {
		r := &Request{Kind: TV, RequesterID: "u1", Title: "Black Clover", TmdbID: 73223, Seasons: []int{1}}
		if err := s.CreateRequest(ctx, r); err != nil {
			t.Fatal(err)
		}
		if r.ID == "" || r.Stage != StageRequested {
			t.Fatalf("created = %+v", r)
		}
		p := 43.0
		got, err := s.UpdateRequest(ctx, r.ID, func(r *Request) error {
			r.Stage, r.Progress, r.App = StageDownloading, &p, "qBittorrent"
			r.Thread = Thread{ChannelID: "c", ThreadID: "t", CardMessageID: "m", LastEditAt: time.Now()}
			return nil
		})
		if err != nil || got.Stage != StageDownloading || *got.Progress != 43 || got.Thread.ThreadID != "t" {
			t.Fatalf("updated = %+v, %v", got, err)
		}
		if _, err := s.UpdateRequest(ctx, r.ID, func(*Request) error { return errors.New("abort") }); err == nil {
			t.Fatal("want fn error")
		}
		found, _ := s.FindRequests(ctx, RequestFilter{Kind: TV, TmdbID: 73223})
		if len(found) != 1 || found[0].Seasons[0] != 1 {
			t.Fatalf("found = %+v", found)
		}
		open, _ := s.OpenRequests(ctx)
		if len(open) != 1 {
			t.Fatalf("open = %d", len(open))
		}
		done, _ := s.UpdateRequest(ctx, r.ID, func(r *Request) error { r.Stage = StageAvailable; return nil })
		if done.DoneAt == nil {
			t.Error("DoneAt not set")
		}
		open, _ = s.OpenRequests(ctx)
		mine, _ := s.UserRequests(ctx, "u1", false)
		if len(open) != 0 || len(mine) != 1 {
			t.Fatalf("open=%d mine=%d", len(open), len(mine))
		}
		if _, err := s.GetRequest(ctx, "not-a-uuid"); !errors.Is(err, ErrNotFound) {
			t.Errorf("err = %v", err)
		}
	})

	t.Run("jobs", func(t *testing.T) {
		r := &Request{Kind: Book, RequesterID: "u1", Title: "Dune"}
		s.CreateRequest(ctx, r)
		id, err := s.EnqueueJob(ctx, Job{Kind: "book", RequestID: r.ID, Payload: json.RawMessage(`{"step":"search"}`)})
		if err != nil {
			t.Fatal(err)
		}
		later, _ := s.EnqueueJob(ctx, Job{Kind: "book", RunAfter: time.Now().Add(time.Hour)})
		jobs, err := s.ClaimJobs(ctx, 10, time.Minute)
		if err != nil || len(jobs) != 1 || jobs[0].ID != id || jobs[0].Attempts != 1 {
			t.Fatalf("claimed = %+v, %v", jobs, err)
		}
		if again, _ := s.ClaimJobs(ctx, 10, time.Minute); len(again) != 0 {
			t.Fatal("leased job claimed twice")
		}
		if ok, _ := s.HasPendingJob(ctx, "book", r.ID); !ok {
			t.Error("HasPendingJob = false")
		}
		if j, err := s.PendingJob(ctx, "book", r.ID); err != nil || j.ID != id {
			t.Errorf("PendingJob = %+v, %v", j, err)
		}
		if _, err := s.PendingJob(ctx, "other", r.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("PendingJob(other) err = %v", err)
		}
		if err := s.RescheduleJob(ctx, id, time.Now().Add(-time.Second), json.RawMessage(`{"step":"queue"}`), "retry"); err != nil {
			t.Fatal(err)
		}
		jobs, _ = s.ClaimJobs(ctx, 10, time.Minute)
		if len(jobs) != 1 || string(jobs[0].Payload) != `{"step": "queue"}` && string(jobs[0].Payload) != `{"step":"queue"}` {
			t.Fatalf("rescheduled = %+v", jobs)
		}
		s.FinishJob(ctx, id)
		s.FinishJob(ctx, later)
		if ok, _ := s.HasPendingJob(ctx, "book", r.ID); ok {
			t.Error("finished job still pending")
		}
	})

	t.Run("pending actions are single use", func(t *testing.T) {
		a := PendingAction{TokenHash: "h1", Action: "cancel", Target: json.RawMessage(`{"request":"x"}`), RequestedBy: "a", ConfirmBy: "a",
			ExpiresAt: time.Now().Add(time.Minute)}
		if err := s.SavePendingAction(ctx, a); err != nil {
			t.Fatal(err)
		}
		got, err := s.UsePendingAction(ctx, "h1", time.Now())
		if err != nil || got.Action != "cancel" {
			t.Fatalf("got = %+v, %v", got, err)
		}
		if _, err := s.UsePendingAction(ctx, "h1", time.Now()); !errors.Is(err, ErrUsed) {
			t.Errorf("second use err = %v", err)
		}
		a.TokenHash = "h2"
		s.SavePendingAction(ctx, a)
		if _, err := s.UsePendingAction(ctx, "h2", time.Now().Add(time.Hour)); !errors.Is(err, ErrUsed) {
			t.Errorf("expired use err = %v", err)
		}
	})

	t.Run("conversations", func(t *testing.T) {
		c, err := s.Conversation(ctx, "u1", "ch", "fake:x", 30*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		msgs := []llm.Message{llm.UserText("hi"), {Role: llm.Assistant, Parts: []llm.Part{{Call: &llm.ToolCall{ID: "1", Name: "t", Args: json.RawMessage(`{}`)}}},
			Opaque: map[string]json.RawMessage{"fake:x": json.RawMessage(`{"a":1}`)}}}
		if err := s.AppendMessages(ctx, c.ID, msgs); err != nil {
			t.Fatal(err)
		}
		same, _ := s.Conversation(ctx, "u1", "ch", "fake:x", 30*time.Minute)
		if same.ID != c.ID {
			t.Error("conversation not resumed")
		}
		other, _ := s.Conversation(ctx, "u1", "ch", "fake:y", 30*time.Minute)
		if other.ID == c.ID {
			t.Error("provider switch must start a new conversation")
		}
		got, _ := s.RecentMessages(ctx, c.ID, 10)
		if len(got) != 2 || got[0].Text() != "hi" || got[1].Calls()[0].Name != "t" || got[1].Opaque["fake:x"] == nil {
			t.Fatalf("messages = %+v", got)
		}
		if last, _ := s.RecentMessages(ctx, c.ID, 1); len(last) != 1 || last[0].Role != llm.Assistant {
			t.Fatalf("last = %+v", last)
		}
		s.ForgetUser(ctx, "u1")
		if got, _ := s.RecentMessages(ctx, c.ID, 10); len(got) != 0 {
			t.Error("history kept after forget")
		}
	})

	t.Run("chat threads", func(t *testing.T) {
		if _, err := s.ChatThread(ctx, "th1"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("err = %v", err)
		}
		if err := s.CreateChatThread(ctx, ChatThread{ThreadID: "th1", ChannelID: "general", StarterID: "u2"}); err != nil {
			t.Fatal(err)
		}
		th, err := s.ChatThread(ctx, "th1")
		if err != nil || th.StarterID != "u2" || th.ChannelID != "general" || th.ClosedAt != nil {
			t.Fatalf("thread = %+v, %v", th, err)
		}

		c, err := s.ThreadConversation(ctx, "th1", "u2", "fake:x")
		if err != nil || c.DiscordID != "u2" {
			t.Fatalf("conversation = %+v, %v", c, err)
		}
		if again, _ := s.ThreadConversation(ctx, "th1", "u3", "fake:x"); again.ID != c.ID {
			t.Error("a second speaker must join the thread's conversation")
		}

		if events, _ := s.TakeThreadEvents(ctx, "th1"); len(events) != 0 {
			t.Fatalf("events = %v", events)
		}
		s.AddThreadEvent(ctx, "th1", "a")
		s.AddThreadEvent(ctx, "th1", "b")
		if events, _ := s.TakeThreadEvents(ctx, "th1"); len(events) != 2 || events[0] != "a" || events[1] != "b" {
			t.Fatalf("events = %v", events)
		}
		if events, _ := s.TakeThreadEvents(ctx, "th1"); len(events) != 0 {
			t.Fatalf("events not cleared: %v", events)
		}
		if events, err := s.TakeThreadEvents(ctx, "missing"); err != nil || len(events) != 0 {
			t.Fatalf("missing thread: %v, %v", events, err)
		}

		r := &Request{Kind: Audiobook, RequesterID: "u2", Title: "The Two Towers", Thread: Thread{ChannelID: "general", ThreadID: "th1"}}
		if err := s.CreateRequest(ctx, r); err != nil {
			t.Fatal(err)
		}
		got, _ := s.GetRequest(ctx, r.ID)
		if got.Thread.ThreadID != "th1" || got.Thread.ChannelID != "general" {
			t.Fatalf("thread not saved on create: %+v", got.Thread)
		}
		s.UpdateRequest(ctx, r.ID, func(r *Request) error { r.Stage = StageAvailable; return nil })
		if rs, _ := s.ThreadRequests(ctx, "th1"); len(rs) != 1 || rs[0].ID != r.ID {
			t.Fatalf("thread requests = %+v", rs)
		}

		s.SetChatThreadClosed(ctx, "th1", true)
		if th, _ := s.ChatThread(ctx, "th1"); th.ClosedAt == nil {
			t.Error("not closed")
		}
		s.SetChatThreadClosed(ctx, "th1", false)
		if th, _ := s.ChatThread(ctx, "th1"); th.ClosedAt != nil {
			t.Error("not reopened")
		}
	})

	t.Run("usage", func(t *testing.T) {
		day := time.Now()
		s.AddUsage(ctx, "u2", day, Usage{Turns: 1, CostMicros: 50000})
		s.AddUsage(ctx, "u2", day, Usage{Turns: 1, CostMicros: 25000, BookJobs: 1})
		s.AddUsage(ctx, "u3", day, Usage{CostMicros: 1})
		u, _ := s.GetUsage(ctx, "u2", day)
		if u.Turns != 2 || u.CostMicros != 75000 || u.BookJobs != 1 {
			t.Fatalf("usage = %+v", u)
		}
		if total, _ := s.TotalCost(ctx, day); total < 75001 {
			t.Errorf("total = %d", total)
		}
	})

	t.Run("webhooks dedupe", func(t *testing.T) {
		if dup, err := s.RecordWebhook(ctx, "sonarr", "Grab", []byte(`{"x":1}`)); err != nil || dup {
			t.Fatalf("dup=%v err=%v", dup, err)
		}
		if dup, _ := s.RecordWebhook(ctx, "sonarr", "Grab", []byte(`{"x":1}`)); !dup {
			t.Error("duplicate not detected")
		}
	})

	t.Run("accounting and purge", func(t *testing.T) {
		if err := s.RecordTurn(ctx, Turn{DiscordID: "u1", Provider: "fake:x", Stop: "end"}); err != nil {
			t.Fatal(err)
		}
		if err := s.RecordToolCall(ctx, ToolCall{DiscordID: "u1", Tool: "find_book", Frontend: "llm", Args: json.RawMessage(`{}`), Outcome: "ok"}); err != nil {
			t.Fatal(err)
		}
		if err := s.Audit(ctx, AuditEntry{Actor: "u1", Action: "deny", Target: "admin_action", Result: "denied"}); err != nil {
			t.Fatal(err)
		}
		if err := s.Purge(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestMem(t *testing.T) { suite(t, NewMem()) }

func TestPostgres(t *testing.T) {
	url := os.Getenv("STREUSEL_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("STREUSEL_TEST_DATABASE_URL not set")
	}
	s, err := Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, table := range []string{"users", "requests", "jobs", "pending_actions", "conversations", "usage_daily", "webhook_events", "agent_turns", "tool_calls", "audit_log"} {
		s.pool.Exec(context.Background(), "TRUNCATE "+table+" CASCADE")
	}
	suite(t, s)
}
