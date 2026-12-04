// Package events receives webhooks from Sonarr, Radarr, Seerr and Jellyfin. A webhook only
// says that something happened to a title; the affected requests are traced again, so a
// lost, repeated or forged event can never put a request in a wrong state.
package events

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

// Secrets holds one shared secret per sending app, so each can be rotated alone.
type Secrets struct {
	Sonarr   string
	Radarr   string
	Seerr    string
	Jellyfin string
}

type Refresher interface {
	Refresh(ctx context.Context, requestID string) (store.Request, error)
}

type Handler struct {
	Secrets Secrets
	Store   store.Store
	Media   Refresher
	Log     *slog.Logger
	Observe func(source, event string)
	// Async runs refreshes; tests replace it to run them inline.
	Async func(func())
}

func (h *Handler) Routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /hooks/sonarr", h.arr("sonarr", store.TV))
	mux.HandleFunc("POST /hooks/radarr", h.arr("radarr", store.Movie))
	mux.HandleFunc("POST /hooks/seerr", h.seerr)
	mux.HandleFunc("POST /hooks/jellyfin", h.jellyfin)
}

func equal(a, b string) bool {
	return b != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (h *Handler) read(w http.ResponseWriter, r *http.Request, source string, authorized bool) ([]byte, bool) {
	if !authorized {
		h.Log.Warn("webhook rejected", "source", source, "remote", r.RemoteAddr)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return nil, false
	}
	return body, true
}

func (h *Handler) record(ctx context.Context, source, event string, body []byte) bool {
	if h.Observe != nil {
		h.Observe(source, event)
	}
	dup, err := h.Store.RecordWebhook(ctx, source, event, body)
	if err != nil {
		h.Log.Error("record webhook", "err", err)
	}
	return dup
}

func (h *Handler) refresh(reqs []store.Request) {
	run := h.Async
	if run == nil {
		run = func(f func()) { go f() }
	}
	run(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		for _, r := range reqs {
			if r.Stage.Done() || r.Kind.IsBook() {
				continue
			}
			if _, err := h.Media.Refresh(ctx, r.ID); err != nil {
				h.Log.Warn("refresh after webhook", "request_id", r.ID, "err", err)
			}
		}
	})
}

// arr handles Sonarr's and Radarr's webhook, sent with basic auth.
func (h *Handler) arr(source string, kind store.Kind) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		secret := h.Secrets.Sonarr
		if kind == store.Movie {
			secret = h.Secrets.Radarr
		}
		_, pass, ok := r.BasicAuth()
		body, ok := h.read(w, r, source, ok && equal(pass, secret))
		if !ok {
			return
		}
		var p struct {
			EventType string `json:"eventType"`
			Series    struct {
				TvdbID int `json:"tvdbId"`
			} `json:"series"`
			Movie struct {
				TmdbID int `json:"tmdbId"`
			} `json:"movie"`
		}
		json.Unmarshal(body, &p)
		w.WriteHeader(http.StatusNoContent)
		if h.record(r.Context(), source, p.EventType, body) || p.EventType == "Test" {
			return
		}
		f := store.RequestFilter{Kind: kind, TvdbID: p.Series.TvdbID}
		if kind == store.Movie {
			f = store.RequestFilter{Kind: kind, TmdbID: p.Movie.TmdbID}
		}
		if f.TvdbID == 0 && f.TmdbID == 0 {
			return
		}
		reqs, err := h.Store.FindRequests(r.Context(), f)
		if err == nil {
			h.refresh(reqs)
		}
	}
}

// seerr handles Seerr's webhook agent, which sends a fixed Authorization header.
func (h *Handler) seerr(w http.ResponseWriter, r *http.Request) {
	body, ok := h.read(w, r, "seerr", equal(r.Header.Get("Authorization"), h.Secrets.Seerr))
	if !ok {
		return
	}
	var p struct {
		Type  string `json:"notification_type"`
		Media struct {
			MediaType string `json:"media_type"`
			TmdbID    string `json:"tmdbId"`
		} `json:"media"`
		Request struct {
			ID string `json:"request_id"`
		} `json:"request"`
	}
	json.Unmarshal(body, &p)
	w.WriteHeader(http.StatusNoContent)
	if h.record(r.Context(), "seerr", p.Type, body) || p.Type == "TEST_NOTIFICATION" {
		return
	}
	var reqs []store.Request
	if id, _ := strconv.Atoi(p.Request.ID); id != 0 {
		reqs, _ = h.Store.FindRequests(r.Context(), store.RequestFilter{SeerrRequestID: id})
	}
	if tmdb, _ := strconv.Atoi(p.Media.TmdbID); len(reqs) == 0 && tmdb != 0 {
		reqs, _ = h.Store.FindRequests(r.Context(), store.RequestFilter{Kind: store.Kind(p.Media.MediaType), TmdbID: tmdb})
	}
	h.refresh(reqs)
}

// jellyfin handles the Webhook plugin's generic destination. Its item ids are Jellyfin's own,
// so every open request that is close to done is checked again.
func (h *Handler) jellyfin(w http.ResponseWriter, r *http.Request) {
	body, ok := h.read(w, r, "jellyfin", equal(r.Header.Get("X-Streusel-Token"), h.Secrets.Jellyfin))
	if !ok {
		return
	}
	var p struct {
		NotificationType string `json:"NotificationType"`
	}
	json.Unmarshal(body, &p)
	w.WriteHeader(http.StatusNoContent)
	if h.record(r.Context(), "jellyfin", p.NotificationType, body) || p.NotificationType != "ItemAdded" {
		return
	}
	open, err := h.Store.OpenRequests(r.Context())
	if err != nil {
		return
	}
	var near []store.Request
	for _, q := range open {
		switch q.Stage {
		case store.StageDownloading, store.StageFinishing, store.StageImportBlocked, store.StageStalled:
			near = append(near, q)
		}
	}
	h.refresh(near)
}
