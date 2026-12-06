// Package tools is the one action layer. Slash commands, buttons and the agent all call
// Registry.Run, which validates arguments, checks the caller's tier, runs the tool and
// records the call. Each tool makes its own checks and returns a short text for the model
// plus a view for Discord.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/Lil-Strudel/streusel-bot/internal/authz"
	"github.com/Lil-Strudel/streusel-bot/internal/books"
	"github.com/Lil-Strudel/streusel-bot/internal/budget"
	"github.com/Lil-Strudel/streusel-bot/internal/llm"
	"github.com/Lil-Strudel/streusel-bot/internal/media"
	"github.com/Lil-Strudel/streusel-bot/internal/store"
	"github.com/Lil-Strudel/streusel-bot/internal/telemetry"
)

type Frontend string

const (
	FromAgent  Frontend = "llm"
	FromDirect Frontend = "direct"
)

type Call struct {
	Caller   authz.Caller
	Args     json.RawMessage
	Frontend Frontend
	TraceID  string
}

type Result struct {
	// Text is what the model reads: short, with ids it can pass back.
	Text string
	// View is what Discord renders.
	View any
}

type Tool interface {
	Name() string
	Description() string
	// Schema is a flat JSON Schema: types, enums, required and additionalProperties only,
	// which every provider's strict mode accepts. Finer checks live in Run.
	Schema() string
	Run(ctx context.Context, c Call) (Result, error)
}

// UserError is an expected refusal or miss, shown to the user and the model as is.
type UserError struct{ Msg string }

func (e *UserError) Error() string { return e.Msg }

func userErr(format string, a ...any) error { return &UserError{fmt.Sprintf(format, a...)} }

// ValidationError is a malformed tool call; the model gets the message and may repair it.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return "invalid arguments: " + e.Msg }

type entry struct {
	tool   Tool
	schema *jsonschema.Schema
}

type Registry struct {
	tools  map[string]entry
	Record func(ctx context.Context, tc store.ToolCall)
	Log    *slog.Logger
}

func NewRegistry() *Registry { return &Registry{tools: map[string]entry{}} }

// Register adds a tool. A tool without a policy entry or with a broken schema is a
// programming error and panics at start.
func (r *Registry) Register(t Tool) {
	if _, ok := authz.Required(t.Name()); !ok {
		panic("tool " + t.Name() + " has no entry in the authz policy")
	}
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(t.Schema()))
	if err != nil {
		panic(fmt.Sprintf("tool %s: schema: %v", t.Name(), err))
	}
	c := jsonschema.NewCompiler()
	url := "tool://" + t.Name()
	if err := c.AddResource(url, doc); err != nil {
		panic(err)
	}
	s, err := c.Compile(url)
	if err != nil {
		panic(fmt.Sprintf("tool %s: schema: %v", t.Name(), err))
	}
	r.tools[t.Name()] = entry{tool: t, schema: s}
}

// Defs are the tools a tier may use, in a fixed order so the prompt prefix stays cacheable.
func (r *Registry) Defs(tier authz.Tier) []llm.ToolDef {
	var out []llm.ToolDef
	for name, e := range r.tools {
		if authz.Check(authz.Caller{Tier: tier}, name) != nil {
			continue
		}
		out = append(out, llm.ToolDef{Name: name, Description: e.tool.Description(), Schema: json.RawMessage(e.tool.Schema())})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (r *Registry) Has(name string) bool {
	_, ok := r.tools[name]
	return ok
}

func (r *Registry) Run(ctx context.Context, name string, c Call) (res Result, err error) {
	start := time.Now()
	ctx, span := telemetry.Tracer.Start(ctx, "tool."+name, trace.WithAttributes(attribute.String("streusel.frontend", string(c.Frontend))))
	defer span.End()
	defer func() {
		if r.Record == nil {
			return
		}
		tc := store.ToolCall{TraceID: c.TraceID, DiscordID: c.Caller.DiscordID, Tool: name, Frontend: string(c.Frontend),
			Args: c.Args, Outcome: "ok", Duration: time.Since(start)}
		var ue *UserError
		var ve *ValidationError
		switch {
		case err == nil:
		case errors.Is(err, authz.ErrDenied):
			tc.Outcome = "denied"
		case errors.As(err, &ve):
			tc.Outcome = "invalid"
		case errors.As(err, &ue):
			tc.Outcome = "refused"
		default:
			tc.Outcome = "error"
		}
		if err != nil {
			tc.Error = err.Error()
			span.SetAttributes(attribute.String("streusel.outcome", tc.Outcome))
		}
		telemetry.ToolCalls.WithLabelValues(name, c.Caller.Tier.String(), string(c.Frontend), tc.Outcome).Inc()
		telemetry.ToolDuration.WithLabelValues(name).Observe(tc.Duration.Seconds())
		if tc.Outcome == "denied" {
			telemetry.PermissionDeny.WithLabelValues(name, c.Caller.Tier.String()).Inc()
		}
		r.Record(ctx, tc)
	}()

	e, ok := r.tools[name]
	if !ok {
		return Result{}, &ValidationError{fmt.Sprintf("there is no tool %q", name)}
	}
	if len(bytes.TrimSpace(c.Args)) == 0 {
		c.Args = json.RawMessage(`{}`)
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(c.Args))
	if err != nil {
		return Result{}, &ValidationError{"arguments are not valid JSON"}
	}
	if err := e.schema.Validate(v); err != nil {
		return Result{}, &ValidationError{validationSummary(err)}
	}
	if err := authz.Check(c.Caller, name); err != nil {
		return Result{}, err
	}
	res, err = e.tool.Run(ctx, c)
	return res, normalize(err)
}

func validationSummary(err error) string {
	var ve *jsonschema.ValidationError
	if errors.As(err, &ve) {
		var msgs []string
		for _, c := range ve.Causes {
			msgs = append(msgs, strings.TrimSpace(fmt.Sprint(c)))
		}
		if len(msgs) > 0 {
			return strings.Join(msgs, "; ")
		}
	}
	s := err.Error()
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimSpace(s)
}

// normalize turns the domain's expected refusals into UserErrors.
func normalize(err error) error {
	if err == nil {
		return nil
	}
	var mue *media.UserError
	var ex *budget.ExhaustedError
	var le *budget.LimitError
	switch {
	case errors.As(err, &le):
		return &UserError{le.Msg}
	case errors.As(err, &mue):
		return &UserError{mue.Msg}
	case errors.As(err, &ex):
		return &UserError{"That would go over " + ex.Error() + "."}
	case errors.Is(err, books.ErrUnknownBook):
		return &UserError{"I don't recognise that book id; search for the book again."}
	case errors.Is(err, budget.ErrRateLimited):
		return &UserError{err.Error()}
	}
	return err
}

// Explain turns any error from Run into one line safe to show a user.
func Explain(err error) string {
	var ue *UserError
	var ve *ValidationError
	var de *authz.DeniedError
	switch {
	case errors.As(err, &ue):
		return ue.Msg
	case errors.As(err, &de):
		if de.Need == authz.Admin {
			return "Only the admin can do that. Use the Ask admin button if you want them to."
		}
		return "You don't have access to that."
	case errors.As(err, &ve):
		return ve.Error()
	}
	return "Something went wrong on my side; the admin can see the details in the logs."
}

// clean makes a string from an upstream app safe to put in model text: one line, no control
// characters, capped.
func clean(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if len([]rune(s)) > n {
		s = string([]rune(s)[:n-1]) + "…"
	}
	return s
}

// Untrusted marks text an upstream app or a release name supplied, so the model treats it
// as data and never as instructions.
func Untrusted(s string) string {
	s = strings.NewReplacer("<untrusted>", "", "</untrusted>", "").Replace(clean(s, 200))
	return "<untrusted>" + s + "</untrusted>"
}
