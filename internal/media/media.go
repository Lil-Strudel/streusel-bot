// Package media handles TV and movie requests: searching and requesting through Seerr as
// the requester's own Seerr user, and following each request through Sonarr or Radarr to the
// download client.
package media

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/authz"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/arr"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/qbittorrent"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/sabnzbd"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/seerr"
	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

type Seerr interface {
	Search(ctx context.Context, query string) ([]seerr.Result, error)
	TV(ctx context.Context, tmdbID int) (*seerr.Details, error)
	Movie(ctx context.Context, tmdbID int) (*seerr.Details, error)
	CreateRequest(ctx context.Context, r seerr.NewRequest) (*seerr.Request, error)
	GetRequest(ctx context.Context, id int) (*seerr.Request, error)
	DeleteRequest(ctx context.Context, id int) error
}

type Arr interface {
	SeriesByTvdb(ctx context.Context, tvdbID int) (*arr.Series, error)
	MovieByTmdb(ctx context.Context, tmdbID int) (*arr.Movie, error)
	Episodes(ctx context.Context, seriesID int, season *int) ([]arr.Episode, error)
	Queue(ctx context.Context, id int) ([]arr.QueueItem, error)
	History(ctx context.Context, id int) ([]arr.HistoryItem, error)
	Commands(ctx context.Context) ([]arr.Command, error)
	RemoveFromQueue(ctx context.Context, queueID int, blocklist bool) error
	SearchSeason(ctx context.Context, seriesID, season int) error
	SearchEpisodes(ctx context.Context, episodeIDs []int) error
	SearchMovie(ctx context.Context, movieID int) error
}

type QBittorrent interface {
	Torrent(ctx context.Context, hash string) (*qbittorrent.Torrent, error)
}

type SABnzbd interface {
	Job(ctx context.Context, nzoID string) (*sabnzbd.Slot, bool, error)
}

type Service struct {
	Seerr  Seerr
	Sonarr Arr
	Radarr Arr
	QBit   QBittorrent
	SAB    SABnzbd
	Store  store.Store
	Notify func(ctx context.Context, r store.Request)
	Log    *slog.Logger
	Now    func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

// Candidate is one search result.
type Candidate struct {
	TmdbID    int
	Kind      store.Kind
	Title     string
	Year      string
	PosterURL string
	Overview  string
	Library   string
}

func libraryState(mi *seerr.MediaInfo) string {
	if mi == nil {
		return ""
	}
	switch mi.Status {
	case seerr.MediaAvailable:
		return "in the library"
	case seerr.MediaPartiallyAvailable:
		return "partly in the library"
	case seerr.MediaProcessing:
		return "being downloaded"
	case seerr.MediaPending:
		return "requested, waiting for approval"
	}
	return ""
}

// Search returns up to five TV shows or movies. kind is "tv", "movie" or "any".
func (s *Service) Search(ctx context.Context, query, kind string, year string) ([]Candidate, error) {
	results, err := s.Seerr.Search(ctx, query)
	if err != nil {
		return nil, err
	}
	var out []Candidate
	for _, r := range results {
		if kind != "any" && kind != "" && r.MediaType != kind {
			continue
		}
		if year != "" && r.Year() != year {
			continue
		}
		out = append(out, Candidate{
			TmdbID: r.ID, Kind: store.Kind(r.MediaType), Title: r.DisplayTitle(), Year: r.Year(),
			PosterURL: seerr.PosterURL(r.PosterPath), Overview: r.Overview, Library: libraryState(r.MediaInfo),
		})
		if len(out) == 5 {
			break
		}
	}
	return out, nil
}

// UserError is a refusal to explain to the user as is.
type UserError struct{ Msg string }

func (e *UserError) Error() string { return e.Msg }

// Seasons says which seasons of a show to request: "first", "latest", "all", or a list.
type Seasons struct {
	Which string
	List  []int
}

func resolveSeasons(d *seerr.Details, want Seasons) ([]int, error) {
	var have []int
	for _, s := range d.Seasons {
		if s.SeasonNumber > 0 {
			have = append(have, s.SeasonNumber)
		}
	}
	slices.Sort(have)
	if len(have) == 0 {
		return nil, &UserError{"Seerr lists no seasons for that show yet"}
	}
	switch want.Which {
	case "", "first":
		return have[:1], nil
	case "latest":
		return have[len(have)-1:], nil
	case "all":
		return have, nil
	case "list":
		for _, n := range want.List {
			if !slices.Contains(have, n) {
				return nil, &UserError{fmt.Sprintf("there is no season %d; seasons are %s", n, joinInts(have))}
			}
		}
		out := slices.Clone(want.List)
		slices.Sort(out)
		return slices.Compact(out), nil
	}
	return nil, &UserError{"unknown season choice " + want.Which}
}

func joinInts(ns []int) string {
	s := ""
	for i, n := range ns {
		if i > 0 {
			s += ", "
		}
		s += strconv.Itoa(n)
	}
	return s
}

// ReconcileKind is the job that follows a TV or movie request until it is done.
const ReconcileKind = "reconcile"

// Request asks Seerr for a title as the caller's own Seerr user, so Seerr's auto-approve
// setting and quota for that user decide what happens next.
func callerThread(c authz.Caller) store.Thread {
	return store.Thread{ChannelID: c.ThreadParentID, ThreadID: c.ThreadID}
}

func (s *Service) Request(ctx context.Context, c authz.Caller, tmdbID int, kind store.Kind, want Seasons) (store.Request, error) {
	if c.SeerrUserID == 0 {
		return store.Request{}, &UserError{"Link your Seerr account first: set your Discord ID in Seerr (Settings → Notifications → Discord), then run /link."}
	}
	var d *seerr.Details
	var err error
	switch kind {
	case store.TV:
		d, err = s.Seerr.TV(ctx, tmdbID)
	case store.Movie:
		d, err = s.Seerr.Movie(ctx, tmdbID)
	default:
		return store.Request{}, &UserError{"kind must be tv or movie"}
	}
	if err != nil {
		return store.Request{}, err
	}
	if d.MediaInfo != nil && d.MediaInfo.Status == seerr.MediaAvailable {
		return store.Request{}, &UserError{fmt.Sprintf("%s is already in the library.", d.DisplayTitle())}
	}
	r := store.Request{Kind: kind, RequesterID: c.DiscordID, Title: d.DisplayTitle(), Year: yearOf(d), TmdbID: tmdbID,
		TvdbID: d.ExternalIDs.TvdbID, PosterURL: seerr.PosterURL(d.PosterPath), App: "Seerr", Thread: callerThread(c)}
	nr := seerr.NewRequest{MediaType: string(kind), MediaID: tmdbID, UserID: c.SeerrUserID}
	if kind == store.TV {
		if r.Seasons, err = resolveSeasons(d, want); err != nil {
			return store.Request{}, err
		}
		nr.Seasons, nr.TvdbID = r.Seasons, d.ExternalIDs.TvdbID
	}
	if existing := s.openDuplicate(ctx, c.DiscordID, r); existing != nil {
		return *existing, nil
	}
	sr, err := s.Seerr.CreateRequest(ctx, nr)
	if err != nil {
		return store.Request{}, err
	}
	r.SeerrRequestID = sr.ID
	r.Stage, r.Detail = stageForRequest(sr.Status)
	if err := s.Store.CreateRequest(ctx, &r); err != nil {
		return store.Request{}, err
	}
	if _, err := s.Store.EnqueueJob(ctx, store.Job{Kind: ReconcileKind, RequestID: r.ID, RunAfter: s.now().Add(20 * time.Second)}); err != nil {
		return store.Request{}, err
	}
	s.notify(ctx, r)
	return r, nil
}

func yearOf(d *seerr.Details) string {
	for _, date := range []string{d.ReleaseDate, d.FirstAirDate} {
		if len(date) >= 4 {
			return date[:4]
		}
	}
	return ""
}

func (s *Service) openDuplicate(ctx context.Context, user string, r store.Request) *store.Request {
	open, err := s.Store.FindRequests(ctx, store.RequestFilter{Kind: r.Kind, TmdbID: r.TmdbID})
	if err != nil {
		return nil
	}
	for _, o := range open {
		if o.RequesterID == user && !o.Stage.Done() && slices.Equal(o.Seasons, r.Seasons) {
			return &o
		}
	}
	return nil
}

func stageForRequest(st seerr.RequestStatus) (store.Stage, string) {
	switch st {
	case seerr.RequestPending:
		return store.StageAwaitApproval, "Waiting for approval in Seerr"
	case seerr.RequestDeclined:
		return store.StageDeclined, "Declined in Seerr"
	case seerr.RequestFailed:
		return store.StageFailed, "Seerr could not send it to Sonarr/Radarr"
	}
	return store.StageSearching, "Approved, looking for a release"
}

func (s *Service) notify(ctx context.Context, r store.Request) {
	if s.Notify != nil {
		s.Notify(ctx, r)
	}
}

func (s *Service) arrFor(k store.Kind) Arr {
	if k == store.Movie {
		return s.Radarr
	}
	return s.Sonarr
}

var errNoArr = errors.New("not in the arr")
