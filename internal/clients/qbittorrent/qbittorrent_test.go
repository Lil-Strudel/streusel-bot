package qbittorrent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLoginRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("Fails."))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "u", "bad", nil)
	if err := c.Ping(context.Background()); err == nil {
		t.Fatal("want login error")
	}
}

func TestTorrent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "s", Path: "/"})
			w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			if r.URL.Query().Get("hashes") != "abcdef" {
				t.Errorf("hashes = %q", r.URL.Query().Get("hashes"))
			}
			w.Write([]byte(`[{"hash":"abcdef","state":"stalledDL","progress":0.43,"eta":1200,"num_seeds":0}]`))
		}
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "u", "p", nil)
	tor, err := c.Torrent(context.Background(), "ABCDEF")
	if err != nil {
		t.Fatal(err)
	}
	if !tor.Stalled() || tor.Progress != 0.43 {
		t.Errorf("torrent = %+v", tor)
	}
}

func TestUnsatisfied(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "s", Path: "/"})
			w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			if r.URL.Query().Get("tag") != "private" {
				t.Errorf("tag = %q", r.URL.Query().Get("tag"))
			}
			w.Write([]byte(`[{"seeding_time":0},{"seeding_time":259199},{"seeding_time":259200},{"seeding_time":900000}]`))
		}
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "u", "p", nil)
	n, err := c.Unsatisfied(context.Background(), "private", 72*time.Hour)
	if err != nil || n != 2 {
		t.Errorf("unsatisfied = %d, %v", n, err)
	}
}
