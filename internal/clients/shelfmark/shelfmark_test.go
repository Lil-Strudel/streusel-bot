package shelfmark

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func server(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "key" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"Unauthorized"}`))
			return
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, "key", nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestStatus(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"queued":{},"error":{"zzz":{"title":"Emma","progress":0}},"downloading":{"abc":{"title":"Dune","progress":43.5,"status_message":"0 seeds"}},
			"complete":{"def":{"title":"Emma","progress":100,"download_path":"/data/media/books/Jane Austen/Emma (1815)/Emma.epub"}}}`))
	})
	st, err := c.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	state, task, ok := st.Find("abc")
	if !ok || state != "downloading" || task.Progress != 43.5 || task.StatusMessage != "0 seeds" {
		t.Errorf("Find(abc) = %v %+v %v", state, task, ok)
	}
	if state, _, _ := st.Find("zzz"); state != "error" {
		t.Errorf("Find(zzz) state = %q, want error", state)
	}
	if !st.Active("Emma") || st.Active("Persuasion") {
		t.Error("Active is wrong")
	}
}

func TestErrorField(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"error":"No metadata provider configured"}`))
	})
	_, err := c.Search(context.Background(), "Dune", "ebook", 10)
	var se *Error
	if !errors.As(err, &se) || se.Message != "No metadata provider configured" {
		t.Fatalf("err = %v", err)
	}
}

func TestUnauthorizedIsShelfmarkError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error": "Unauthorized"}`))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "wrong", nil)
	err := c.Ping(context.Background())
	var se *Error
	if !errors.As(err, &se) || se.Message != "Unauthorized" {
		t.Fatalf("err = %v", err)
	}
}

func TestCancelRejectsPathTricks(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) { t.Error("request sent") })
	if err := c.Cancel(context.Background(), "../settings"); err == nil {
		t.Fatal("want error")
	}
}

func TestCoverGoesThroughTheCache(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/covers/hardcover_1" || r.URL.Query().Get("url") != "aGk=" {
			t.Errorf("request = %s", r.URL)
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write([]byte{0xff, 0xd8, 0xff})
	})
	data, mediaType, err := c.Cover(context.Background(), "/api/covers/hardcover_1?url=aGk=")
	if err != nil || mediaType != "image/jpeg" || len(data) != 3 {
		t.Fatalf("data = %v, type = %q, err = %v", data, mediaType, err)
	}
	for _, bad := range []string{"https://assets.hardcover.app/x.jpg", "/api/covers/a/b", "/api/status"} {
		if _, _, err := c.Cover(context.Background(), bad); err == nil {
			t.Errorf("Cover(%q) was allowed", bad)
		}
	}
}
