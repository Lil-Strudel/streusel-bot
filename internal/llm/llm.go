// Package llm is the provider-neutral model interface. The agent loop only sees these types;
// provider extras such as prompt caching, effort or thinking blocks live inside the adapters
// and are never required.
package llm

import (
	"context"
	"encoding/json"
)

type Role string

const (
	User      Role = "user"
	Assistant Role = "assistant"
)

type ToolCall struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type ToolResult struct {
	CallID  string `json:"call_id"`
	Content string `json:"content"`
	IsError bool   `json:"is_error,omitempty"`
}

// Part is one piece of a message; exactly one field is set.
type Part struct {
	Text   string      `json:"text,omitempty"`
	Call   *ToolCall   `json:"call,omitempty"`
	Result *ToolResult `json:"result,omitempty"`
}

// Message is one turn. Opaque holds a provider's own encoding of an assistant turn, keyed by
// "provider:model", so the adapter can replay it unchanged (Anthropic needs its thinking
// blocks back verbatim). Other providers ignore keys that are not theirs.
type Message struct {
	Role   Role                       `json:"role"`
	Parts  []Part                     `json:"parts"`
	Opaque map[string]json.RawMessage `json:"opaque,omitempty"`
}

func (m Message) Text() string {
	var s string
	for _, p := range m.Parts {
		s += p.Text
	}
	return s
}

func (m Message) Calls() []ToolCall {
	var out []ToolCall
	for _, p := range m.Parts {
		if p.Call != nil {
			out = append(out, *p.Call)
		}
	}
	return out
}

func UserText(s string) Message { return Message{Role: User, Parts: []Part{{Text: s}}} }

type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
}

// Hints are optional; a provider may ignore any of them.
type Hints struct {
	CacheStablePrefix bool
	Effort            string
}

type Request struct {
	System    string
	Messages  []Message
	Tools     []ToolDef
	MaxTokens int
	Hints     Hints
}

type StopReason string

const (
	StopEnd       StopReason = "end"
	StopToolCalls StopReason = "tool_calls"
	StopMaxTokens StopReason = "max_tokens"
	StopRefused   StopReason = "refused"
	StopOther     StopReason = "other"
)

type Usage struct {
	InputTokens      int `json:"input_tokens"`
	OutputTokens     int `json:"output_tokens"`
	CacheReadTokens  int `json:"cache_read_tokens"`
	CacheWriteTokens int `json:"cache_write_tokens"`
}

func (u *Usage) Add(o Usage) {
	u.InputTokens += o.InputTokens
	u.OutputTokens += o.OutputTokens
	u.CacheReadTokens += o.CacheReadTokens
	u.CacheWriteTokens += o.CacheWriteTokens
}

type Response struct {
	Message Message
	Stop    StopReason
	Usage   Usage
}

type Provider interface {
	// Name is "provider:model", the key for Message.Opaque and for usage accounting.
	Name() string
	Complete(ctx context.Context, req Request) (Response, error)
}

// Price is per million tokens. A local model is free and limited by tokens alone.
type Price struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read"`
	CacheWrite float64 `json:"cache_write"`
}

// CostMicros is the cost of u in millionths of a dollar.
func (p Price) CostMicros(u Usage) int64 {
	return int64(float64(u.InputTokens)*p.Input + float64(u.OutputTokens)*p.Output +
		float64(u.CacheReadTokens)*p.CacheRead + float64(u.CacheWriteTokens)*p.CacheWrite)
}
