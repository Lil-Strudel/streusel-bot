package store

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/Lil-Strudel/streusel-bot/internal/llm"
)

//go:embed migrations/*.sql
var migrations embed.FS

type PG struct{ pool *pgxpool.Pool }

// Open connects and applies pending migrations.
func Open(ctx context.Context, url string) (*PG, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	if err := migrate(ctx, pool); err != nil {
		pool.Close()
		return nil, err
	}
	return &PG{pool: pool}, nil
}

func migrate(ctx context.Context, pool *pgxpool.Pool) error {
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	p, err := goose.NewProvider(goose.DialectPostgres, db, mustSub(migrations, "migrations"))
	if err != nil {
		return err
	}
	_, err = p.Up(ctx)
	return err
}

func mustSub(f fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(f, dir)
	if err != nil {
		panic(err)
	}
	return sub
}

func (s *PG) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }
func (s *PG) Close()                         { s.pool.Close() }

func (s *PG) GetUser(ctx context.Context, id string) (User, error) {
	var u User
	err := s.pool.QueryRow(ctx, `SELECT discord_id, display_name, seerr_user_id, jellyfin_user_id, linked_at, linked_by
		FROM users WHERE discord_id = $1`, id).Scan(&u.DiscordID, &u.DisplayName, &u.SeerrUserID, &u.JellyfinUserID, &u.LinkedAt, &u.LinkedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

func (s *PG) LinkUser(ctx context.Context, u User) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO users (discord_id, display_name, seerr_user_id, jellyfin_user_id, linked_at, linked_by)
		VALUES ($1, $2, $3, $4, now(), $5)
		ON CONFLICT (discord_id) DO UPDATE SET display_name = $2, seerr_user_id = $3, jellyfin_user_id = $4, linked_at = now(), linked_by = $5`,
		u.DiscordID, u.DisplayName, u.SeerrUserID, u.JellyfinUserID, u.LinkedBy)
	return err
}

const requestCols = `id, kind, requester_id, title, year, poster_url, tmdb_id, tvdb_id, book_id, seasons,
	seerr_request_id, arr_id, shelfmark_task_id, stage, detail, app, progress, eta,
	thread_channel_id, thread_id, card_message_id, render_hash, last_edit_at, notified, created_at, updated_at, done_at`

func scanRequest(row pgx.Row) (Request, error) {
	var r Request
	var id uuid.UUID
	var seasons []int32
	var lastEdit *time.Time
	err := row.Scan(&id, &r.Kind, &r.RequesterID, &r.Title, &r.Year, &r.PosterURL, &r.TmdbID, &r.TvdbID, &r.BookID, &seasons,
		&r.SeerrRequestID, &r.ArrID, &r.ShelfmarkTaskID, &r.Stage, &r.Detail, &r.App, &r.Progress, &r.ETA,
		&r.Thread.ChannelID, &r.Thread.ThreadID, &r.Thread.CardMessageID, &r.Thread.RenderHash, &lastEdit, &r.Notified,
		&r.CreatedAt, &r.UpdatedAt, &r.DoneAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Request{}, ErrNotFound
	}
	r.ID = id.String()
	for _, s := range seasons {
		r.Seasons = append(r.Seasons, int(s))
	}
	if lastEdit != nil {
		r.Thread.LastEditAt = *lastEdit
	}
	return r, err
}

func (s *PG) collect(ctx context.Context, query string, args ...any) ([]Request, error) {
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Request
	for rows.Next() {
		r, err := scanRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *PG) CreateRequest(ctx context.Context, r *Request) error {
	if r.ID == "" {
		r.ID = uuid.NewString()
	}
	if r.Stage == "" {
		r.Stage = StageRequested
	}
	row := s.pool.QueryRow(ctx, `INSERT INTO requests (id, kind, requester_id, title, year, poster_url, tmdb_id, tvdb_id, book_id,
		seasons, seerr_request_id, arr_id, shelfmark_task_id, stage, detail, app, thread_channel_id, thread_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18) RETURNING created_at, updated_at`,
		r.ID, r.Kind, r.RequesterID, r.Title, r.Year, r.PosterURL, r.TmdbID, r.TvdbID, r.BookID, seasons(r.Seasons),
		r.SeerrRequestID, r.ArrID, r.ShelfmarkTaskID, r.Stage, r.Detail, r.App, r.Thread.ChannelID, r.Thread.ThreadID)
	return row.Scan(&r.CreatedAt, &r.UpdatedAt)
}

func seasons(s []int) []int32 {
	out := make([]int32, len(s))
	for i, v := range s {
		out[i] = int32(v)
	}
	return out
}

func (s *PG) GetRequest(ctx context.Context, id string) (Request, error) {
	if _, err := uuid.Parse(id); err != nil {
		return Request{}, ErrNotFound
	}
	return scanRequest(s.pool.QueryRow(ctx, `SELECT `+requestCols+` FROM requests WHERE id = $1`, id))
}

func (s *PG) UpdateRequest(ctx context.Context, id string, fn func(*Request) error) (Request, error) {
	if _, err := uuid.Parse(id); err != nil {
		return Request{}, ErrNotFound
	}
	var out Request
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		r, err := scanRequest(tx.QueryRow(ctx, `SELECT `+requestCols+` FROM requests WHERE id = $1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		if err := fn(&r); err != nil {
			return err
		}
		if r.Stage.Done() && r.DoneAt == nil {
			now := time.Now()
			r.DoneAt = &now
		}
		var lastEdit *time.Time
		if !r.Thread.LastEditAt.IsZero() {
			lastEdit = &r.Thread.LastEditAt
		}
		err = tx.QueryRow(ctx, `UPDATE requests SET title=$2, year=$3, poster_url=$4, tmdb_id=$5, tvdb_id=$6, book_id=$7, seasons=$8,
			seerr_request_id=$9, arr_id=$10, shelfmark_task_id=$11, stage=$12, detail=$13, app=$14, progress=$15, eta=$16,
			thread_channel_id=$17, thread_id=$18, card_message_id=$19, render_hash=$20, last_edit_at=$21, notified=$22,
			done_at=$23, updated_at=now() WHERE id=$1 RETURNING updated_at`,
			id, r.Title, r.Year, r.PosterURL, r.TmdbID, r.TvdbID, r.BookID, seasons(r.Seasons),
			r.SeerrRequestID, r.ArrID, r.ShelfmarkTaskID, r.Stage, r.Detail, r.App, r.Progress, r.ETA,
			r.Thread.ChannelID, r.Thread.ThreadID, r.Thread.CardMessageID, r.Thread.RenderHash, lastEdit, r.Notified, r.DoneAt).Scan(&r.UpdatedAt)
		out = r
		return err
	})
	return out, err
}

func (s *PG) OpenRequests(ctx context.Context) ([]Request, error) {
	return s.collect(ctx, `SELECT `+requestCols+` FROM requests WHERE done_at IS NULL ORDER BY created_at`)
}

func (s *PG) UserRequests(ctx context.Context, id string, openOnly bool) ([]Request, error) {
	return s.collect(ctx, `SELECT `+requestCols+` FROM requests WHERE requester_id = $1 AND (NOT $2 OR done_at IS NULL)
		ORDER BY created_at DESC LIMIT 25`, id, openOnly)
}

func (s *PG) FindRequests(ctx context.Context, f RequestFilter) ([]Request, error) {
	q := `SELECT ` + requestCols + ` FROM requests WHERE ($1 = '' OR kind = $1) AND `
	switch {
	case f.SeerrRequestID != 0:
		return s.collect(ctx, q+`seerr_request_id = $2 ORDER BY created_at`, string(f.Kind), f.SeerrRequestID)
	case f.TmdbID != 0:
		return s.collect(ctx, q+`tmdb_id = $2 ORDER BY created_at`, string(f.Kind), f.TmdbID)
	case f.TvdbID != 0:
		return s.collect(ctx, q+`tvdb_id = $2 ORDER BY created_at`, string(f.Kind), f.TvdbID)
	case f.Title != "":
		return s.collect(ctx, q+`title ILIKE '%' || $2 || '%' ORDER BY created_at DESC LIMIT 10`, string(f.Kind), f.Title)
	}
	return nil, nil
}

func (s *PG) EnqueueJob(ctx context.Context, j Job) (int64, error) {
	if j.Payload == nil {
		j.Payload = json.RawMessage(`{}`)
	}
	if j.RunAfter.IsZero() {
		j.RunAfter = time.Now()
	}
	var id int64
	err := s.pool.QueryRow(ctx, `INSERT INTO jobs (kind, request_id, payload, run_after) VALUES ($1, $2, $3, $4) RETURNING id`,
		j.Kind, nullUUID(j.RequestID), j.Payload, j.RunAfter).Scan(&id)
	return id, err
}

func nullUUID(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (s *PG) ClaimJobs(ctx context.Context, n int, lease time.Duration) ([]Job, error) {
	rows, err := s.pool.Query(ctx, `UPDATE jobs SET leased_until = now() + $2::interval, attempts = attempts + 1
		WHERE id IN (SELECT id FROM jobs WHERE done_at IS NULL AND run_after <= now()
			AND (leased_until IS NULL OR leased_until < now()) ORDER BY id LIMIT $1 FOR UPDATE SKIP LOCKED)
		RETURNING id, kind, coalesce(request_id::text, ''), payload, attempts, run_after, last_error`,
		n, fmt.Sprintf("%d milliseconds", lease.Milliseconds()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		var j Job
		if err := rows.Scan(&j.ID, &j.Kind, &j.RequestID, &j.Payload, &j.Attempts, &j.RunAfter, &j.LastError); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *PG) FinishJob(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `UPDATE jobs SET done_at = now(), leased_until = NULL WHERE id = $1`, id)
	return err
}

func (s *PG) RescheduleJob(ctx context.Context, id int64, runAfter time.Time, payload json.RawMessage, lastError string) error {
	_, err := s.pool.Exec(ctx, `UPDATE jobs SET run_after = $2, payload = coalesce($3, payload), last_error = $4, leased_until = NULL
		WHERE id = $1`, id, runAfter, payload, lastError)
	return err
}

func (s *PG) HasPendingJob(ctx context.Context, kind, requestID string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM jobs WHERE done_at IS NULL AND kind = $1 AND request_id = $2)`,
		kind, nullUUID(requestID)).Scan(&ok)
	return ok, err
}

func (s *PG) PendingJob(ctx context.Context, kind, requestID string) (Job, error) {
	var j Job
	err := s.pool.QueryRow(ctx, `SELECT id, kind, coalesce(request_id::text, ''), payload, attempts, run_after, last_error FROM jobs
		WHERE done_at IS NULL AND kind = $1 AND request_id = $2 ORDER BY id LIMIT 1`, kind, nullUUID(requestID)).
		Scan(&j.ID, &j.Kind, &j.RequestID, &j.Payload, &j.Attempts, &j.RunAfter, &j.LastError)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	return j, err
}

func (s *PG) SavePendingAction(ctx context.Context, a PendingAction) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO pending_actions (token_hash, action, target, requested_by, confirm_by, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)`, a.TokenHash, a.Action, a.Target, a.RequestedBy, a.ConfirmBy, a.ExpiresAt)
	return err
}

func (s *PG) UsePendingAction(ctx context.Context, hash string, now time.Time) (PendingAction, error) {
	var a PendingAction
	err := s.pool.QueryRow(ctx, `UPDATE pending_actions SET used_at = $2
		WHERE token_hash = $1 AND used_at IS NULL AND expires_at > $2
		RETURNING token_hash, action, target, requested_by, confirm_by, expires_at`, hash, now).
		Scan(&a.TokenHash, &a.Action, &a.Target, &a.RequestedBy, &a.ConfirmBy, &a.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return PendingAction{}, ErrUsed
	}
	return a, err
}

func (s *PG) Conversation(ctx context.Context, discordID, channelID, provider string, idle time.Duration) (Conversation, error) {
	c := Conversation{DiscordID: discordID, ChannelID: channelID, Provider: provider}
	err := s.pool.QueryRow(ctx, `UPDATE conversations SET last_activity_at = now()
		WHERE id = (SELECT id FROM conversations WHERE discord_id = $1 AND channel_id = $2
			ORDER BY last_activity_at DESC LIMIT 1)
		AND provider = $3 AND last_activity_at > now() - $4::interval RETURNING id`,
		discordID, channelID, provider, fmt.Sprintf("%d seconds", int(idle.Seconds()))).Scan(&c.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = s.pool.QueryRow(ctx, `INSERT INTO conversations (discord_id, channel_id, provider) VALUES ($1, $2, $3) RETURNING id`,
			discordID, channelID, provider).Scan(&c.ID)
	}
	return c, err
}

func (s *PG) ThreadConversation(ctx context.Context, threadID, starterID, provider string) (Conversation, error) {
	c := Conversation{ChannelID: threadID, Provider: provider}
	err := s.pool.QueryRow(ctx, `UPDATE conversations SET last_activity_at = now()
		WHERE id = (SELECT id FROM conversations WHERE channel_id = $1 AND provider = $2
			ORDER BY last_activity_at DESC LIMIT 1) RETURNING id, discord_id`,
		threadID, provider).Scan(&c.ID, &c.DiscordID)
	if errors.Is(err, pgx.ErrNoRows) {
		c.DiscordID = starterID
		err = s.pool.QueryRow(ctx, `INSERT INTO conversations (discord_id, channel_id, provider) VALUES ($1, $2, $3) RETURNING id`,
			starterID, threadID, provider).Scan(&c.ID)
	}
	return c, err
}

func (s *PG) CreateChatThread(ctx context.Context, t ChatThread) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO chat_threads (thread_id, channel_id, starter_id) VALUES ($1, $2, $3)
		ON CONFLICT (thread_id) DO NOTHING`, t.ThreadID, t.ChannelID, t.StarterID)
	return err
}

func (s *PG) ChatThread(ctx context.Context, threadID string) (ChatThread, error) {
	t := ChatThread{ThreadID: threadID}
	err := s.pool.QueryRow(ctx, `SELECT channel_id, starter_id, created_at, closed_at FROM chat_threads WHERE thread_id = $1`,
		threadID).Scan(&t.ChannelID, &t.StarterID, &t.CreatedAt, &t.ClosedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ChatThread{}, ErrNotFound
	}
	return t, err
}

func (s *PG) SetChatThreadClosed(ctx context.Context, threadID string, closed bool) error {
	_, err := s.pool.Exec(ctx, `UPDATE chat_threads SET closed_at = CASE WHEN $2 THEN now() END WHERE thread_id = $1`, threadID, closed)
	return err
}

func (s *PG) AddThreadEvent(ctx context.Context, threadID, text string) error {
	_, err := s.pool.Exec(ctx, `UPDATE chat_threads SET pending_events = array_append(pending_events, $2) WHERE thread_id = $1`, threadID, text)
	return err
}

func (s *PG) TakeThreadEvents(ctx context.Context, threadID string) ([]string, error) {
	var events []string
	err := s.pool.QueryRow(ctx, `UPDATE chat_threads t SET pending_events = '{}'
		FROM (SELECT thread_id, pending_events FROM chat_threads WHERE thread_id = $1 FOR UPDATE) old
		WHERE t.thread_id = old.thread_id RETURNING old.pending_events`, threadID).Scan(&events)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return events, err
}

func (s *PG) ThreadRequests(ctx context.Context, threadID string) ([]Request, error) {
	return s.collect(ctx, `SELECT `+requestCols+` FROM requests WHERE thread_id = $1 ORDER BY created_at`, threadID)
}

func (s *PG) AppendMessages(ctx context.Context, id int64, msgs []llm.Message) error {
	batch := &pgx.Batch{}
	for _, m := range msgs {
		parts, err := json.Marshal(m.Parts)
		if err != nil {
			return err
		}
		var opaque []byte
		if len(m.Opaque) > 0 {
			if opaque, err = json.Marshal(m.Opaque); err != nil {
				return err
			}
		}
		batch.Queue(`INSERT INTO messages (conversation_id, role, parts, opaque) VALUES ($1, $2, $3, $4)`, id, m.Role, parts, opaque)
	}
	return s.pool.SendBatch(ctx, batch).Close()
}

func (s *PG) RecentMessages(ctx context.Context, id int64, n int) ([]llm.Message, error) {
	rows, err := s.pool.Query(ctx, `SELECT role, parts, opaque FROM (
		SELECT id, role, parts, opaque FROM messages WHERE conversation_id = $1 ORDER BY id DESC LIMIT $2) m ORDER BY id`, id, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []llm.Message
	for rows.Next() {
		var m llm.Message
		var parts, opaque []byte
		if err := rows.Scan(&m.Role, &parts, &opaque); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(parts, &m.Parts); err != nil {
			return nil, err
		}
		if opaque != nil {
			if err := json.Unmarshal(opaque, &m.Opaque); err != nil {
				return nil, err
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *PG) ForgetUser(ctx context.Context, discordID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM conversations WHERE discord_id = $1`, discordID)
	if err == nil {
		_, err = s.pool.Exec(ctx, `UPDATE tool_calls SET args = NULL WHERE discord_id = $1`, discordID)
	}
	return err
}

func (s *PG) RecordTurn(ctx context.Context, t Turn) error {
	var conv any
	if t.ConversationID != 0 {
		conv = t.ConversationID
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO agent_turns (conversation_id, discord_id, trace_id, provider, input_tokens, output_tokens,
		cache_read_tokens, cache_write_tokens, cost_micros, tool_calls, stop_reason, latency_ms)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		conv, t.DiscordID, t.TraceID, t.Provider, t.Usage.InputTokens, t.Usage.OutputTokens, t.Usage.CacheReadTokens,
		t.Usage.CacheWriteTokens, t.CostMicros, t.ToolCalls, t.Stop, t.Latency.Milliseconds())
	return err
}

func (s *PG) RecordToolCall(ctx context.Context, t ToolCall) error {
	var args any
	if len(t.Args) > 0 && json.Valid(t.Args) {
		args = t.Args
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO tool_calls (trace_id, discord_id, tool, frontend, args, outcome, error, duration_ms)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, t.TraceID, t.DiscordID, t.Tool, t.Frontend, args, t.Outcome, t.Error, t.Duration.Milliseconds())
	return err
}

func (s *PG) AddUsage(ctx context.Context, id string, day time.Time, u Usage) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO usage_daily (discord_id, day, turns, tokens_in, tokens_out, cost_micros, book_jobs)
		VALUES ($1, $2::date, $3, $4, $5, $6, $7)
		ON CONFLICT (discord_id, day) DO UPDATE SET turns = usage_daily.turns + $3, tokens_in = usage_daily.tokens_in + $4,
			tokens_out = usage_daily.tokens_out + $5, cost_micros = usage_daily.cost_micros + $6, book_jobs = usage_daily.book_jobs + $7`,
		id, day.UTC().Format(time.DateOnly), u.Turns, u.TokensIn, u.TokensOut, u.CostMicros, u.BookJobs)
	return err
}

func (s *PG) GetUsage(ctx context.Context, id string, day time.Time) (Usage, error) {
	var u Usage
	err := s.pool.QueryRow(ctx, `SELECT turns, tokens_in, tokens_out, cost_micros, book_jobs FROM usage_daily
		WHERE discord_id = $1 AND day = $2::date`, id, day.UTC().Format(time.DateOnly)).
		Scan(&u.Turns, &u.TokensIn, &u.TokensOut, &u.CostMicros, &u.BookJobs)
	if errors.Is(err, pgx.ErrNoRows) {
		return Usage{}, nil
	}
	return u, err
}

func (s *PG) TotalCost(ctx context.Context, day time.Time) (int64, error) {
	var total int64
	err := s.pool.QueryRow(ctx, `SELECT coalesce(sum(cost_micros), 0) FROM usage_daily WHERE day = $1::date`,
		day.UTC().Format(time.DateOnly)).Scan(&total)
	return total, err
}

func (s *PG) Audit(ctx context.Context, e AuditEntry) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO audit_log (actor, action, target, result) VALUES ($1, $2, $3, $4)`, e.Actor, e.Action, e.Target, e.Result)
	return err
}

func (s *PG) RecordWebhook(ctx context.Context, source, eventType string, payload []byte) (bool, error) {
	h := sha256.Sum256(append([]byte(source+"\x00"), payload...))
	tag, err := s.pool.Exec(ctx, `INSERT INTO webhook_events (source, event_type, payload_hash, payload) VALUES ($1, $2, $3, $4)
		ON CONFLICT (payload_hash) DO NOTHING`, source, eventType, h[:], payload)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 0, nil
}

func (s *PG) Purge(ctx context.Context, now time.Time) error {
	for _, q := range []string{
		`DELETE FROM messages WHERE created_at < $1::timestamptz - interval '30 days'`,
		`DELETE FROM conversations c WHERE last_activity_at < $1::timestamptz - interval '30 days'
			AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.conversation_id = c.id)`,
		`UPDATE tool_calls SET args = NULL WHERE args IS NOT NULL AND created_at < $1::timestamptz - interval '30 days'`,
		`DELETE FROM webhook_events WHERE received_at < $1::timestamptz - interval '7 days'`,
		`DELETE FROM pending_actions WHERE expires_at < $1::timestamptz - interval '1 day'`,
		`DELETE FROM jobs WHERE done_at < $1::timestamptz - interval '30 days'`,
	} {
		if _, err := s.pool.Exec(ctx, q, now); err != nil {
			return err
		}
	}
	return nil
}

var _ Store = (*PG)(nil)
