// Package openaicompat talks to any server that implements the OpenAI chat completions API
// with tool calling: vLLM (--enable-auto-tool-choice), llama.cpp server (--jinja), Ollama.
// It uses plain net/http so each server's small deviations can be tolerated here.
package openaicompat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/llm"
)

type Config struct {
	BaseURL string
	APIKey  string
	Model   string
	// TextToolCalls also accepts tool calls a model writes into its text as JSON, for
	// models or servers without native tool-call parsing.
	TextToolCalls bool
	HTTP          *http.Client
}

type Provider struct{ cfg Config }

func New(cfg Config) *Provider {
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{Timeout: 3 * time.Minute}
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	return &Provider{cfg: cfg}
}

func (p *Provider) Name() string { return "openai:" + p.cfg.Model }

type function struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Arguments   json.RawMessage `json:"arguments,omitempty"`
}

type toolCall struct {
	ID       string   `json:"id,omitempty"`
	Type     string   `json:"type"`
	Function function `json:"function"`
}

type message struct {
	Role       string     `json:"role"`
	Content    *string    `json:"content"`
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type tool struct {
	Type     string   `json:"type"`
	Function function `json:"function"`
}

type request struct {
	Model      string    `json:"model"`
	Messages   []message `json:"messages"`
	Tools      []tool    `json:"tools,omitempty"`
	ToolChoice string    `json:"tool_choice,omitempty"`
	MaxTokens  int       `json:"max_tokens,omitempty"`
}

type response struct {
	Choices []struct {
		Message      message `json:"message"`
		FinishReason string  `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens        int `json:"prompt_tokens"`
		CompletionTokens    int `json:"completion_tokens"`
		PromptTokensDetails struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func ptr(s string) *string { return &s }

func toWire(req llm.Request) []message {
	var out []message
	if req.System != "" {
		out = append(out, message{Role: "system", Content: ptr(req.System)})
	}
	for _, m := range req.Messages {
		switch m.Role {
		case llm.Assistant:
			msg := message{Role: "assistant"}
			if t := m.Text(); t != "" {
				msg.Content = ptr(t)
			}
			for _, c := range m.Calls() {
				args, _ := json.Marshal(string(c.Args))
				msg.ToolCalls = append(msg.ToolCalls, toolCall{ID: c.ID, Type: "function", Function: function{Name: c.Name, Arguments: args}})
			}
			if msg.Content == nil && len(msg.ToolCalls) == 0 {
				msg.Content = ptr("")
			}
			out = append(out, msg)
		default:
			var text []string
			for _, p := range m.Parts {
				if p.Result != nil {
					content := p.Result.Content
					if p.Result.IsError {
						content = "ERROR: " + content
					}
					out = append(out, message{Role: "tool", ToolCallID: p.Result.CallID, Content: ptr(content)})
				} else if p.Text != "" {
					text = append(text, p.Text)
				}
			}
			if len(text) > 0 {
				out = append(out, message{Role: "user", Content: ptr(strings.Join(text, "\n"))})
			}
		}
	}
	return out
}

func (p *Provider) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	body := request{Model: p.cfg.Model, Messages: toWire(req), MaxTokens: req.MaxTokens}
	for _, t := range req.Tools {
		body.Tools = append(body.Tools, tool{Type: "function", Function: function{Name: t.Name, Description: t.Description, Parameters: t.Schema}})
	}
	if len(body.Tools) > 0 {
		body.ToolChoice = "auto"
	}
	buf, err := json.Marshal(body)
	if err != nil {
		return llm.Response{}, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.BaseURL+"/chat/completions", bytes.NewReader(buf))
	if err != nil {
		return llm.Response{}, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	if p.cfg.APIKey != "" {
		hreq.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
	}
	hresp, err := p.cfg.HTTP.Do(hreq)
	if err != nil {
		return llm.Response{}, err
	}
	defer hresp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(hresp.Body, 8<<20))
	if err != nil {
		return llm.Response{}, err
	}
	var resp response
	if err := json.Unmarshal(raw, &resp); err != nil {
		return llm.Response{}, fmt.Errorf("openai-compatible: HTTP %d: %.300s", hresp.StatusCode, raw)
	}
	if resp.Error != nil {
		return llm.Response{}, fmt.Errorf("openai-compatible: %s", resp.Error.Message)
	}
	if hresp.StatusCode != http.StatusOK || len(resp.Choices) == 0 {
		return llm.Response{}, fmt.Errorf("openai-compatible: HTTP %d: %.300s", hresp.StatusCode, raw)
	}
	return p.fromWire(resp), nil
}

func (p *Provider) fromWire(resp response) llm.Response {
	choice := resp.Choices[0]
	out := llm.Response{
		Message: llm.Message{Role: llm.Assistant},
		Usage: llm.Usage{
			InputTokens:     resp.Usage.PromptTokens - resp.Usage.PromptTokensDetails.CachedTokens,
			OutputTokens:    resp.Usage.CompletionTokens,
			CacheReadTokens: resp.Usage.PromptTokensDetails.CachedTokens,
		},
	}
	text := ""
	if choice.Message.Content != nil {
		text = *choice.Message.Content
	}
	calls := choice.Message.ToolCalls
	if len(calls) == 0 && p.cfg.TextToolCalls {
		text, calls = extractTextCalls(text)
	}
	if strings.TrimSpace(text) != "" {
		out.Message.Parts = append(out.Message.Parts, llm.Part{Text: text})
	}
	for i, c := range calls {
		id := c.ID
		if id == "" {
			id = fmt.Sprintf("call_%d", i)
		}
		out.Message.Parts = append(out.Message.Parts, llm.Part{Call: &llm.ToolCall{ID: id, Name: c.Function.Name, Args: arguments(c.Function.Arguments)}})
	}
	switch {
	case len(calls) > 0:
		out.Stop = llm.StopToolCalls
	case choice.FinishReason == "length":
		out.Stop = llm.StopMaxTokens
	case choice.FinishReason == "content_filter":
		out.Stop = llm.StopRefused
	case choice.FinishReason == "stop" || choice.FinishReason == "":
		out.Stop = llm.StopEnd
	default:
		out.Stop = llm.StopOther
	}
	return out
}

// arguments accepts the spec's JSON-encoded string and the bare object some servers send.
func arguments(raw json.RawMessage) json.RawMessage {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if s == "" {
			return json.RawMessage(`{}`)
		}
		return json.RawMessage(s)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return json.RawMessage(`{}`)
	}
	return raw
}

var toolCallTag = regexp.MustCompile(`(?s)<tool_call>\s*(\{.*?\})\s*</tool_call>`)

// extractTextCalls finds Hermes-style <tool_call>{"name":…,"arguments":…}</tool_call> blocks,
// or a reply that is nothing but one such JSON object.
func extractTextCalls(text string) (string, []toolCall) {
	var bodies []string
	rest := toolCallTag.ReplaceAllStringFunc(text, func(m string) string {
		bodies = append(bodies, toolCallTag.FindStringSubmatch(m)[1])
		return ""
	})
	if len(bodies) == 0 {
		t := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(text), "```json"), "```"))
		if strings.HasPrefix(t, "{") && strings.HasSuffix(t, "}") {
			bodies, rest = []string{t}, ""
		}
	}
	var calls []toolCall
	for _, b := range bodies {
		var v struct {
			Name       string          `json:"name"`
			Arguments  json.RawMessage `json:"arguments"`
			Parameters json.RawMessage `json:"parameters"`
		}
		if json.Unmarshal([]byte(b), &v) != nil || v.Name == "" {
			return text, nil
		}
		args := v.Arguments
		if args == nil {
			args = v.Parameters
		}
		calls = append(calls, toolCall{Type: "function", Function: function{Name: v.Name, Arguments: args}})
	}
	return strings.TrimSpace(rest), calls
}
