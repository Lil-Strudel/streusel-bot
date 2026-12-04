package events

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

type refresher struct {
	mu  sync.Mutex
	ids []string
}

func (r *refresher) Refresh(_ context.Context, id string) (store.Request, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ids = append(r.ids, id)
	return store.Request{}, nil
}

func setup(t *testing.T) (*httptest.Server, *refresher, *store.Mem) {
	s := store.NewMem()
	rf := &refresher{}
	h := &Handler{Secrets: Secrets{Sonarr: "son", Radarr: "rad", Seerr: "see", Jellyfin: "jel"}, Store: s, Media: rf,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Async: func(f func()) { f() }}
	mux := http.NewServeMux()
	h.Routes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, rf, s
}

func post(t *testing.T, url, body string, set func(*http.Request)) int {
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	set(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestSonarrRefreshesMatchingRequest(t *testing.T) {
	srv, rf, s := setup(t)
	ctx := context.Background()
	mine := store.Request{Kind: store.TV, TvdbID: 331753, Title: "Black Clover", Stage: store.StageSearching}
	other := store.Request{Kind: store.TV, TvdbID: 1, Title: "Other", Stage: store.StageSearching}
	s.CreateRequest(ctx, &mine)
	s.CreateRequest(ctx, &other)
	body := `{"eventType":"Grab","series":{"id":3,"tvdbId":331753}}`
	auth := func(r *http.Request) { r.SetBasicAuth("streusel", "son") }
	if code := post(t, srv.URL+"/hooks/sonarr", body, auth); code != http.StatusNoContent {
		t.Fatalf("code = %d", code)
	}
	if len(rf.ids) != 1 || rf.ids[0] != mine.ID {
		t.Fatalf("refreshed = %v", rf.ids)
	}
	post(t, srv.URL+"/hooks/sonarr", body, auth)
	if len(rf.ids) != 1 {
		t.Error("a repeated delivery refreshed again")
	}
}

func TestBadSecretsRejected(t *testing.T) {
	srv, rf, _ := setup(t)
	cases := map[string]func(*http.Request){
		"/hooks/sonarr":   func(r *http.Request) { r.SetBasicAuth("streusel", "rad") },
		"/hooks/radarr":   func(r *http.Request) {},
		"/hooks/seerr":    func(r *http.Request) { r.Header.Set("Authorization", "nope") },
		"/hooks/jellyfin": func(r *http.Request) { r.Header.Set("X-Streusel-Token", "") },
	}
	for path, set := range cases {
		if code := post(t, srv.URL+path, `{}`, set); code != http.StatusUnauthorized {
			t.Errorf("%s: code = %d", path, code)
		}
	}
	if len(rf.ids) != 0 {
		t.Error("an unauthorized webhook caused a refresh")
	}
}

func TestSeerrByRequestID(t *testing.T) {
	srv, rf, s := setup(t)
	r := store.Request{Kind: store.Movie, TmdbID: 603, SeerrRequestID: 42, Title: "The Matrix", Stage: store.StageAwaitApproval}
	s.CreateRequest(context.Background(), &r)
	body := `{"notification_type":"MEDIA_APPROVED","media":{"media_type":"movie","tmdbId":"603"},"request":{"request_id":"42"}}`
	post(t, srv.URL+"/hooks/seerr", body, func(q *http.Request) { q.Header.Set("Authorization", "see") })
	if len(rf.ids) != 1 || rf.ids[0] != r.ID {
		t.Fatalf("refreshed = %v", rf.ids)
	}
}

func TestJellyfinRefreshesOnlyNearlyDone(t *testing.T) {
	srv, rf, s := setup(t)
	ctx := context.Background()
	near := store.Request{Kind: store.Movie, Title: "A", Stage: store.StageFinishing}
	far := store.Request{Kind: store.Movie, Title: "B", Stage: store.StageAwaitApproval}
	s.CreateRequest(ctx, &near)
	s.CreateRequest(ctx, &far)
	post(t, srv.URL+"/hooks/jellyfin", `{"NotificationType":"ItemAdded","Name":"A"}`, func(q *http.Request) { q.Header.Set("X-Streusel-Token", "jel") })
	if len(rf.ids) != 1 || rf.ids[0] != near.ID {
		t.Fatalf("refreshed = %v", rf.ids)
	}
}
