// Package kavita asks Kavita to rescan a library after a book's metadata changed.
package kavita

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"sync"

	"github.com/Lil-Strudel/streusel-bot/internal/clients/httpx"
)

var routes = []httpx.Route{
	{Method: http.MethodPost, Path: "/api/Plugin/authenticate"},
	{Method: http.MethodPost, Path: "/api/Library/scan"},
}

type Client struct {
	c      *httpx.Client
	apiKey string

	mu    sync.Mutex
	token string
}

func New(base, apiKey string, observe httpx.Observer) (*Client, error) {
	c, err := httpx.New("kavita", base, routes, nil)
	if err != nil {
		return nil, err
	}
	c.Observe = observe
	return &Client{c: c, apiKey: apiKey}, nil
}

func (c *Client) authenticate(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" {
		return c.token, nil
	}
	var out struct {
		Token string `json:"token"`
	}
	q := url.Values{"apiKey": {c.apiKey}, "pluginName": {"streusel"}}
	if err := c.c.Do(ctx, httpx.Request{Method: http.MethodPost, Path: "/api/Plugin/authenticate", Query: q}, &out); err != nil {
		return "", err
	}
	if out.Token == "" {
		return "", fmt.Errorf("kavita: authenticate returned no token")
	}
	c.token = out.Token
	return c.token, nil
}

// Scan rescans one library so Kavita picks up new metadata.
func (c *Client) Scan(ctx context.Context, libraryID int) error {
	for attempt := 0; attempt < 2; attempt++ {
		token, err := c.authenticate(ctx)
		if err != nil {
			return err
		}
		err = c.c.Do(ctx, httpx.Request{
			Method: http.MethodPost, Path: "/api/Library/scan",
			Query:  url.Values{"libraryId": {strconv.Itoa(libraryID)}, "force": {"true"}},
			Header: http.Header{"Authorization": {"Bearer " + token}},
		}, nil)
		if !httpx.IsStatus(err, http.StatusUnauthorized) {
			return err
		}
		c.mu.Lock()
		c.token = ""
		c.mu.Unlock()
	}
	return fmt.Errorf("kavita: scan unauthorized")
}

func (c *Client) Ping(ctx context.Context) error {
	_, err := c.authenticate(ctx)
	return err
}
