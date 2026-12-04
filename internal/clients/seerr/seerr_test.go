package seerr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestRelogsInWhenSessionExpires(t *testing.T) {
	var logins, calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/local":
			n := logins.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "connect.sid", Value: string('0' + n), Path: "/"})
			w.Write([]byte(`{"id":9}`))
		case "/api/v1/search":
			calls.Add(1)
			if c, _ := r.Cookie("connect.sid"); c == nil || c.Value != "2" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Write([]byte(`{"results":[{"id":1,"mediaType":"tv","name":"Black Clover","firstAirDate":"2017-10-03"},{"id":2,"mediaType":"person","name":"Someone"}]}`))
		}
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "bot@example", "pw", nil)
	res, err := c.Search(context.Background(), "black clover")
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].DisplayTitle() != "Black Clover" || res[0].Year() != "2017" {
		t.Errorf("results = %+v", res)
	}
	if logins.Load() != 2 || calls.Load() != 2 {
		t.Errorf("logins=%d calls=%d", logins.Load(), calls.Load())
	}
}
