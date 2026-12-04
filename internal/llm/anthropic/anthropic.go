// Package anthropic adapts the Claude Messages API to llm.Provider.
package anthropic

import (
	"context"
	"encoding/json"
	"fmt"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/Lil-Strudel/streusel-bot/internal/llm"
)

type Config struct {
	APIKey string
	Model  string
	// Effort is sent when a request carries no effort hint. Claude Opus 5.5 defaults to
	// "medium" on its own, so the bot always sets it explicitly.
	Effort string
	// Fallbacks lets the API re-serve a refused request on another model.
	Fallbacks bool
	Options   []option.RequestOption
}

type Provider struct {
	cfg    Config
	client sdk.Client
}

func New(cfg Config) *Provider {
	opts := append([]option.RequestOption{option.WithAPIKey(cfg.APIKey)}, cfg.Options...)
	if cfg.Effort == "" {
		cfg.Effort = "low"
	}
	return &Provider{cfg: cfg, client: sdk.NewClient(opts...)}
}

func (p *Provider) Name() string { return "anthropic:" + p.cfg.Model }

func (p *Provider) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	params, err := p.params(req)
	if err != nil {
		return llm.Response{}, err
	}
	msg, err := p.client.Beta.Messages.New(ctx, params)
	if err != nil {
		return llm.Response{}, err
	}
	return p.fromMessage(msg), nil
}

func (p *Provider) params(req llm.Request) (sdk.BetaMessageNewParams, error) {
	params := sdk.BetaMessageNewParams{
		Model:     sdk.Model(p.cfg.Model),
		MaxTokens: int64(req.MaxTokens),
	}
	effort := req.Hints.Effort
	if effort == "" {
		effort = p.cfg.Effort
	}
	params.OutputConfig = sdk.BetaOutputConfigParam{Effort: sdk.BetaOutputConfigEffort(effort)}
	if p.cfg.Fallbacks {
		params.Fallbacks = sdk.BetaFallbacksParamOfDefault()
		params.Betas = append(params.Betas, sdk.AnthropicBetaServerSideFallback2026_07_01)
	}

	for _, t := range req.Tools {
		var schema map[string]any
		if err := json.Unmarshal(t.Schema, &schema); err != nil {
			return params, fmt.Errorf("tool %s: schema: %w", t.Name, err)
		}
		tool := sdk.BetaToolParam{
			Name:        t.Name,
			Description: sdk.String(t.Description),
			InputSchema: sdk.BetaToolInputSchema(schema),
			Strict:      sdk.Bool(true),
		}
		params.Tools = append(params.Tools, sdk.BetaToolUnionParam{OfTool: &tool})
	}
	if req.System != "" {
		block := sdk.BetaTextBlockParam{Text: req.System}
		// Tools render before the system prompt, so one breakpoint here caches both.
		if req.Hints.CacheStablePrefix {
			block.CacheControl = sdk.NewBetaCacheControlEphemeralParam()
		}
		params.System = []sdk.BetaTextBlockParam{block}
	}

	for _, m := range req.Messages {
		mp, err := p.toParam(m)
		if err != nil {
			return params, err
		}
		params.Messages = append(params.Messages, mp)
	}
	return params, nil
}

func (p *Provider) toParam(m llm.Message) (sdk.BetaMessageParam, error) {
	if m.Role == llm.Assistant {
		// Thinking blocks are tied to the model and the conversation and must come back
		// exactly as they were returned.
		if raw, ok := m.Opaque[p.Name()]; ok {
			var msg sdk.BetaMessage
			if err := json.Unmarshal(raw, &msg); err != nil {
				return sdk.BetaMessageParam{}, fmt.Errorf("replay assistant turn: %w", err)
			}
			return msg.ToParam(), nil
		}
		var blocks []sdk.BetaContentBlockParamUnion
		for _, part := range m.Parts {
			switch {
			case part.Text != "":
				blocks = append(blocks, sdk.NewBetaTextBlock(part.Text))
			case part.Call != nil:
				var input any
				if err := json.Unmarshal(part.Call.Args, &input); err != nil {
					input = map[string]any{}
				}
				blocks = append(blocks, sdk.NewBetaToolUseBlock(part.Call.ID, input, part.Call.Name))
			}
		}
		return sdk.BetaMessageParam{OfAssistant: &sdk.BetaAssistantMessageParam{Content: blocks}}, nil
	}
	var blocks []sdk.BetaContentBlockParamUnion
	// Tool results go first: the API requires them at the start of the user turn.
	for _, part := range m.Parts {
		if part.Result != nil {
			blocks = append(blocks, sdk.NewBetaToolResultBlock(part.Result.CallID, part.Result.Content, part.Result.IsError))
		}
	}
	for _, part := range m.Parts {
		if part.Result == nil && part.Text != "" {
			blocks = append(blocks, sdk.NewBetaTextBlock(part.Text))
		}
	}
	return sdk.NewBetaUserMessage(blocks...), nil
}

func (p *Provider) fromMessage(msg *sdk.BetaMessage) llm.Response {
	out := llm.Response{
		Message: llm.Message{Role: llm.Assistant, Opaque: map[string]json.RawMessage{p.Name(): json.RawMessage(msg.RawJSON())}},
		Usage: llm.Usage{
			InputTokens:      int(msg.Usage.InputTokens),
			OutputTokens:     int(msg.Usage.OutputTokens),
			CacheReadTokens:  int(msg.Usage.CacheReadInputTokens),
			CacheWriteTokens: int(msg.Usage.CacheCreationInputTokens),
		},
	}
	for _, block := range msg.Content {
		switch b := block.AsAny().(type) {
		case sdk.BetaTextBlock:
			out.Message.Parts = append(out.Message.Parts, llm.Part{Text: b.Text})
		case sdk.BetaToolUseBlock:
			out.Message.Parts = append(out.Message.Parts, llm.Part{Call: &llm.ToolCall{ID: b.ID, Name: b.Name, Args: json.RawMessage(b.JSON.Input.Raw())}})
		}
	}
	switch msg.StopReason {
	case sdk.BetaStopReasonToolUse:
		out.Stop = llm.StopToolCalls
	case sdk.BetaStopReasonEndTurn:
		out.Stop = llm.StopEnd
	case sdk.BetaStopReasonMaxTokens:
		out.Stop = llm.StopMaxTokens
	case sdk.BetaStopReasonRefusal:
		out.Stop = llm.StopRefused
	default:
		out.Stop = llm.StopOther
	}
	return out
}
