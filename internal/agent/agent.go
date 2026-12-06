// Package agent is the free-text front end: it lets a model read a message, call the same
// tools slash commands use, and explain the results. The model decides nothing about
// permissions or cleanup; the tool layer enforces both.
package agent

import (
	"context"

	"errors"
	"fmt"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"log/slog"
	"strings"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/authz"
	"github.com/Lil-Strudel/streusel-bot/internal/budget"
	"github.com/Lil-Strudel/streusel-bot/internal/llm"
	"github.com/Lil-Strudel/streusel-bot/internal/store"
	"github.com/Lil-Strudel/streusel-bot/internal/telemetry"
	"github.com/Lil-Strudel/streusel-bot/internal/tools"
)

type Agent struct {
	Provider llm.Provider
	Price    llm.Price
	Registry *tools.Registry
	Store    store.Store
	Budget   *budget.Budget
	Log      *slog.Logger
	Now      func() time.Time

	// MaxSteps caps the tool calls of one turn.
	MaxSteps int
	// MaxTokens caps one model answer.
	MaxTokens int
	// History is how many earlier messages the model sees.
	History int
	// Idle starts a new conversation after this long without a message.
	Idle time.Duration
	// Timeout caps a whole turn.
	Timeout time.Duration
	Effort  string
}

type Input struct {
	Caller    authz.Caller
	ChannelID string
	Text      string
	TraceID   string
}

type Output struct {
	Text  string
	Views []any
	Stop  string
	Usage llm.Usage
}

func (a *Agent) now() time.Time {
	if a.Now == nil {
		return time.Now()
	}
	return a.Now()
}

func orDefault[T comparable](v, d T) T {
	var zero T
	if v == zero {
		return d
	}
	return v
}

const maxRepairs = 2

// NoReply is what the model says to stay quiet in a thread. A real word keeps the saved
// assistant turn non-empty, which providers require when the history is replayed.
const NoReply = "[no reply]"


// Turn answers one message.
func (a *Agent) Turn(ctx context.Context, in Input) (Output, error) {
	start := a.now()
	ctx, cancel := context.WithTimeout(ctx, orDefault(a.Timeout, 5*time.Minute))
	defer cancel()
	ctx, span := telemetry.Tracer.Start(ctx, "agent.turn", trace.WithAttributes(
		attribute.String("gen_ai.system", a.Provider.Name()), attribute.String("streusel.tier", in.Caller.Tier.String())))
	defer span.End()
	if in.TraceID == "" {
		in.TraceID = telemetry.TraceID(ctx)
	}

	conv, err := a.conversation(ctx, in)
	if err != nil {
		return Output{}, err
	}
	var events []string
	if in.Caller.ThreadID != "" {
		if events, err = a.Store.TakeThreadEvents(ctx, in.Caller.ThreadID); err != nil {
			return Output{}, err
		}
	}
	// A turn that ends before anything is saved puts the events back for the next one.
	saved := false
	defer func() {
		if !saved {
			for _, e := range events {
				a.Store.AddThreadEvent(context.WithoutCancel(ctx), in.Caller.ThreadID, e)
			}
		}
	}()
	history, err := a.Store.RecentMessages(ctx, conv.ID, orDefault(a.History, 80))
	if err != nil {
		return Output{}, err
	}
	history = trimToTurnStart(history)

	turn := []llm.Message{llm.UserText(a.preamble(in.Caller) + eventLines(events) + in.Text)}
	defs := a.Registry.Defs(in.Caller.Tier)
	out := Output{}
	toolCalls, repairs := 0, 0
	var cost int64

	finish := func(stop, text string) (Output, error) {
		out.Stop, out.Text = stop, strings.TrimSpace(text)
		if out.Text == NoReply {
			out.Text = ""
		}
		out.Views = dropSuperseded(out.Views)
		saved = true
		telemetry.AgentTurns.WithLabelValues(a.Provider.Name(), stop).Inc()
		span.SetAttributes(attribute.String("streusel.stop", stop), attribute.Int("streusel.tool_calls", toolCalls))
		bg := context.WithoutCancel(ctx)
		if err := a.Store.AppendMessages(bg, conv.ID, turn); err != nil {
			a.Log.Error("save conversation", "err", err)
		}
		a.Store.RecordTurn(bg, store.Turn{ConversationID: conv.ID, DiscordID: in.Caller.DiscordID, TraceID: in.TraceID,
			Provider: a.Provider.Name(), Usage: out.Usage, CostMicros: cost, ToolCalls: toolCalls, Stop: stop, Latency: a.now().Sub(start)})
		a.Budget.Charge(bg, in.Caller, store.Usage{Turns: 1})
		return out, nil
	}

	for step := 0; ; step++ {
		if err := a.Budget.CheckModel(ctx, in.Caller, step == 0); err != nil {
			var ex *budget.ExhaustedError
			if errors.As(err, &ex) {
				telemetry.BudgetExhausted.WithLabelValues(in.Caller.Tier.String()).Inc()
				if step == 0 {
					return Output{Text: fmt.Sprintf("Sorry, %s (｡•́︿•̀｡) Slash commands like /request and /status still work!", ex.Error()), Stop: "budget"}, nil
				}
				return finish("budget", "Ah, I ran out of chat budget for today partway through (｡•́︿•̀｡) Slash commands still work!")
			}
			return Output{}, err
		}
		callStart := time.Now()
		llmCtx, llmSpan := telemetry.Tracer.Start(ctx, "llm.call")
		resp, err := a.Provider.Complete(llmCtx, llm.Request{
			System:    SystemPrompt,
			Messages:  append(append([]llm.Message{}, history...), turn...),
			Tools:     defs,
			MaxTokens: orDefault(a.MaxTokens, 4096),
			Hints:     llm.Hints{CacheStablePrefix: true, Effort: a.Effort},
		})
		telemetry.LLMDuration.WithLabelValues(a.Provider.Name()).Observe(time.Since(callStart).Seconds())
		llmSpan.SetAttributes(attribute.Int("gen_ai.usage.input_tokens", resp.Usage.InputTokens),
			attribute.Int("gen_ai.usage.output_tokens", resp.Usage.OutputTokens), attribute.String("gen_ai.response.finish_reason", string(resp.Stop)))
		if err != nil {
			llmSpan.RecordError(err)
		}
		llmSpan.End()
		if err != nil {
			if step == 0 {
				return Output{}, fmt.Errorf("model: %w", err)
			}
			return finish("error", "Eep, I lost my connection to the model partway through! Check the thread or try /status.")
		}
		out.Usage.Add(resp.Usage)
		c := a.Price.CostMicros(resp.Usage)
		p := a.Provider.Name()
		telemetry.LLMTokens.WithLabelValues(p, "input").Add(float64(resp.Usage.InputTokens))
		telemetry.LLMTokens.WithLabelValues(p, "output").Add(float64(resp.Usage.OutputTokens))
		telemetry.LLMTokens.WithLabelValues(p, "cache_read").Add(float64(resp.Usage.CacheReadTokens))
		telemetry.LLMTokens.WithLabelValues(p, "cache_write").Add(float64(resp.Usage.CacheWriteTokens))
		telemetry.LLMCost.WithLabelValues(p).Add(float64(c))
		cost += c
		a.Budget.Charge(ctx, in.Caller, store.Usage{TokensIn: resp.Usage.InputTokens + resp.Usage.CacheReadTokens + resp.Usage.CacheWriteTokens,
			TokensOut: resp.Usage.OutputTokens, CostMicros: c})
		turn = append(turn, resp.Message)

		switch resp.Stop {
		case llm.StopRefused:
			return finish("refused", "Sorry, I can't help with that one.")
		case llm.StopMaxTokens:
			return finish("max_tokens", resp.Message.Text()+"\n(cut short)")
		case llm.StopToolCalls:
		default:
			return finish("end", resp.Message.Text())
		}

		calls := resp.Message.Calls()
		if len(calls) == 0 {
			return finish("end", resp.Message.Text())
		}
		results := llm.Message{Role: llm.User}
		for _, call := range calls {
			toolCalls++
			content, isErr := "", false
			if toolCalls > orDefault(a.MaxSteps, 20) {
				content, isErr = "Tool call limit reached for this message; answer with what you have.", true
			} else {
				res, err := a.Registry.Run(ctx, call.Name, tools.Call{Caller: in.Caller, Args: call.Args, Frontend: tools.FromAgent, TraceID: in.TraceID})
				var ve *tools.ValidationError
				switch {
				case err == nil:
					content = res.Text
					if res.View != nil {
						out.Views = append(out.Views, res.View)
					}
				case errors.As(err, &ve):
					repairs++
					content, isErr = ve.Error(), true
				default:
					content, isErr = tools.Explain(err), true
					if !errors.Is(err, authz.ErrDenied) && !isUserError(err) {
						a.Log.Error("tool failed", "tool", call.Name, "err", err, "trace_id", in.TraceID)
					}
				}
			}
			results.Parts = append(results.Parts, llm.Part{Result: &llm.ToolResult{CallID: call.ID, Content: content, IsError: isErr}})
		}
		turn = append(turn, results)
		if repairs > maxRepairs {
			return finish("invalid_tool_calls", "Hmm, I couldn't work out how to do that. Try /request or /status instead~")
		}
		if toolCalls > orDefault(a.MaxSteps, 20)+1 {
			return finish("step_limit", "Uwah, that took more steps than I'm allowed! Try /request or /status instead~")
		}
	}
}

// conversation is the thread's shared conversation in a chat thread, and otherwise the
// caller's own conversation in the channel.
func (a *Agent) conversation(ctx context.Context, in Input) (store.Conversation, error) {
	if in.Caller.ThreadID != "" {
		return a.Store.ThreadConversation(ctx, in.Caller.ThreadID, in.Caller.DiscordID, a.Provider.Name())
	}
	return a.Store.Conversation(ctx, in.Caller.DiscordID, in.ChannelID, a.Provider.Name(), orDefault(a.Idle, 30*time.Minute))
}

func eventLines(events []string) string {
	var b strings.Builder
	for _, e := range events {
		b.WriteString("[since your last reply: " + strings.NewReplacer("\n", " ").Replace(e) + "]\n")
	}
	return b.String()
}

// dropSuperseded removes pick-one cards once the same turn has started requests: the model
// already picked, so the cards would only invite a second, duplicate request.
func dropSuperseded(views []any) []any {
	started := false
	for _, v := range views {
		if _, ok := v.(tools.Started); ok {
			started = true
		}
	}
	if !started {
		return views
	}
	var out []any
	for _, v := range views {
		switch v.(type) {
		case tools.Choice, tools.Series:
			continue
		}
		out = append(out, v)
	}
	return out
}

func isUserError(err error) bool {
	var ue *tools.UserError
	return errors.As(err, &ue)
}

// preamble tells the model who is speaking. It goes in the user message, not the system
// prompt, so the cached prompt prefix is the same for everyone.
func (a *Agent) preamble(c authz.Caller) string {
	linked := "linked"
	if c.SeerrUserID == 0 {
		linked = "not linked"
	}
	return fmt.Sprintf("[context: speaking with %s, tier %s, Seerr account %s, today is %s]\n",
		strings.NewReplacer("[", "", "]", "", "\n", " ").Replace(c.Name), c.Tier, linked, a.now().Format("Monday 2 January 2006"))
}

// trimToTurnStart drops leading messages until the history starts at a person's message, so
// a window never begins inside a tool exchange.
func trimToTurnStart(msgs []llm.Message) []llm.Message {
	for i, m := range msgs {
		if m.Role == llm.User && m.Text() != "" && !hasResults(m) {
			return msgs[i:]
		}
	}
	return nil
}

func hasResults(m llm.Message) bool {
	for _, p := range m.Parts {
		if p.Result != nil {
			return true
		}
	}
	return false
}
