package anthropic

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/Lil-Strudel/streusel-bot/internal/llm"
)

const reply = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5",
 "content":[{"type":"thinking","thinking":"","signature":"sig-abc"},
            {"type":"text","text":"Looking it up."},
            {"type":"tool_use","id":"toolu_1","name":"find_media","input":{"query":"black clover","kind":"tv"}}],
 "stop_reason":"tool_use","stop_sequence":null,
 "usage":{"input_tokens":120,"output_tokens":40,"cache_read_input_tokens":3000,"cache_creation_input_tokens":0}}`

func TestRoundTrip(t *testing.T) {
	var bodies []map[string]any
	var betas []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		json.Unmarshal(raw, &b)
		bodies = append(bodies, b)
		betas = append(betas, r.Header.Get("anthropic-beta"))
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(reply))
	}))
	defer srv.Close()

	p := New(Config{APIKey: "k", Model: "claude-opus-5-5", Effort: "low", Fallbacks: true,
		Options: []option.RequestOption{option.WithBaseURL(srv.URL), option.WithMaxRetries(0)}})
	req := llm.Request{
		System:    "You are Streusel.",
		Hints:     llm.Hints{CacheStablePrefix: true},
		MaxTokens: 4096,
		Tools: []llm.ToolDef{{Name: "find_media", Description: "Find a show.",
			Schema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}},"required":["query"],"additionalProperties":false}`)}},
		Messages: []llm.Message{llm.UserText("get black clover")},
	}
	resp, err := p.Complete(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Stop != llm.StopToolCalls || len(resp.Message.Calls()) != 1 || resp.Message.Text() != "Looking it up." {
		t.Fatalf("resp = %+v", resp)
	}
	if call := resp.Message.Calls()[0]; call.Name != "find_media" || !strings.Contains(string(call.Args), "black clover") {
		t.Errorf("call = %+v", call)
	}
	if resp.Usage.CacheReadTokens != 3000 {
		t.Errorf("usage = %+v", resp.Usage)
	}

	first := bodies[0]
	tool := first["tools"].([]any)[0].(map[string]any)
	if tool["strict"] != true || tool["input_schema"].(map[string]any)["additionalProperties"] != false {
		t.Errorf("tool = %v", tool)
	}
	if first["output_config"].(map[string]any)["effort"] != "low" || first["fallbacks"] != "default" {
		t.Errorf("output_config/fallbacks = %v %v", first["output_config"], first["fallbacks"])
	}
	if _, ok := first["thinking"]; ok {
		t.Error("thinking must be omitted: it cannot be disabled on Opus 5.5")
	}
	if _, ok := first["tool_choice"]; ok {
		t.Error("tool_choice must be left to auto")
	}
	sys := first["system"].([]any)[0].(map[string]any)
	if sys["cache_control"] == nil {
		t.Error("system block has no cache breakpoint")
	}
	if !strings.Contains(betas[0], "server-side-fallback-2026-07-01") {
		t.Errorf("betas = %q", betas[0])
	}

	req.Messages = append(req.Messages, resp.Message, llm.Message{Role: llm.User, Parts: []llm.Part{
		{Result: &llm.ToolResult{CallID: "toolu_1", Content: "1 match"}}}})
	if _, err := p.Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	msgs := bodies[1]["messages"].([]any)
	assistant := msgs[1].(map[string]any)["content"].([]any)
	thinking := assistant[0].(map[string]any)
	if thinking["type"] != "thinking" || thinking["signature"] != "sig-abc" {
		t.Errorf("thinking block not replayed verbatim: %v", thinking)
	}
	result := msgs[2].(map[string]any)["content"].([]any)[0].(map[string]any)
	if result["type"] != "tool_result" || result["tool_use_id"] != "toolu_1" {
		t.Errorf("tool result = %v", result)
	}
}

func TestRefusal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"m","type":"message","role":"assistant","model":"x","content":[],"stop_reason":"refusal",
			"usage":{"input_tokens":1,"output_tokens":0}}`))
	}))
	defer srv.Close()
	p := New(Config{APIKey: "k", Model: "claude-opus-5-5", Options: []option.RequestOption{option.WithBaseURL(srv.URL)}})
	resp, err := p.Complete(context.Background(), llm.Request{MaxTokens: 10, Messages: []llm.Message{llm.UserText("x")}})
	if err != nil || resp.Stop != llm.StopRefused {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
}
