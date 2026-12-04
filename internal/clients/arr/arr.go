// Package arr calls Sonarr and Radarr, whose v3 APIs share their shape.
package arr

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/clients/httpx"
)

type Kind string

const (
	Sonarr Kind = "sonarr"
	Radarr Kind = "radarr"
)

func routes(k Kind) []httpx.Route {
	r := []httpx.Route{
		{Method: http.MethodGet, Path: "/api/v3/system/status"},
		{Method: http.MethodGet, Path: "/api/v3/queue/details"},
		{Method: http.MethodDelete, Path: "/api/v3/queue/{}"},
		{Method: http.MethodGet, Path: "/api/v3/command"},
		{Method: http.MethodPost, Path: "/api/v3/command"},
		{Method: http.MethodGet, Path: "/api/v3/notification"},
	}
	if k == Sonarr {
		return append(r,
			httpx.Route{Method: http.MethodGet, Path: "/api/v3/series"},
			httpx.Route{Method: http.MethodGet, Path: "/api/v3/episode"},
			httpx.Route{Method: http.MethodGet, Path: "/api/v3/history/series"},
		)
	}
	return append(r,
		httpx.Route{Method: http.MethodGet, Path: "/api/v3/movie"},
		httpx.Route{Method: http.MethodGet, Path: "/api/v3/history/movie"},
	)
}

type Client struct {
	Kind Kind
	c    *httpx.Client
}

func New(kind Kind, base, apiKey string, observe httpx.Observer) (*Client, error) {
	c, err := httpx.New(string(kind), base, routes(kind), nil)
	if err != nil {
		return nil, err
	}
	c.Auth = httpx.HeaderAuth("X-Api-Key", apiKey)
	c.Observe = observe
	return &Client{Kind: kind, c: c}, nil
}

type Statistics struct {
	EpisodeFileCount  int     `json:"episodeFileCount"`
	EpisodeCount      int     `json:"episodeCount"`
	TotalEpisodeCount int     `json:"totalEpisodeCount"`
	PercentOfEpisodes float64 `json:"percentOfEpisodes"`
}

type Season struct {
	SeasonNumber int        `json:"seasonNumber"`
	Monitored    bool       `json:"monitored"`
	Statistics   Statistics `json:"statistics"`
}

type Series struct {
	ID         int        `json:"id"`
	Title      string     `json:"title"`
	TvdbID     int        `json:"tvdbId"`
	Monitored  bool       `json:"monitored"`
	SeriesType string     `json:"seriesType"`
	Seasons    []Season   `json:"seasons"`
	Statistics Statistics `json:"statistics"`
}

type Movie struct {
	ID          int    `json:"id"`
	Title       string `json:"title"`
	TmdbID      int    `json:"tmdbId"`
	Monitored   bool   `json:"monitored"`
	HasFile     bool   `json:"hasFile"`
	IsAvailable bool   `json:"isAvailable"`
}

type Episode struct {
	ID            int        `json:"id"`
	SeasonNumber  int        `json:"seasonNumber"`
	EpisodeNumber int        `json:"episodeNumber"`
	HasFile       bool       `json:"hasFile"`
	Monitored     bool       `json:"monitored"`
	AirDateUtc    *time.Time `json:"airDateUtc"`
}

type StatusMessage struct {
	Title    string   `json:"title"`
	Messages []string `json:"messages"`
}

type QueueItem struct {
	ID                    int             `json:"id"`
	SeriesID              int             `json:"seriesId"`
	MovieID               int             `json:"movieId"`
	EpisodeID             int             `json:"episodeId"`
	SeasonNumber          *int            `json:"seasonNumber"`
	Episode               *Episode        `json:"episode"`
	Title                 string          `json:"title"`
	Status                string          `json:"status"`
	TrackedDownloadStatus string          `json:"trackedDownloadStatus"`
	TrackedDownloadState  string          `json:"trackedDownloadState"`
	StatusMessages        []StatusMessage `json:"statusMessages"`
	ErrorMessage          string          `json:"errorMessage"`
	Size                  float64         `json:"size"`
	Sizeleft              float64         `json:"sizeleft"`
	Timeleft              string          `json:"timeleft"`
	EstimatedCompletion   *time.Time      `json:"estimatedCompletionTime"`
	DownloadClient        string          `json:"downloadClient"`
	DownloadID            string          `json:"downloadId"`
	Protocol              string          `json:"protocol"`
}

type HistoryItem struct {
	ID          int               `json:"id"`
	EventType   string            `json:"eventType"`
	Date        time.Time         `json:"date"`
	SourceTitle string            `json:"sourceTitle"`
	EpisodeID   int               `json:"episodeId"`
	DownloadID  string            `json:"downloadId"`
	Data        map[string]string `json:"data"`
}

type Command struct {
	ID      int            `json:"id"`
	Name    string         `json:"name"`
	Status  string         `json:"status"`
	Result  string         `json:"result"`
	Started *time.Time     `json:"started"`
	Ended   *time.Time     `json:"ended"`
	Body    map[string]any `json:"body"`
}

type Notification struct {
	Name           string `json:"name"`
	Implementation string `json:"implementation"`
	Fields         []struct {
		Name  string `json:"name"`
		Value any    `json:"value"`
	} `json:"fields"`
}

func itoa(i int) string { return strconv.Itoa(i) }

func (c *Client) SeriesByTvdb(ctx context.Context, tvdbID int) (*Series, error) {
	var out []Series
	err := c.c.Do(ctx, httpx.Request{Method: http.MethodGet, Path: "/api/v3/series", Query: url.Values{"tvdbId": {itoa(tvdbID)}}}, &out)
	if err != nil || len(out) == 0 {
		return nil, err
	}
	return &out[0], nil
}

func (c *Client) MovieByTmdb(ctx context.Context, tmdbID int) (*Movie, error) {
	var out []Movie
	err := c.c.Do(ctx, httpx.Request{Method: http.MethodGet, Path: "/api/v3/movie", Query: url.Values{"tmdbId": {itoa(tmdbID)}}}, &out)
	if err != nil || len(out) == 0 {
		return nil, err
	}
	return &out[0], nil
}

func (c *Client) Episodes(ctx context.Context, seriesID int, season *int) ([]Episode, error) {
	q := url.Values{"seriesId": {itoa(seriesID)}}
	if season != nil {
		q.Set("seasonNumber", itoa(*season))
	}
	var out []Episode
	return out, c.c.Do(ctx, httpx.Request{Method: http.MethodGet, Path: "/api/v3/episode", Query: q}, &out)
}

// Queue returns the queue entries of one series or movie, with their download client state.
func (c *Client) Queue(ctx context.Context, id int) ([]QueueItem, error) {
	q := url.Values{"includeEpisode": {"true"}}
	if c.Kind == Sonarr {
		q.Set("seriesId", itoa(id))
	} else {
		q.Set("movieId", itoa(id))
	}
	var out []QueueItem
	return out, c.c.Do(ctx, httpx.Request{Method: http.MethodGet, Path: "/api/v3/queue/details", Query: q}, &out)
}

func (c *Client) History(ctx context.Context, id int) ([]HistoryItem, error) {
	path, key := "/api/v3/history/movie", "movieId"
	if c.Kind == Sonarr {
		path, key = "/api/v3/history/series", "seriesId"
	}
	var out []HistoryItem
	return out, c.c.Do(ctx, httpx.Request{Method: http.MethodGet, Path: path, Query: url.Values{key: {itoa(id)}}}, &out)
}

func (c *Client) Commands(ctx context.Context) ([]Command, error) {
	var out []Command
	return out, c.c.Do(ctx, httpx.Request{Method: http.MethodGet, Path: "/api/v3/command"}, &out)
}

// RemoveFromQueue removes a download from the client. With blocklist set, the release is
// blocklisted and the arr searches for another one.
func (c *Client) RemoveFromQueue(ctx context.Context, queueID int, blocklist bool) error {
	q := url.Values{"removeFromClient": {"true"}, "blocklist": {strconv.FormatBool(blocklist)}, "skipRedownload": {"false"}}
	return c.c.Do(ctx, httpx.Request{Method: http.MethodDelete, Path: "/api/v3/queue/" + itoa(queueID), Query: q}, nil)
}

func (c *Client) command(ctx context.Context, body map[string]any) error {
	return c.c.Do(ctx, httpx.Request{Method: http.MethodPost, Path: "/api/v3/command", Body: body}, nil)
}

func (c *Client) SearchSeason(ctx context.Context, seriesID, season int) error {
	return c.command(ctx, map[string]any{"name": "SeasonSearch", "seriesId": seriesID, "seasonNumber": season})
}

func (c *Client) SearchEpisodes(ctx context.Context, episodeIDs []int) error {
	return c.command(ctx, map[string]any{"name": "EpisodeSearch", "episodeIds": episodeIDs})
}

func (c *Client) SearchMovie(ctx context.Context, movieID int) error {
	return c.command(ctx, map[string]any{"name": "MoviesSearch", "movieIds": []int{movieID}})
}

func (c *Client) Notifications(ctx context.Context) ([]Notification, error) {
	var out []Notification
	return out, c.c.Do(ctx, httpx.Request{Method: http.MethodGet, Path: "/api/v3/notification"}, &out)
}

func (c *Client) Ping(ctx context.Context) error {
	return c.c.Do(ctx, httpx.Request{Method: http.MethodGet, Path: "/api/v3/system/status"}, nil)
}
