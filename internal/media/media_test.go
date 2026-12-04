package media

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/authz"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/arr"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/qbittorrent"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/sabnzbd"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/seerr"
	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

type fakeSeerr struct {
	results  []seerr.Result
	details  map[int]*seerr.Details
	requests map[int]*seerr.Request
	created  []seerr.NewRequest
	deleted  []int
}

func (f *fakeSeerr) Search(context.Context, string) ([]seerr.Result, error) { return f.results, nil }
func (f *fakeSeerr) TV(_ context.Context, id int) (*seerr.Details, error) { return f.details[id], nil }
func (f *fakeSeerr) Movie(_ context.Context, id int) (*seerr.Details, error) {
	return f.details[id], nil
}
func (f *fakeSeerr) CreateRequest(_ context.Context, r seerr.NewRequest) (*seerr.Request, error) {
	f.created = append(f.created, r)
	req := &seerr.Request{ID: 100 + len(f.created), Status: seerr.RequestApproved}
	f.requests[req.ID] = req
	return req, nil
}
func (f *fakeSeerr) GetRequest(_ context.Context, id int) (*seerr.Request, error) {
	if r, ok := f.requests[id]; ok {
		return r, nil
	}
	return nil, errors.New("no such request")
}
func (f *fakeSeerr) DeleteRequest(_ context.Context, id int) error {
	f.deleted = append(f.deleted, id)
	return nil
}

type fakeArr struct {
	series   *arr.Series
	movie    *arr.Movie
	episodes []arr.Episode
	queue    []arr.QueueItem
	history  []arr.HistoryItem
	commands []arr.Command
	removed  map[int]bool
	searched [][]int
	seasons  []int
}

func (f *fakeArr) SeriesByTvdb(context.Context, int) (*arr.Series, error) { return f.series, nil }
func (f *fakeArr) MovieByTmdb(context.Context, int) (*arr.Movie, error)  { return f.movie, nil }
func (f *fakeArr) Episodes(context.Context, int, *int) ([]arr.Episode, error) {
	return f.episodes, nil
}
func (f *fakeArr) Queue(context.Context, int) ([]arr.QueueItem, error)     { return f.queue, nil }
func (f *fakeArr) History(context.Context, int) ([]arr.HistoryItem, error) { return f.history, nil }
func (f *fakeArr) Commands(context.Context) ([]arr.Command, error)         { return f.commands, nil }
func (f *fakeArr) RemoveFromQueue(_ context.Context, id int, blocklist bool) error {
	if f.removed == nil {
		f.removed = map[int]bool{}
	}
	f.removed[id] = blocklist
	return nil
}
func (f *fakeArr) SearchSeason(_ context.Context, _ int, season int) error {
	f.seasons = append(f.seasons, season)
	return nil
}
func (f *fakeArr) SearchEpisodes(_ context.Context, ids []int) error {
	f.searched = append(f.searched, ids)
	return nil
}
func (f *fakeArr) SearchMovie(context.Context, int) error { return nil }

type fakeQBit struct{ t *qbittorrent.Torrent }

func (f fakeQBit) Torrent(context.Context, string) (*qbittorrent.Torrent, error) { return f.t, nil }

type fakeSAB struct{}

func (fakeSAB) Job(context.Context, string) (*sabnzbd.Slot, bool, error) { return nil, false, nil }

var now = time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC)

func newService() (*Service, *fakeSeerr, *fakeArr, *fakeArr) {
	sr := &fakeSeerr{details: map[int]*seerr.Details{}, requests: map[int]*seerr.Request{}}
	son, rad := &fakeArr{}, &fakeArr{}
	return &Service{Seerr: sr, Sonarr: son, Radarr: rad, QBit: fakeQBit{}, SAB: fakeSAB{}, Store: store.NewMem(),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return now }}, sr, son, rad
}

func season(n int, monitored bool, files, eps int) arr.Season {
	return arr.Season{SeasonNumber: n, Monitored: monitored, Statistics: arr.Statistics{EpisodeFileCount: files, EpisodeCount: eps}}
}

func TestTrace(t *testing.T) {
	ended := now.Add(-2 * time.Hour)
	eta := now.Add(20 * time.Minute)
	tv := store.Request{Kind: store.TV, TvdbID: 331753, Seasons: []int{1}, SeerrRequestID: 7}
	for _, tc := range []struct {
		name   string
		status seerr.RequestStatus
		setup  func(son *fakeArr, svc *Service)
		stage  store.Stage
		detail string
	}{
		{"pending approval", seerr.RequestPending, nil, store.StageAwaitApproval, "approval"},
		{"declined", seerr.RequestDeclined, nil, store.StageDeclined, "Declined"},
		{"not in sonarr yet", seerr.RequestApproved, nil, store.StageNotInArr, "Sonarr does not have it"},
		{"unmonitored season", seerr.RequestApproved, func(son *fakeArr, _ *Service) {
			son.series = &arr.Series{ID: 3, Seasons: []arr.Season{season(1, false, 0, 51)}}
		}, store.StageUnmonitored, "Season 1 is not monitored"},
		{"available", seerr.RequestApproved, func(son *fakeArr, _ *Service) {
			son.series = &arr.Series{ID: 3, Seasons: []arr.Season{season(1, true, 51, 51), season(2, true, 0, 30)}}
		}, store.StageAvailable, "In the library"},
		{"no release found", seerr.RequestApproved, func(son *fakeArr, _ *Service) {
			son.series = &arr.Series{ID: 3, Seasons: []arr.Season{season(1, true, 0, 51)}}
			son.commands = []arr.Command{{Name: "SeasonSearch", Status: "completed", Ended: &ended, Body: map[string]any{"seriesId": 3.0}}}
		}, store.StageNoRelease, "no release matched"},
		{"searching now", seerr.RequestApproved, func(son *fakeArr, _ *Service) {
			son.series = &arr.Series{ID: 3, Seasons: []arr.Season{season(1, true, 0, 51)}}
			son.commands = []arr.Command{{Name: "SeriesSearch", Status: "started", Body: map[string]any{"seriesId": 3.0}}}
		}, store.StageSearching, "Searching indexers"},
		{"downloading", seerr.RequestApproved, func(son *fakeArr, _ *Service) {
			son.series = &arr.Series{ID: 3, Seasons: []arr.Season{season(1, true, 10, 51)}}
			son.queue = []arr.QueueItem{
				{ID: 1, Episode: &arr.Episode{SeasonNumber: 1}, Size: 100, Sizeleft: 50, Protocol: "usenet", DownloadClient: "SABnzbd", EstimatedCompletion: &eta},
				{ID: 2, Episode: &arr.Episode{SeasonNumber: 1}, Size: 100, Sizeleft: 64, Protocol: "usenet", DownloadClient: "SABnzbd"},
				{ID: 3, Episode: &arr.Episode{SeasonNumber: 2}, Size: 1000, Sizeleft: 1000, Protocol: "usenet"},
			}
		}, store.StageDownloading, "2 item(s) downloading"},
		{"stalled torrent", seerr.RequestApproved, func(son *fakeArr, svc *Service) {
			son.series = &arr.Series{ID: 3, Seasons: []arr.Season{season(1, true, 0, 51)}}
			son.queue = []arr.QueueItem{{ID: 1, Episode: &arr.Episode{SeasonNumber: 1}, Size: 100, Sizeleft: 100, Protocol: "torrent", DownloadClient: "qBittorrent", DownloadID: "ABC"}}
			svc.QBit = fakeQBit{&qbittorrent.Torrent{State: "stalledDL", NumSeeds: 0}}
		}, store.StageStalled, "Stalled in qBittorrent (0 seeds)"},
		{"import blocked", seerr.RequestApproved, func(son *fakeArr, _ *Service) {
			son.series = &arr.Series{ID: 3, Seasons: []arr.Season{season(1, true, 0, 51)}}
			son.queue = []arr.QueueItem{{ID: 1, Episode: &arr.Episode{SeasonNumber: 1}, TrackedDownloadState: "importBlocked",
				StatusMessages: []arr.StatusMessage{{Title: "x", Messages: []string{"Episode file already imported"}}}}}
		}, store.StageImportBlocked, "Episode file already imported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, sr, son, _ := newService()
			sr.requests[7] = &seerr.Request{ID: 7, Status: tc.status}
			if tc.setup != nil {
				tc.setup(son, svc)
			}
			rep, err := svc.Trace(context.Background(), tv)
			if err != nil {
				t.Fatal(err)
			}
			if rep.Stage != tc.stage || !strings.Contains(rep.Detail, tc.detail) {
				t.Errorf("got %s %q, want %s containing %q", rep.Stage, rep.Detail, tc.stage, tc.detail)
			}
		})
	}
}

func TestDownloadProgressAndETA(t *testing.T) {
	svc, sr, son, _ := newService()
	sr.requests[7] = &seerr.Request{ID: 7, Status: seerr.RequestApproved}
	eta := now.Add(20 * time.Minute)
	son.series = &arr.Series{ID: 3, Seasons: []arr.Season{season(1, true, 0, 2)}}
	son.queue = []arr.QueueItem{{ID: 1, Episode: &arr.Episode{SeasonNumber: 1}, Size: 200, Sizeleft: 114, Protocol: "usenet", EstimatedCompletion: &eta}}
	rep, _ := svc.Trace(context.Background(), store.Request{Kind: store.TV, Seasons: []int{1}, SeerrRequestID: 7})
	if rep.Progress == nil || int(*rep.Progress) != 43 || rep.ETA == nil || !rep.ETA.Equal(eta) || rep.App != "SABnzbd" {
		t.Errorf("report = %+v", rep)
	}
}

func TestMovieTrace(t *testing.T) {
	svc, sr, _, rad := newService()
	sr.requests[1] = &seerr.Request{ID: 1, Status: seerr.RequestApproved}
	rad.movie = &arr.Movie{ID: 9, Monitored: true, IsAvailable: false}
	rep, _ := svc.Trace(context.Background(), store.Request{Kind: store.Movie, SeerrRequestID: 1})
	if rep.Stage != store.StageSearching || !strings.Contains(rep.Detail, "Not released yet") {
		t.Errorf("unreleased: %+v", rep)
	}
	rad.movie.HasFile = true
	rep, _ = svc.Trace(context.Background(), store.Request{Kind: store.Movie, SeerrRequestID: 1})
	if rep.Stage != store.StageAvailable {
		t.Errorf("with file: %+v", rep)
	}
}

func TestRequestAsLinkedUser(t *testing.T) {
	svc, sr, _, _ := newService()
	sr.details[73223] = &seerr.Details{Name: "Black Clover", FirstAirDate: "2017-10-03",
		Seasons:     []seerr.SeasonInfo{{SeasonNumber: 0}, {SeasonNumber: 1}, {SeasonNumber: 2}, {SeasonNumber: 3}},
		ExternalIDs: struct {
			TvdbID int `json:"tvdbId"`
		}{331753}}
	ctx := context.Background()
	unlinked := authz.Caller{DiscordID: "u", Tier: authz.Friend}
	var ue *UserError
	if _, err := svc.Request(ctx, unlinked, 73223, store.TV, Seasons{Which: "first"}); !errors.As(err, &ue) {
		t.Fatalf("unlinked user: err = %v", err)
	}
	linked := authz.Caller{DiscordID: "u", Tier: authz.Friend, SeerrUserID: 12}
	r, err := svc.Request(ctx, linked, 73223, store.TV, Seasons{Which: "first"})
	if err != nil {
		t.Fatal(err)
	}
	if len(sr.created) != 1 || sr.created[0].UserID != 12 || sr.created[0].TvdbID != 331753 {
		t.Fatalf("seerr request = %+v", sr.created)
	}
	if got := sr.created[0].Seasons.([]int); len(got) != 1 || got[0] != 1 {
		t.Errorf("seasons = %v, want [1] (specials excluded)", got)
	}
	if r.Title != "Black Clover" || r.Year != "2017" || r.Stage != store.StageSearching || r.SeerrRequestID == 0 {
		t.Errorf("request = %+v", r)
	}
	again, _ := svc.Request(ctx, linked, 73223, store.TV, Seasons{Which: "first"})
	if again.ID != r.ID || len(sr.created) != 1 {
		t.Error("duplicate request sent to Seerr")
	}
	if _, err := svc.Request(ctx, linked, 73223, store.TV, Seasons{Which: "list", List: []int{9}}); !errors.As(err, &ue) {
		t.Errorf("season 9: err = %v", err)
	}
	all, _ := svc.Request(ctx, linked, 73223, store.TV, Seasons{Which: "all"})
	if len(all.Seasons) != 3 {
		t.Errorf("all seasons = %v", all.Seasons)
	}
}

func TestAnimeSearchIsBatched(t *testing.T) {
	svc, _, son, _ := newService()
	son.series = &arr.Series{ID: 3, SeriesType: "anime"}
	for i := 1; i <= 12; i++ {
		son.episodes = append(son.episodes, arr.Episode{ID: i, Monitored: true, HasFile: i <= 1})
	}
	ctx := context.Background()
	r := store.Request{Kind: store.TV, Seasons: []int{1}}
	svc.Store.CreateRequest(ctx, &r)
	if _, err := svc.SearchAgain(ctx, r); err != nil {
		t.Fatal(err)
	}
	if len(son.searched) != 0 {
		t.Fatal("searches must go through the batching job")
	}
	mem := svc.Store.(*store.Mem)
	for i := 0; i < 10; i++ {
		jobs := mem.PendingJobs()
		if len(jobs) == 0 {
			break
		}
		res := svc.SearchBatches(ctx, jobs[0])
		if res.Done {
			mem.FinishJob(ctx, jobs[0].ID)
		} else {
			mem.RescheduleJob(ctx, jobs[0].ID, res.RunAfter, res.Payload, "")
		}
	}
	if len(son.searched) != 3 || len(son.searched[0]) != 5 || len(son.searched[2]) != 1 {
		t.Errorf("batches = %v", son.searched)
	}
	son.commands = []arr.Command{{Name: "EpisodeSearch", Status: "started"}}
	var ue *UserError
	if _, err := svc.SearchAgain(ctx, r); !errors.As(err, &ue) {
		t.Errorf("second search while one runs: err = %v", err)
	}
}

func TestCancelRemovesDownloadsAndRequest(t *testing.T) {
	svc, sr, son, _ := newService()
	sr.requests[7] = &seerr.Request{ID: 7, Status: seerr.RequestApproved}
	son.series = &arr.Series{ID: 3, Seasons: []arr.Season{season(1, true, 0, 2)}}
	son.queue = []arr.QueueItem{{ID: 41, Episode: &arr.Episode{SeasonNumber: 1}, Size: 1, Sizeleft: 1}}
	ctx := context.Background()
	r := store.Request{Kind: store.TV, Seasons: []int{1}, SeerrRequestID: 7}
	svc.Store.CreateRequest(ctx, &r)
	if err := svc.Cancel(ctx, r); err != nil {
		t.Fatal(err)
	}
	if blocklisted, ok := son.removed[41]; !ok || blocklisted {
		t.Errorf("removed = %v", son.removed)
	}
	if len(sr.deleted) != 1 {
		t.Error("seerr request not deleted")
	}
	if got, _ := svc.Store.GetRequest(ctx, r.ID); got.Stage != store.StageCancelled {
		t.Errorf("stage = %s", got.Stage)
	}
}
