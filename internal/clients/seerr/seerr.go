// Package seerr calls Seerr. Seerr has a single global API key, so Streusel signs in as its
// own local user instead: disabling that user revokes the bot without touching anything else.
package seerr

import (
	"context"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/clients/httpx"
)

var routes = []httpx.Route{
	{Method: http.MethodPost, Path: "/api/v1/auth/local"},
	{Method: http.MethodGet, Path: "/api/v1/auth/me"},
	{Method: http.MethodGet, Path: "/api/v1/search"},
	{Method: http.MethodGet, Path: "/api/v1/tv/{}"},
	{Method: http.MethodGet, Path: "/api/v1/movie/{}"},
	{Method: http.MethodGet, Path: "/api/v1/user"},
	{Method: http.MethodGet, Path: "/api/v1/user/{}/settings/notifications"},
	{Method: http.MethodGet, Path: "/api/v1/request"},
	{Method: http.MethodGet, Path: "/api/v1/request/{}"},
	{Method: http.MethodPost, Path: "/api/v1/request"},
	{Method: http.MethodDelete, Path: "/api/v1/request/{}"},
}

type Client struct {
	c        *httpx.Client
	email    string
	password string

	mu       sync.Mutex
	loggedIn bool
}

func New(base, email, password string, observe httpx.Observer) (*Client, error) {
	jar, _ := cookiejar.New(nil)
	c, err := httpx.New("seerr", base, routes, &http.Client{Timeout: 30 * time.Second, Jar: jar})
	if err != nil {
		return nil, err
	}
	c.Observe = observe
	return &Client{c: c, email: email, password: password}, nil
}

func (c *Client) login(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loggedIn {
		return nil
	}
	body := map[string]string{"email": c.email, "password": c.password}
	if err := c.c.Do(ctx, httpx.Request{Method: http.MethodPost, Path: "/api/v1/auth/local", Body: body}, nil); err != nil {
		return fmt.Errorf("seerr login: %w", err)
	}
	c.loggedIn = true
	return nil
}

// do signs in when needed, and once more if the session expired.
func (c *Client) do(ctx context.Context, r httpx.Request, out any) error {
	if err := c.login(ctx); err != nil {
		return err
	}
	err := c.c.Do(ctx, r, out)
	if httpx.IsStatus(err, http.StatusUnauthorized) || httpx.IsStatus(err, http.StatusForbidden) {
		c.mu.Lock()
		c.loggedIn = false
		c.mu.Unlock()
		if err := c.login(ctx); err != nil {
			return err
		}
		err = c.c.Do(ctx, r, out)
	}
	return err
}

// MediaStatus is Seerr's availability of a title.
type MediaStatus int

const (
	MediaUnknown            MediaStatus = 1
	MediaPending            MediaStatus = 2
	MediaProcessing         MediaStatus = 3
	MediaPartiallyAvailable MediaStatus = 4
	MediaAvailable          MediaStatus = 5
)

// RequestStatus is the approval state of a request.
type RequestStatus int

const (
	RequestPending   RequestStatus = 1
	RequestApproved  RequestStatus = 2
	RequestDeclined  RequestStatus = 3
	RequestFailed    RequestStatus = 4
	RequestCompleted RequestStatus = 5
)

type MediaInfo struct {
	ID       int         `json:"id"`
	TmdbID   int         `json:"tmdbId"`
	TvdbID   int         `json:"tvdbId"`
	Status   MediaStatus `json:"status"`
	Requests []Request   `json:"requests"`
}

type Result struct {
	ID           int        `json:"id"`
	MediaType    string     `json:"mediaType"`
	Title        string     `json:"title"`
	Name         string     `json:"name"`
	ReleaseDate  string     `json:"releaseDate"`
	FirstAirDate string     `json:"firstAirDate"`
	PosterPath   string     `json:"posterPath"`
	Overview     string     `json:"overview"`
	MediaInfo    *MediaInfo `json:"mediaInfo"`
}

func (r Result) DisplayTitle() string {
	if r.Title != "" {
		return r.Title
	}
	return r.Name
}

func (r Result) Year() string {
	d := r.ReleaseDate
	if d == "" {
		d = r.FirstAirDate
	}
	if len(d) >= 4 {
		return d[:4]
	}
	return ""
}

// PosterURL is the TMDB image Discord fetches itself.
func PosterURL(path string) string {
	if path == "" {
		return ""
	}
	return "https://image.tmdb.org/t/p/w342" + path
}

func (c *Client) Search(ctx context.Context, query string) ([]Result, error) {
	var out struct {
		Results []Result `json:"results"`
	}
	q := url.Values{"query": {query}, "page": {"1"}}
	err := c.do(ctx, httpx.Request{Method: http.MethodGet, Path: "/api/v1/search", Query: q}, &out)
	var media []Result
	for _, r := range out.Results {
		if r.MediaType == "tv" || r.MediaType == "movie" {
			media = append(media, r)
		}
	}
	return media, err
}

type SeasonInfo struct {
	SeasonNumber int    `json:"seasonNumber"`
	Name         string `json:"name"`
	EpisodeCount int    `json:"episodeCount"`
	AirDate      string `json:"airDate"`
}

type Details struct {
	ID           int          `json:"id"`
	Title        string       `json:"title"`
	Name         string       `json:"name"`
	ReleaseDate  string       `json:"releaseDate"`
	FirstAirDate string       `json:"firstAirDate"`
	PosterPath   string       `json:"posterPath"`
	Overview     string       `json:"overview"`
	Seasons      []SeasonInfo `json:"seasons"`
	ExternalIDs  struct {
		TvdbID int `json:"tvdbId"`
	} `json:"externalIds"`
	MediaInfo *MediaInfo `json:"mediaInfo"`
}

func (d Details) DisplayTitle() string {
	if d.Title != "" {
		return d.Title
	}
	return d.Name
}

func (c *Client) TV(ctx context.Context, tmdbID int) (*Details, error) {
	var out Details
	return &out, c.do(ctx, httpx.Request{Method: http.MethodGet, Path: "/api/v1/tv/" + strconv.Itoa(tmdbID)}, &out)
}

func (c *Client) Movie(ctx context.Context, tmdbID int) (*Details, error) {
	var out Details
	return &out, c.do(ctx, httpx.Request{Method: http.MethodGet, Path: "/api/v1/movie/" + strconv.Itoa(tmdbID)}, &out)
}

type User struct {
	ID             int    `json:"id"`
	DisplayName    string `json:"displayName"`
	Email          string `json:"email"`
	JellyfinUserID string `json:"jellyfinUserId"`
}

func (c *Client) Users(ctx context.Context) ([]User, error) {
	var out struct {
		Results []User `json:"results"`
	}
	q := url.Values{"take": {"200"}, "skip": {"0"}}
	return out.Results, c.do(ctx, httpx.Request{Method: http.MethodGet, Path: "/api/v1/user", Query: q}, &out)
}

// DiscordID is the Discord user ID a Seerr user set in their own notification settings.
func (c *Client) DiscordID(ctx context.Context, userID int) (string, error) {
	var out struct {
		DiscordID string `json:"discordId"`
	}
	err := c.do(ctx, httpx.Request{Method: http.MethodGet, Path: "/api/v1/user/" + strconv.Itoa(userID) + "/settings/notifications"}, &out)
	return out.DiscordID, err
}

type Request struct {
	ID          int           `json:"id"`
	Status      RequestStatus `json:"status"`
	Type        string        `json:"type"`
	Media       *MediaInfo    `json:"media"`
	RequestedBy *User         `json:"requestedBy"`
	Seasons     []struct {
		SeasonNumber int `json:"seasonNumber"`
	} `json:"seasons"`
	CreatedAt time.Time `json:"createdAt"`
}

// NewRequest asks Seerr for a title on behalf of userID, so that user's own auto-approve
// setting and quota apply.
type NewRequest struct {
	MediaType string `json:"mediaType"`
	MediaID   int    `json:"mediaId"`
	TvdbID    int    `json:"tvdbId,omitempty"`
	Seasons   any    `json:"seasons,omitempty"`
	UserID    int    `json:"userId,omitempty"`
}

func (c *Client) CreateRequest(ctx context.Context, r NewRequest) (*Request, error) {
	var out Request
	return &out, c.do(ctx, httpx.Request{Method: http.MethodPost, Path: "/api/v1/request", Body: r}, &out)
}

func (c *Client) GetRequest(ctx context.Context, id int) (*Request, error) {
	var out Request
	return &out, c.do(ctx, httpx.Request{Method: http.MethodGet, Path: "/api/v1/request/" + strconv.Itoa(id)}, &out)
}

func (c *Client) DeleteRequest(ctx context.Context, id int) error {
	return c.do(ctx, httpx.Request{Method: http.MethodDelete, Path: "/api/v1/request/" + strconv.Itoa(id)}, nil)
}

func (c *Client) Ping(ctx context.Context) error {
	return c.do(ctx, httpx.Request{Method: http.MethodGet, Path: "/api/v1/auth/me"}, nil)
}
