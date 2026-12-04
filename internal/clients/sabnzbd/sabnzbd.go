// Package sabnzbd reads SABnzbd's queue and history.
package sabnzbd

import (
	"context"
	"net/http"
	"net/url"

	"github.com/Lil-Strudel/streusel-bot/internal/clients/httpx"
)

// SABnzbd's API is one endpoint selected by `mode`; the client only ever sends read modes.
var routes = []httpx.Route{{Method: http.MethodGet, Path: "/api"}}

type Client struct {
	c      *httpx.Client
	apiKey string
}

func New(base, apiKey string, observe httpx.Observer) (*Client, error) {
	c, err := httpx.New("sabnzbd", base, routes, nil)
	if err != nil {
		return nil, err
	}
	c.Observe = observe
	return &Client{c: c, apiKey: apiKey}, nil
}

func (c *Client) get(ctx context.Context, mode string, q url.Values, out any) error {
	if q == nil {
		q = url.Values{}
	}
	q.Set("mode", mode)
	q.Set("output", "json")
	q.Set("apikey", c.apiKey)
	return c.c.Do(ctx, httpx.Request{Method: http.MethodGet, Path: "/api", Query: q}, out)
}

type Slot struct {
	NzoID       string `json:"nzo_id"`
	Filename    string `json:"filename"`
	Status      string `json:"status"`
	Percentage  string `json:"percentage"`
	Timeleft    string `json:"timeleft"`
	FailMessage string `json:"fail_message"`
}

// Job finds a download in the queue, then in the history.
func (c *Client) Job(ctx context.Context, nzoID string) (*Slot, bool, error) {
	var q struct {
		Queue struct {
			Slots []Slot `json:"slots"`
		} `json:"queue"`
	}
	if err := c.get(ctx, "queue", url.Values{"nzo_ids": {nzoID}}, &q); err != nil {
		return nil, false, err
	}
	for _, s := range q.Queue.Slots {
		if s.NzoID == nzoID {
			return &s, true, nil
		}
	}
	var h struct {
		History struct {
			Slots []Slot `json:"slots"`
		} `json:"history"`
	}
	if err := c.get(ctx, "history", url.Values{"nzo_ids": {nzoID}}, &h); err != nil {
		return nil, false, err
	}
	for _, s := range h.History.Slots {
		if s.NzoID == nzoID {
			return &s, false, nil
		}
	}
	return nil, false, nil
}

func (c *Client) Ping(ctx context.Context) error {
	return c.get(ctx, "queue", url.Values{"limit": {"1"}}, nil)
}
