// Package shelfmark calls Shelfmark's API. Shelfmark's key has admin rights, so the client
// allows only the endpoints the download workflow needs (docs/src/operations/shelfmark-agent.md
// → Rules): never settings or admin.
package shelfmark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/clients/httpx"
)

var routes = []httpx.Route{
	{Method: http.MethodGet, Path: "/api/status"},
	{Method: http.MethodGet, Path: "/api/metadata/search"},
	{Method: http.MethodGet, Path: "/api/releases"},
	{Method: http.MethodPost, Path: "/api/releases/inspect"},
	{Method: http.MethodPost, Path: "/api/releases/download"},
	{Method: http.MethodDelete, Path: "/api/download/{}/cancel"},
	{Method: http.MethodGet, Path: "/api/covers/{}"},
}

type Client struct {
	c        *httpx.Client
	releases *httpx.Client
}

func New(base, apiKey string, observe httpx.Observer) (*Client, error) {
	c, err := httpx.New("shelfmark", base, routes, nil)
	if err != nil {
		return nil, err
	}
	// Listing releases searches every indexer and can take up to five minutes.
	slow, _ := httpx.New("shelfmark", base, routes, &http.Client{Timeout: 6 * time.Minute})
	for _, x := range []*httpx.Client{c, slow} {
		x.Auth = httpx.HeaderAuth("X-Api-Key", apiKey)
		x.Observe = observe
	}
	return &Client{c: c, releases: slow}, nil
}

// Error is an `{"error": …}` answer.
type Error struct{ Message string }

func (e *Error) Error() string { return "shelfmark: " + e.Message }

// apiError only counts a string: /api/status also has an "error" key, the map of failed tasks.
func apiError(raw map[string]any) error {
	if msg, ok := raw["error"].(string); ok && msg != "" {
		return &Error{Message: msg}
	}
	return nil
}

func (c *Client) do(ctx context.Context, x *httpx.Client, r httpx.Request) (map[string]any, error) {
	var out map[string]any
	if err := x.Do(ctx, r, &out); err != nil {
		// Shelfmark reports most failures as JSON with an error field, even on 4xx/5xx.
		var se *httpx.StatusError
		var body map[string]any
		if errors.As(err, &se) && json.Unmarshal([]byte(se.Body), &body) == nil {
			if e := apiError(body); e != nil {
				return nil, e
			}
		}
		return nil, err
	}
	if e := apiError(out); e != nil {
		return nil, e
	}
	return out, nil
}

// Task is one entry of the download queue.
type Task struct {
	Title         string  `json:"title"`
	Progress      float64 `json:"progress"`
	StatusMessage string  `json:"status_message"`
	DownloadPath  string  `json:"download_path"`
}

// Status maps each queue state (queued, resolving, locating, downloading, complete, error,
// cancelled) to its tasks by id.
type Status map[string]map[string]Task

// Find returns the state and task for a download id.
func (s Status) Find(id string) (string, Task, bool) {
	for state, tasks := range s {
		if t, ok := tasks[id]; ok {
			return state, t, true
		}
	}
	return "", Task{}, false
}

// Active reports whether a title is already queued, downloading or done. Failed downloads
// are not counted, so retrying with another release stays allowed.
func (s Status) Active(title string) bool {
	for _, state := range []string{"queued", "resolving", "locating", "downloading", "complete"} {
		for _, t := range s[state] {
			if t.Title == title {
				return true
			}
		}
	}
	return false
}

func (c *Client) Status(ctx context.Context) (Status, error) {
	raw, err := c.do(ctx, c.c, httpx.Request{Method: http.MethodGet, Path: "/api/status"})
	if err != nil {
		return nil, err
	}
	st := Status{}
	for state, v := range raw {
		tasks, ok := v.(map[string]any)
		if !ok {
			continue
		}
		st[state] = map[string]Task{}
		for id, t := range tasks {
			b, _ := json.Marshal(t)
			var task Task
			if json.Unmarshal(b, &task) == nil {
				st[state][id] = task
			}
		}
	}
	return st, nil
}

// Search returns the metadata search's `books` array, raw: the release check needs it as is.
func (c *Client) Search(ctx context.Context, query, contentType string, limit int) ([]any, error) {
	q := url.Values{"query": {query}, "content_type": {contentType}, "limit": {strconv.Itoa(limit)}}
	raw, err := c.do(ctx, c.c, httpx.Request{Method: http.MethodGet, Path: "/api/metadata/search", Query: q})
	if err != nil {
		return nil, err
	}
	books, _ := raw["books"].([]any)
	return books, nil
}

// Releases lists the downloads for one book of the hardcover provider.
func (c *Client) Releases(ctx context.Context, bookID, contentType string) (map[string]any, []any, error) {
	q := url.Values{"provider": {"hardcover"}, "book_id": {bookID}, "content_type": {contentType}}
	raw, err := c.do(ctx, c.releases, httpx.Request{Method: http.MethodGet, Path: "/api/releases", Query: q})
	if err != nil {
		return nil, nil, err
	}
	book, _ := raw["book"].(map[string]any)
	if book == nil {
		return nil, nil, fmt.Errorf("shelfmark: releases answer has no book")
	}
	releases, _ := raw["releases"].([]any)
	return book, releases, nil
}

func (c *Client) Inspect(ctx context.Context, payload map[string]any) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var out map[string]any
	err := c.releases.Do(ctx, httpx.Request{Method: http.MethodPost, Path: "/api/releases/inspect", Body: payload}, &out)
	if err != nil {
		var body map[string]any
		var se *httpx.StatusError
		if errors.As(err, &se) && json.Unmarshal([]byte(se.Body), &body) == nil && body["error"] != nil {
			return body, nil
		}
		return nil, err
	}
	return out, nil
}

func (c *Client) Download(ctx context.Context, payload map[string]any) error {
	_, err := c.do(ctx, c.c, httpx.Request{Method: http.MethodPost, Path: "/api/releases/download", Body: payload})
	return err
}

func (c *Client) Cancel(ctx context.Context, id string) error {
	if id == "" || strings.Contains(id, "/") {
		return fmt.Errorf("shelfmark: invalid download id %q", id)
	}
	_, err := c.do(ctx, c.c, httpx.Request{Method: http.MethodDelete, Path: "/api/download/" + id + "/cancel"})
	return err
}

// Ping checks the key by reading the queue.
// Cover fetches a cover through Shelfmark's cover cache. coverURL is the relative
// /api/covers/<id>?url=… path its metadata search returns; Streusel can't reach the original
// hosts itself.
func (c *Client) Cover(ctx context.Context, coverURL string) ([]byte, string, error) {
	u, err := url.Parse(coverURL)
	if err != nil || u.IsAbs() || u.Host != "" || !strings.HasPrefix(u.Path, "/api/covers/") {
		return nil, "", fmt.Errorf("shelfmark: %q is not a cover cache path", coverURL)
	}
	var data []byte
	resp, err := c.c.DoRaw(ctx, httpx.Request{Method: http.MethodGet, Path: u.Path, Query: u.Query(),
		Header: http.Header{"Accept": {"image/*"}}}, &data)
	if err != nil {
		return nil, "", err
	}
	return data, resp.Header.Get("Content-Type"), nil
}

func (c *Client) Ping(ctx context.Context) error {
	_, err := c.Status(ctx)
	return err
}
