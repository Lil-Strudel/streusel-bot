// Package qbittorrent reads torrent state from qBittorrent's WebUI API. It only reads: the
// login it uses could otherwise add or delete torrents.
package qbittorrent

import (
	"context"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/clients/httpx"
)

var routes = []httpx.Route{
	{Method: http.MethodPost, Path: "/api/v2/auth/login"},
	{Method: http.MethodGet, Path: "/api/v2/app/version"},
	{Method: http.MethodGet, Path: "/api/v2/torrents/info"},
}

type Client struct {
	c                  *httpx.Client
	username, password string

	mu       sync.Mutex
	loggedIn bool
}

func New(base, username, password string, observe httpx.Observer) (*Client, error) {
	jar, _ := cookiejar.New(nil)
	c, err := httpx.New("qbittorrent", base, routes, &http.Client{Timeout: 15 * time.Second, Jar: jar})
	if err != nil {
		return nil, err
	}
	c.Observe = observe
	// qBittorrent rejects API calls whose Referer does not match its own host.
	c.Auth = httpx.HeaderAuth("Referer", strings.TrimRight(base, "/"))
	return &Client{c: c, username: username, password: password}, nil
}

func (c *Client) login(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loggedIn {
		return nil
	}
	form := url.Values{"username": {c.username}, "password": {c.password}}
	resp, err := c.c.DoRaw(ctx, httpx.Request{Method: http.MethodPost, Path: "/api/v2/auth/login", Body: form}, nil)
	if err != nil {
		return fmt.Errorf("qbittorrent login: %w", err)
	}
	// A wrong password is a 200 with the body "Fails." and no session cookie.
	if len(c.c.HTTP.Jar.Cookies(c.c.Base)) == 0 {
		return fmt.Errorf("qbittorrent login refused (HTTP %d)", resp.StatusCode)
	}
	c.loggedIn = true
	return nil
}

func (c *Client) do(ctx context.Context, r httpx.Request, out any) error {
	if err := c.login(ctx); err != nil {
		return err
	}
	err := c.c.Do(ctx, r, out)
	if httpx.IsStatus(err, http.StatusForbidden) {
		c.mu.Lock()
		c.loggedIn = false
		c.mu.Unlock()
		if err := c.login(ctx); err != nil {
			return err
		}
		err = c.c.Do(ctx, r, out)
	}
	return err
}

type Torrent struct {
	Hash     string  `json:"hash"`
	Name     string  `json:"name"`
	State    string  `json:"state"`
	Progress float64 `json:"progress"`
	ETA      int64   `json:"eta"`
	NumSeeds int     `json:"num_seeds"`
	NumLeech int     `json:"num_leechs"`
	DLSpeed  int64   `json:"dlspeed"`
}

// Stalled reports a torrent that is not moving: no metadata yet, or no peers sending data.
func (t Torrent) Stalled() bool {
	return t.State == "stalledDL" || t.State == "metaDL" || (t.State == "downloading" && t.DLSpeed == 0 && t.NumSeeds == 0)
}

func (c *Client) Torrent(ctx context.Context, hash string) (*Torrent, error) {
	var out []Torrent
	err := c.do(ctx, httpx.Request{Method: http.MethodGet, Path: "/api/v2/torrents/info", Query: url.Values{"hashes": {strings.ToLower(hash)}}}, &out)
	if err != nil || len(out) == 0 {
		return nil, err
	}
	return &out[0], nil
}

// Unsatisfied counts the torrents tagged tag that have seeded for less than minSeed, unfinished
// ones included. Private trackers cap how many of these a member may hold at once.
func (c *Client) Unsatisfied(ctx context.Context, tag string, minSeed time.Duration) (int, error) {
	var out []struct {
		SeedingTime int64 `json:"seeding_time"`
	}
	if err := c.do(ctx, httpx.Request{Method: http.MethodGet, Path: "/api/v2/torrents/info", Query: url.Values{"tag": {tag}}}, &out); err != nil {
		return 0, err
	}
	n := 0
	for _, t := range out {
		if time.Duration(t.SeedingTime)*time.Second < minSeed {
			n++
		}
	}
	return n, nil
}

func (c *Client) Ping(ctx context.Context) error {
	return c.do(ctx, httpx.Request{Method: http.MethodGet, Path: "/api/v2/app/version"}, nil)
}
