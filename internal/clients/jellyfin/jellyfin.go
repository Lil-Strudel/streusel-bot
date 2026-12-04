// Package jellyfin checks Streusel's own Jellyfin API key and lists users for linking.
package jellyfin

import (
	"context"
	"net/http"

	"github.com/Lil-Strudel/streusel-bot/internal/clients/httpx"
)

var routes = []httpx.Route{
	{Method: http.MethodGet, Path: "/System/Info"},
	{Method: http.MethodGet, Path: "/Users"},
}

type Client struct{ c *httpx.Client }

func New(base, apiKey string, observe httpx.Observer) (*Client, error) {
	c, err := httpx.New("jellyfin", base, routes, nil)
	if err != nil {
		return nil, err
	}
	c.Observe = observe
	c.Auth = httpx.HeaderAuth("Authorization", `MediaBrowser Client="streusel", Token="`+apiKey+`"`)
	return &Client{c: c}, nil
}

type User struct {
	ID   string `json:"Id"`
	Name string `json:"Name"`
}

func (c *Client) Users(ctx context.Context) ([]User, error) {
	var out []User
	return out, c.c.Do(ctx, httpx.Request{Method: http.MethodGet, Path: "/Users"}, &out)
}

func (c *Client) Ping(ctx context.Context) error {
	return c.c.Do(ctx, httpx.Request{Method: http.MethodGet, Path: "/System/Info"}, nil)
}
