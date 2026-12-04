package media

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/clients/arr"
	"github.com/Lil-Strudel/streusel-bot/internal/clients/seerr"
	"github.com/Lil-Strudel/streusel-bot/internal/jobs"
	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

// Report is where one request is and why.
type Report struct {
	Stage    store.Stage
	Detail   string
	App      string
	Progress *float64
	ETA      *time.Time
	// ArrID is the series or movie id in Sonarr or Radarr, once it exists there.
	ArrID int
}

func pct(f float64) *float64 { return &f }

// Trace follows one TV or movie request from Seerr through Sonarr or Radarr to the
// download client and says where it is, or where it is stuck.
func (s *Service) Trace(ctx context.Context, r store.Request) (Report, error) {
	if r.SeerrRequestID != 0 {
		sr, err := s.Seerr.GetRequest(ctx, r.SeerrRequestID)
		if err != nil {
			return Report{}, fmt.Errorf("seerr: %w", err)
		}
		switch sr.Status {
		case seerr.RequestPending:
			return Report{Stage: store.StageAwaitApproval, App: "Seerr", Detail: "Waiting for approval in Seerr"}, nil
		case seerr.RequestDeclined:
			return Report{Stage: store.StageDeclined, App: "Seerr", Detail: "Declined in Seerr"}, nil
		case seerr.RequestFailed:
			return Report{Stage: store.StageFailed, App: "Seerr", Detail: "Seerr could not send it to Sonarr/Radarr"}, nil
		}
	}
	if r.Kind == store.Movie {
		return s.traceMovie(ctx, r)
	}
	return s.traceSeries(ctx, r)
}

func (s *Service) traceSeries(ctx context.Context, r store.Request) (Report, error) {
	series, err := s.Sonarr.SeriesByTvdb(ctx, r.TvdbID)
	if err != nil {
		return Report{}, fmt.Errorf("sonarr: %w", err)
	}
	if series == nil {
		return Report{Stage: store.StageNotInArr, App: "Seerr", Detail: "Approved, but Sonarr does not have it yet"}, nil
	}
	rep := Report{App: "Sonarr", ArrID: series.ID}
	complete, missing, unmonitored := true, 0, []int{}
	for _, want := range r.Seasons {
		idx := slices.IndexFunc(series.Seasons, func(s arr.Season) bool { return s.SeasonNumber == want })
		if idx < 0 {
			complete = false
			continue
		}
		season := series.Seasons[idx]
		if !season.Monitored {
			unmonitored = append(unmonitored, want)
		}
		st := season.Statistics
		if st.EpisodeCount == 0 || st.EpisodeFileCount < st.EpisodeCount {
			complete = false
			missing += max(0, st.EpisodeCount-st.EpisodeFileCount)
		}
	}
	if complete && len(r.Seasons) > 0 {
		rep.Stage, rep.Detail, rep.App, rep.Progress = store.StageAvailable, "In the library", "Jellyfin", pct(100)
		return rep, nil
	}
	if len(unmonitored) > 0 {
		rep.Stage, rep.Detail = store.StageUnmonitored, fmt.Sprintf("Season %s is not monitored in Sonarr", joinInts(unmonitored))
		return rep, nil
	}
	queue, err := s.Sonarr.Queue(ctx, series.ID)
	if err != nil {
		return Report{}, fmt.Errorf("sonarr queue: %w", err)
	}
	var mine []arr.QueueItem
	for _, q := range queue {
		season := -1
		if q.Episode != nil {
			season = q.Episode.SeasonNumber
		} else if q.SeasonNumber != nil {
			season = *q.SeasonNumber
		}
		if season < 0 || slices.Contains(r.Seasons, season) {
			mine = append(mine, q)
		}
	}
	if len(mine) > 0 {
		return s.fromQueue(ctx, rep, mine), nil
	}
	return s.idle(ctx, s.Sonarr, rep, series.ID, missing, func(c arr.Command) bool {
		return idIn(c.Body["seriesId"], series.ID) || strings.Contains(c.Name, "Missing")
	}), nil
}

func (s *Service) traceMovie(ctx context.Context, r store.Request) (Report, error) {
	movie, err := s.Radarr.MovieByTmdb(ctx, r.TmdbID)
	if err != nil {
		return Report{}, fmt.Errorf("radarr: %w", err)
	}
	if movie == nil {
		return Report{Stage: store.StageNotInArr, App: "Seerr", Detail: "Approved, but Radarr does not have it yet"}, nil
	}
	rep := Report{App: "Radarr", ArrID: movie.ID}
	if movie.HasFile {
		rep.Stage, rep.Detail, rep.App, rep.Progress = store.StageAvailable, "In the library", "Jellyfin", pct(100)
		return rep, nil
	}
	if !movie.Monitored {
		rep.Stage, rep.Detail = store.StageUnmonitored, "Not monitored in Radarr"
		return rep, nil
	}
	queue, err := s.Radarr.Queue(ctx, movie.ID)
	if err != nil {
		return Report{}, fmt.Errorf("radarr queue: %w", err)
	}
	if len(queue) > 0 {
		return s.fromQueue(ctx, rep, queue), nil
	}
	if !movie.IsAvailable {
		rep.Stage, rep.Detail = store.StageSearching, "Not released yet; Radarr will grab it when it is"
		return rep, nil
	}
	return s.idle(ctx, s.Radarr, rep, movie.ID, 1, func(c arr.Command) bool {
		return idIn(c.Body["movieIds"], movie.ID) || strings.Contains(c.Name, "Missing")
	}), nil
}

func idIn(v any, id int) bool {
	switch x := v.(type) {
	case float64:
		return int(x) == id
	case []any:
		for _, e := range x {
			if f, ok := e.(float64); ok && int(f) == id {
				return true
			}
		}
	}
	return false
}

// fromQueue summarises the download of one title, which may be many episodes.
func (s *Service) fromQueue(ctx context.Context, rep Report, items []arr.QueueItem) Report {
	var size, left float64
	var eta *time.Time
	for _, q := range items {
		size += q.Size
		left += q.Sizeleft
		if q.EstimatedCompletion != nil && (eta == nil || q.EstimatedCompletion.After(*eta)) {
			eta = q.EstimatedCompletion
		}
	}
	if size > 0 {
		rep.Progress = pct(100 * (1 - left/size))
	}
	rep.ETA = eta
	arrApp := rep.App
	first := items[0]
	rep.App = first.DownloadClient
	if rep.App == "" {
		rep.App = map[string]string{"torrent": "qBittorrent", "usenet": "SABnzbd"}[first.Protocol]
	}
	for _, q := range items {
		switch q.TrackedDownloadState {
		case "importBlocked", "importPending", "failedPending":
			rep.Stage, rep.App = store.StageImportBlocked, arrApp
			rep.Detail = "Downloaded but not imported: " + messages(q)
			return rep
		}
		if q.Status == "failed" || q.TrackedDownloadStatus == "error" {
			rep.Stage, rep.Detail = store.StageFailed, "Download failed: "+orStr(q.ErrorMessage, messages(q))
			return rep
		}
	}
	rep.Stage = store.StageDownloading
	rep.Detail = fmt.Sprintf("%d item(s) downloading", len(items))
	if len(items) == 1 {
		rep.Detail = "Downloading " + first.Title
	}
	// The queue's own status lags; ask the client whether the download is actually moving.
	switch {
	case first.Protocol == "torrent" && s.QBit != nil && first.DownloadID != "":
		if t, err := s.QBit.Torrent(ctx, first.DownloadID); err == nil && t != nil {
			rep.Progress = pct(t.Progress * 100)
			if t.Stalled() {
				rep.Stage = store.StageStalled
				rep.Detail = fmt.Sprintf("Stalled in qBittorrent (%d seeds)", t.NumSeeds)
			}
			if t.ETA > 0 && t.ETA < 8640000 {
				e := s.now().Add(time.Duration(t.ETA) * time.Second)
				rep.ETA = &e
			}
		}
	case first.Protocol == "usenet" && s.SAB != nil && first.DownloadID != "":
		if slot, _, err := s.SAB.Job(ctx, first.DownloadID); err == nil && slot != nil {
			if slot.FailMessage != "" {
				rep.Stage, rep.Detail = store.StageFailed, "SABnzbd: "+slot.FailMessage
			} else if slot.Status != "" && slot.Status != "Downloading" {
				rep.Detail = "SABnzbd: " + slot.Status
			}
		}
	}
	return rep
}

func messages(q arr.QueueItem) string {
	var out []string
	for _, m := range q.StatusMessages {
		out = append(out, m.Messages...)
		if len(m.Messages) == 0 && m.Title != "" {
			out = append(out, m.Title)
		}
	}
	if len(out) == 0 {
		return orStr(q.ErrorMessage, "no reason given")
	}
	return strings.Join(out, "; ")
}

func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// idle explains a title that is wanted but not downloading: a search is running, the last
// search found nothing, or a grab is being imported.
func (s *Service) idle(ctx context.Context, a Arr, rep Report, id, missing int, relevant func(arr.Command) bool) Report {
	history, _ := a.History(ctx, id)
	var lastGrab, lastFail *arr.HistoryItem
	for i := range history {
		h := &history[i]
		switch h.EventType {
		case "grabbed":
			if lastGrab == nil || h.Date.After(lastGrab.Date) {
				lastGrab = h
			}
		case "downloadFailed":
			if lastFail == nil || h.Date.After(lastFail.Date) {
				lastFail = h
			}
		}
	}
	cmds, _ := a.Commands(ctx)
	var lastSearch *arr.Command
	for i := range cmds {
		c := &cmds[i]
		if !strings.Contains(c.Name, "Search") || !relevant(*c) {
			continue
		}
		if c.Status == "queued" || c.Status == "started" {
			rep.Stage, rep.Detail = store.StageSearching, "Searching indexers now"
			return rep
		}
		if c.Ended != nil && (lastSearch == nil || c.Ended.After(*lastSearch.Ended)) {
			lastSearch = c
		}
	}
	if lastGrab != nil && s.now().Sub(lastGrab.Date) < 10*time.Minute {
		rep.Stage, rep.Detail = store.StageFinishing, "Grabbed "+lastGrab.SourceTitle+", importing"
		return rep
	}
	if lastSearch != nil && (lastGrab == nil || lastSearch.Ended.After(lastGrab.Date)) {
		when := lastSearch.Ended.In(time.Local).Format("Jan 2 15:04")
		rep.Stage = store.StageNoRelease
		rep.Detail = fmt.Sprintf("Searched %s, no release matched the quality profile", when)
		if lastFail != nil && lastFail.Date.After(lastSearch.Ended.Add(-time.Hour)) {
			rep.Detail += " (the last download failed)"
		}
		return rep
	}
	rep.Stage = store.StageSearching
	rep.Detail = "Waiting for a release"
	if missing > 0 {
		rep.Detail = fmt.Sprintf("%d episode(s) missing, waiting for a release", missing)
	}
	return rep
}

// Apply writes a report onto a request.
func Apply(r *store.Request, rep Report) {
	r.Stage, r.Detail, r.App, r.Progress, r.ETA = rep.Stage, rep.Detail, rep.App, rep.Progress, rep.ETA
	if rep.ArrID != 0 {
		r.ArrID = rep.ArrID
	}
}

// Reconcile is the job that keeps a request's card current: every 15 seconds while it
// downloads, every 5 minutes otherwise, until it is done.
func (s *Service) Reconcile(ctx context.Context, j store.Job) jobs.Result {
	r, err := s.Refresh(ctx, j.RequestID)
	if err != nil {
		return jobs.Retry(2*time.Minute, err)
	}
	if r.Stage.Done() {
		return jobs.Finish()
	}
	next := 5 * time.Minute
	if r.Stage == store.StageDownloading || r.Stage == store.StageFinishing || r.Stage == store.StageStalled {
		next = 15 * time.Second
	}
	return jobs.Result{RunAfter: s.now().Add(next)}
}

// Refresh traces a request and saves what it found. Webhooks call it too: they only say
// that something changed, and the apps are asked what.
func (s *Service) Refresh(ctx context.Context, id string) (store.Request, error) {
	r, err := s.Store.GetRequest(ctx, id)
	if err != nil || r.Stage.Done() || r.Kind.IsBook() {
		return r, err
	}
	rep, err := s.Trace(ctx, r)
	if err != nil {
		return r, err
	}
	r, err = s.Store.UpdateRequest(ctx, r.ID, func(r *store.Request) error { Apply(r, rep); return nil })
	if err != nil {
		return r, err
	}
	s.notify(ctx, r)
	return r, nil
}

// Status traces a request now, for /status and the media_status tool.
func (s *Service) Status(ctx context.Context, r store.Request) (Report, error) {
	if r.Kind.IsBook() || r.Stage.Done() {
		return Report{Stage: r.Stage, Detail: r.Detail, App: r.App, Progress: r.Progress, ETA: r.ETA}, nil
	}
	return s.Trace(ctx, r)
}
