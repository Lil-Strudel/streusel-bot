// Package fake is a scripted llm.Provider for deterministic tests of the agent loop and for
// running the bot without a model.
package fake

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/Lil-Strudel/streusel-bot/internal/llm"
)

// Step answers one request. It sees the request so a test can assert on it.
type Step func(req llm.Request) (llm.Response, error)

type Provider struct {
	mu       sync.Mutex
	steps    []Step
	Requests []llm.Request
}

func New(steps ...Step) *Provider { return &Provider{steps: steps} }

func (p *Provider) Name() string { return "fake:scripted" }

func (p *Provider) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Requests = append(p.Requests, req)
	if len(p.steps) == 0 {
		return llm.Response{}, fmt.Errorf("fake provider: no step left for request %d", len(p.Requests))
	}
	step := p.steps[0]
	p.steps = p.steps[1:]
	return step(req)
}

// Remaining is the number of steps not yet used.
func (p *Provider) Remaining() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.steps)
}

// Say ends the turn with text.
func Say(text string) Step {
	return func(llm.Request) (llm.Response, error) {
		return llm.Response{
			Message: llm.Message{Role: llm.Assistant, Parts: []llm.Part{{Text: text}}},
			Stop:    llm.StopEnd,
			Usage:   llm.Usage{InputTokens: 100, OutputTokens: 20},
		}, nil
	}
}

// Call asks for one tool call.
func Call(id, name string, args any) Step {
	return Calls(Invocation{ID: id, Name: name, Args: args})
}

type Invocation struct {
	ID   string
	Name string
	Args any
}

// Calls asks for several tool calls in one turn.
func Calls(calls ...Invocation) Step {
	return func(llm.Request) (llm.Response, error) {
		msg := llm.Message{Role: llm.Assistant}
		for _, c := range calls {
			raw, ok := c.Args.(json.RawMessage)
			if !ok {
				raw, _ = json.Marshal(c.Args)
			}
			msg.Parts = append(msg.Parts, llm.Part{Call: &llm.ToolCall{ID: c.ID, Name: c.Name, Args: raw}})
		}
		return llm.Response{Message: msg, Stop: llm.StopToolCalls, Usage: llm.Usage{InputTokens: 100, OutputTokens: 30}}, nil
	}
}

// Refuse stops the turn the way a provider's safety refusal does.
func Refuse() Step {
	return func(llm.Request) (llm.Response, error) {
		return llm.Response{Message: llm.Message{Role: llm.Assistant}, Stop: llm.StopRefused}, nil
	}
}

// Fail returns an error, as a provider outage would.
func Fail(err error) Step {
	return func(llm.Request) (llm.Response, error) { return llm.Response{}, err }
}
