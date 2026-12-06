// Package httpx is the shared base of the per-app API clients. Every client declares the exact
// endpoints it may call, and a request to anything else fails before it leaves the process:
// several apps only offer an admin-level credential, so the allowlist is what limits the bot.
package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Route is one allowed endpoint. Path is a pattern where `{}` matches one path segment.
type Route struct {
	Method string
	Path   string
}

type route struct {
	method string
	re     *regexp.Regexp
	name   string
}

// Observer is told about every upstream call, for metrics.
type Observer func(app, method, route string, status int, d time.Duration, err error)

type Client struct {
	App     string
	Base    *url.URL
	HTTP    *http.Client
	Auth    func(*http.Request) error
	Observe Observer
	routes  []route
}

func New(app, base string, routes []Route, httpClient *http.Client) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("%s: invalid base URL %q", app, base)
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	c := &Client{App: app, Base: u, HTTP: httpClient}
	for _, r := range routes {
		parts := strings.Split(r.Path, "{}")
		for i := range parts {
			parts[i] = regexp.QuoteMeta(parts[i])
		}
		c.routes = append(c.routes, route{
			method: r.Method,
			re:     regexp.MustCompile("^" + strings.Join(parts, "[^/]+") + "$"),
			name:   r.Method + " " + r.Path,
		})
	}
	return c, nil
}

// ErrNotAllowed is returned for a request outside the client's allowlist.
var ErrNotAllowed = errors.New("endpoint not in allowlist")

// StatusError is a non-2xx answer.
type StatusError struct {
	App    string
	Status int
	Body   string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s: HTTP %d: %s", e.App, e.Status, e.Body)
}

func IsStatus(err error, code int) bool {
	var se *StatusError
	return errors.As(err, &se) && se.Status == code
}

func (c *Client) match(method, path string) (string, bool) {
	for _, r := range c.routes {
		if r.method == method && r.re.MatchString(path) {
			return r.name, true
		}
	}
	return "", false
}

// Request describes one call. Body is JSON-encoded unless it is a url.Values, which is sent
// as a form.
type Request struct {
	Method string
	Path   string
	Query  url.Values
	Body   any
	Header http.Header
}

// Do performs the request and decodes a JSON answer into out, when out is not nil. An out of
// type *[]byte receives the body as is.
func (c *Client) Do(ctx context.Context, r Request, out any) error {
	_, err := c.DoRaw(ctx, r, out)
	return err
}

// DoRaw is Do that also returns the response, whose body is already consumed.
func (c *Client) DoRaw(ctx context.Context, r Request, out any) (*http.Response, error) {
	name, ok := c.match(r.Method, r.Path)
	if !ok {
		return nil, fmt.Errorf("%s %s %s: %w", c.App, r.Method, r.Path, ErrNotAllowed)
	}
	u := *c.Base
	u.Path = c.Base.Path + r.Path
	u.RawQuery = r.Query.Encode()

	var body io.Reader
	contentType := ""
	switch b := r.Body.(type) {
	case nil:
	case url.Values:
		body = strings.NewReader(b.Encode())
		contentType = "application/x-www-form-urlencoded"
	default:
		buf, err := json.Marshal(b)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(buf)
		contentType = "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, u.String(), body)
	if err != nil {
		return nil, err
	}
	for k, vs := range r.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	if c.Auth != nil {
		if err := c.Auth(req); err != nil {
			return nil, err
		}
	}

	start := time.Now()
	resp, err := c.HTTP.Do(req)
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	defer func() {
		if c.Observe != nil {
			c.Observe(c.App, r.Method, name, status, time.Since(start), err)
		}
	}()
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", c.App, name, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return resp, fmt.Errorf("%s %s: %w", c.App, name, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		err = &StatusError{App: c.App, Status: resp.StatusCode, Body: truncate(string(raw), 300)}
		return resp, err
	}
	if b, ok := out.(*[]byte); ok {
		*b = raw
		return resp, nil
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err = json.Unmarshal(raw, out); err != nil {
			return resp, fmt.Errorf("%s %s: decode: %w", c.App, name, err)
		}
	}
	return resp, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// HeaderAuth sets one header on every request.
func HeaderAuth(name, value string) func(*http.Request) error {
	return func(r *http.Request) error {
		r.Header.Set(name, value)
		return nil
	}
}
