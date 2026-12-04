package media

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Lil-Strudel/streusel-bot/internal/clients/arr"
	"github.com/Lil-Strudel/streusel-bot/internal/jobs"
	"github.com/Lil-Strudel/streusel-bot/internal/store"
)

// These run only after the admin pressed Confirm.

func (s *Service) queueFor(ctx context.Context, r store.Request) (Arr, []arr.QueueItem, error) {
	a := s.arrFor(r.Kind)
	rep, err := s.Trace(ctx, r)
	if err != nil {
		return nil, nil, err
	}
	if rep.ArrID == 0 {
		return a, nil, nil
	}
	q, err := a.Queue(ctx, rep.ArrID)
	if err != nil {
		return nil, nil, err
	}
	if r.Kind == store.TV {
		q = slices.DeleteFunc(q, func(i arr.QueueItem) bool {
			return i.Episode != nil && !slices.Contains(r.Seasons, i.Episode.SeasonNumber)
		})
	}
	return a, q, nil
}

// Cancel removes the downloads and the Seerr request.
func (s *Service) Cancel(ctx context.Context, r store.Request) error {
	a, queue, err := s.queueFor(ctx, r)
	if err != nil {
		return err
	}
	for _, q := range queue {
		if err := a.RemoveFromQueue(ctx, q.ID, false); err != nil {
			return err
		}
	}
	if r.SeerrRequestID != 0 {
		if err := s.Seerr.DeleteRequest(ctx, r.SeerrRequestID); err != nil {
			return err
		}
	}
	r, err = s.Store.UpdateRequest(ctx, r.ID, func(r *store.Request) error {
		r.Stage, r.Detail, r.Progress = store.StageCancelled, "Cancelled by the admin", nil
		return nil
	})
	if err == nil {
		s.notify(ctx, r)
	}
	return err
}

// BlocklistAndSearch drops the current downloads, blocklists their releases and lets
// Sonarr or Radarr search for others.
func (s *Service) BlocklistAndSearch(ctx context.Context, r store.Request) (string, error) {
	a, queue, err := s.queueFor(ctx, r)
	if err != nil {
		return "", err
	}
	if len(queue) == 0 {
		return "", &UserError{"Nothing is downloading for that request; use search again instead."}
	}
	for _, q := range queue {
		if err := a.RemoveFromQueue(ctx, q.ID, true); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("Blocklisted %d release(s); a new search has started.", len(queue)), nil
}

// SearchAgain starts a new search. Sonarr runs out of memory on big anime season searches
// and on two series searches at once (docs/src/operations/media.md → Troubleshooting), so
// anime is searched five episodes at a time and only when no other search runs.
func (s *Service) SearchAgain(ctx context.Context, r store.Request) (string, error) {
	a := s.arrFor(r.Kind)
	cmds, err := a.Commands(ctx)
	if err != nil {
		return "", err
	}
	for _, c := range cmds {
		if strings.Contains(c.Name, "Search") && (c.Status == "queued" || c.Status == "started") {
			return "", &UserError{fmt.Sprintf("%s is already running a search; try again when it finishes.", titleCase(r.Kind))}
		}
	}
	if r.Kind == store.Movie {
		movie, err := s.Radarr.MovieByTmdb(ctx, r.TmdbID)
		if err != nil || movie == nil {
			return "", fmt.Errorf("movie not in Radarr: %v", err)
		}
		return "Radarr is searching.", s.Radarr.SearchMovie(ctx, movie.ID)
	}
	series, err := s.Sonarr.SeriesByTvdb(ctx, r.TvdbID)
	if err != nil || series == nil {
		return "", fmt.Errorf("series not in Sonarr: %v", err)
	}
	if series.SeriesType != "anime" {
		for _, season := range r.Seasons {
			if err := s.Sonarr.SearchSeason(ctx, series.ID, season); err != nil {
				return "", err
			}
		}
		return "Sonarr is searching.", nil
	}
	var missing []int
	for _, season := range r.Seasons {
		eps, err := s.Sonarr.Episodes(ctx, series.ID, &season)
		if err != nil {
			return "", err
		}
		for _, e := range eps {
			if e.Monitored && !e.HasFile {
				missing = append(missing, e.ID)
			}
		}
	}
	if len(missing) == 0 {
		return "", &UserError{"No monitored episodes are missing."}
	}
	payload, _ := json.Marshal(episodeSearch{Episodes: missing})
	if _, err := s.Store.EnqueueJob(ctx, store.Job{Kind: EpisodeSearchKind, RequestID: r.ID, Payload: payload}); err != nil {
		return "", err
	}
	return fmt.Sprintf("Sonarr will search %d missing episode(s), five at a time.", len(missing)), nil
}

// EpisodeSearchKind is the job that feeds Sonarr one batch of episodes at a time.
const EpisodeSearchKind = "episode_search"

type episodeSearch struct {
	Episodes []int `json:"episodes"`
}

// SearchBatches sends the next five episodes once no other search is running.
func (s *Service) SearchBatches(ctx context.Context, j store.Job) jobs.Result {
	var st episodeSearch
	if err := json.Unmarshal(j.Payload, &st); err != nil {
		return jobs.Result{Done: true, Err: err}
	}
	if len(st.Episodes) == 0 {
		return jobs.Finish()
	}
	cmds, err := s.Sonarr.Commands(ctx)
	if err != nil {
		return jobs.Retry(time.Minute, err)
	}
	for _, c := range cmds {
		if strings.Contains(c.Name, "Search") && (c.Status == "queued" || c.Status == "started") {
			return jobs.Again(30*time.Second, st)
		}
	}
	n := min(5, len(st.Episodes))
	if err := s.Sonarr.SearchEpisodes(ctx, st.Episodes[:n]); err != nil {
		return jobs.Retry(time.Minute, err)
	}
	st.Episodes = st.Episodes[n:]
	if len(st.Episodes) == 0 {
		return jobs.Finish()
	}
	return jobs.Again(30*time.Second, st)
}

func titleCase(k store.Kind) string {
	if k == store.Movie {
		return "Radarr"
	}
	return "Sonarr"
}
