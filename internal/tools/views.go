package tools

import (
	"encoding/json"

	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

// Views are what a tool hands the Discord adapter to render. The model never sees them; it
// gets Result.Text.

// Option is one pickable thing. Picking it calls Tool with Args directly, with no model.
type Option struct {
	Label       string
	Description string
	ImageURL    string
	Tool        string
	Args        json.RawMessage
}

// Choice asks the user to pick one option, or confirms a single match with a button.
type Choice struct {
	Prompt  string
	Options []Option
}

// Started reports requests that now have a thread.
type Started struct {
	Requests []store.Request
}

// StatusLine is one request's state.
type StatusLine struct {
	Request store.Request
}

type Status struct {
	Lines []StatusLine
}

// Confirm asks the admin to press Confirm before an action runs.
type Confirm struct {
	Token   string
	Summary string
}

// Series lists a series' books with one button to get them all.
type Series struct {
	Name   string
	Books  []Option
	GetAll Option
}

func args(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
