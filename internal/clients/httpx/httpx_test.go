package httpx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestAllowlist(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	c, err := New("test", srv.URL+"/base", []Route{{Method: "GET", Path: "/api/item/{}"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var observed string
	c.Observe = func(app, method, route string, status int, d time.Duration, err error) { observed = route }

	var out map[string]bool
	if err := c.Do(context.Background(), Request{Method: "GET", Path: "/api/item/42"}, &out); err != nil || !out["ok"] {
		t.Fatalf("allowed call failed: %v %v", err, out)
	}
	if observed != "GET /api/item/{}" {
		t.Errorf("observed route %q", observed)
	}
	for _, r := range []Request{
		{Method: "DELETE", Path: "/api/item/42"},
		{Method: "GET", Path: "/api/item/42/secret"},
		{Method: "GET", Path: "/api/settings"},
		{Method: "GET", Path: "/api/item/"},
	} {
		if err := c.Do(context.Background(), r, nil); !errors.Is(err, ErrNotAllowed) {
			t.Errorf("%s %s: err = %v, want ErrNotAllowed", r.Method, r.Path, err)
		}
	}
	if hits.Load() != 1 {
		t.Errorf("server saw %d requests, want 1", hits.Load())
	}
}

func TestStatusError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusTeapot)
	}))
	defer srv.Close()
	c, _ := New("test", srv.URL, []Route{{Method: "GET", Path: "/x"}}, nil)
	err := c.Do(context.Background(), Request{Method: "GET", Path: "/x"}, nil)
	if !IsStatus(err, http.StatusTeapot) {
		t.Fatalf("err = %v", err)
	}
}
