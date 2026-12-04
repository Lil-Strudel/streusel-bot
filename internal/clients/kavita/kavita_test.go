package kavita

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestScanReauthenticates(t *testing.T) {
	var auths atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/Plugin/authenticate":
			if r.URL.Query().Get("pluginName") != "streusel" {
				t.Error("plugin name missing")
			}
			if auths.Add(1) == 1 {
				w.Write([]byte(`{"token":"old"}`))
			} else {
				w.Write([]byte(`{"token":"new"}`))
			}
		case "/api/Library/scan":
			if r.Header.Get("Authorization") != "Bearer new" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.URL.Query().Get("libraryId") != "2" || r.URL.Query().Get("force") != "true" {
				t.Errorf("query = %v", r.URL.Query())
			}
		}
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "k", nil)
	if err := c.Scan(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
}
