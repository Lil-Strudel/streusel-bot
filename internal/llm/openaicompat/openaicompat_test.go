package openaicompat

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Lil-Strudel/streusel-bot/internal/llm"
)

func serve(t *testing.T, answers ...string) (*httptest.Server, *[]map[string]any) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		json.Unmarshal(raw, &b)
		bodies = append(bodies, b)
		w.Write([]byte(answers[len(bodies)-1]))
	}))
	t.Cleanup(srv.Close)
	return srv, &bodies
}

func TestNativeToolCalls(t *testing.T) {
	srv, bodies := serve(t,
		`{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"media_status","arguments":"{\"title\":\"Black Clover\"}"}}]},"finish_reason":"tool_calls"}],
		  "usage":{"prompt_tokens":500,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":400}}}`,
		`{"choices":[{"message":{"role":"assistant","content":"43% downloaded."},"finish_reason":"stop"}],"usage":{"prompt_tokens":600,"completion_tokens":8}}`)
	p := New(Config{BaseURL: srv.URL + "/v1", Model: "qwen"})
	req := llm.Request{System: "sys", MaxTokens: 100, Messages: []llm.Message{llm.UserText("status black clover")},
		Tools: []llm.ToolDef{{Name: "media_status", Description: "d", Schema: json.RawMessage(`{"type":"object"}`)}}}
	resp, err := p.Complete(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	calls := resp.Message.Calls()
	if resp.Stop != llm.StopToolCalls || len(calls) != 1 || string(calls[0].Args) != `{"title":"Black Clover"}` {
		t.Fatalf("resp = %+v", resp)
	}
	if resp.Usage.InputTokens != 100 || resp.Usage.CacheReadTokens != 400 {
		t.Errorf("usage = %+v", resp.Usage)
	}
	req.Messages = append(req.Messages, resp.Message, llm.Message{Role: llm.User, Parts: []llm.Part{{Result: &llm.ToolResult{CallID: "c1", Content: "43%"}}}})
	resp, err = p.Complete(context.Background(), req)
	if err != nil || resp.Message.Text() != "43% downloaded." || resp.Stop != llm.StopEnd {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
	msgs := (*bodies)[1]["messages"].([]any)
	if len(msgs) != 4 || msgs[0].(map[string]any)["role"] != "system" || msgs[3].(map[string]any)["role"] != "tool" {
		t.Errorf("messages = %v", msgs)
	}
	args := msgs[2].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)["arguments"]
	if args != `{"title":"Black Clover"}` {
		t.Errorf("arguments must be a JSON string, got %#v", args)
	}
	if (*bodies)[0]["tool_choice"] != "auto" {
		t.Error("tool_choice should be auto")
	}
}

func TestTextToolCalls(t *testing.T) {
	srv, _ := serve(t,
		`{"choices":[{"message":{"role":"assistant","content":"Sure.\n<tool_call>{\"name\":\"find_book\",\"arguments\":{\"title\":\"Dune\"}}</tool_call>"},"finish_reason":"stop"}]}`)
	p := New(Config{BaseURL: srv.URL + "/v1", Model: "small", TextToolCalls: true})
	resp, err := p.Complete(context.Background(), llm.Request{Messages: []llm.Message{llm.UserText("dune")}})
	if err != nil {
		t.Fatal(err)
	}
	calls := resp.Message.Calls()
	if len(calls) != 1 || calls[0].Name != "find_book" || string(calls[0].Args) != `{"title":"Dune"}` || resp.Message.Text() != "Sure." {
		t.Fatalf("resp = %+v", resp)
	}
}

func TestServerError(t *testing.T) {
	srv, _ := serve(t, `{"error":{"message":"model not loaded"}}`)
	p := New(Config{BaseURL: srv.URL + "/v1", Model: "m"})
	if _, err := p.Complete(context.Background(), llm.Request{Messages: []llm.Message{llm.UserText("x")}}); err == nil {
		t.Fatal("want error")
	}
}
