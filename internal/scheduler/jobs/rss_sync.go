package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"

	"github.com/beacon-stack/prism/internal/applog"
	"github.com/beacon-stack/prism/internal/core/autosearch"
	"github.com/beacon-stack/prism/internal/core/downloader"
	"github.com/beacon-stack/prism/internal/core/indexer"
	"github.com/beacon-stack/prism/internal/core/quality"
	"github.com/beacon-stack/prism/internal/core/titlematch"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/internal/scheduler"
	"github.com/beacon-stack/prism/pkg/plugin"
)

// RSSSync returns a Job that polls all enabled indexers for recent releases,
// matches them against monitored movies, and automatically grabs releases that
// satisfy each movie's quality profile. Runs every 15 minutes.
func RSSSync(
	idxSvc *indexer.Service,
	dlSvc *downloader.Service,
	qualSvc *quality.Service,
	q dbgen.Querier,
	logger *slog.Logger,
) scheduler.Job {
	var (
		mu   sync.Mutex
		last string // what the previous run matched
	)
	failures := applog.NewFailures(logger)
	return scheduler.Job{
		Name:     "rss_sync",
		Interval: 15 * time.Minute,
		Fn: func(ctx context.Context) error {
			ctx = beaconlog.With(ctx, "trigger", "rss")
			start := time.Now()

			tl := &rssTally{rejected: map[autosearch.SkipReason]int{}, failures: failures}
			grabbed, err := runRSSSync(ctx, idxSvc, dlSvc, qualSvc, q, logger, tl)
			if err != nil {
				failed(ctx, logger, start, err)
				return err
			}

			// A release stays in the feed for days and is turned down on
			// every pass: that is news once.
			did := grabbed + tl.passed
			mu.Lock()
			if matches := tl.matches(); matches != last {
				last = matches
				did += len(tl.matched)
			}
			mu.Unlock()

			args := []any{"considered", tl.considered, "matched", len(tl.matched), "passed", tl.passed, "grabbed", grabbed}
			if len(tl.rejected) > 0 {
				args = append(args, "rejected", autosearch.ReasonCounts(tl.rejected))
			}
			finished(ctx, logger, start, did, args...)
			return nil
		},
	}
}

// rssTally is what a run went through, for its line in the log.
type rssTally struct {
	considered int      // releases the indexers listed
	matched    []string // titles of those for a movie Prism is looking for
	passed     int
	rejected   map[autosearch.SkipReason]int
	// failures of handing a release over, by movie: with a download
	// client down, the same ones fail on every run.
	failures *applog.Failures
}

func (t *rssTally) matches() string {
	titles := append([]string(nil), t.matched...)
	sort.Strings(titles)
	return strings.Join(titles, "\n")
}

func runRSSSync(
	ctx context.Context,
	idxSvc *indexer.Service,
	dlSvc *downloader.Service,
	qualSvc *quality.Service,
	q dbgen.Querier,
	logger *slog.Logger,
	tl *rssTally,
) (int, error) {
	// 1. Fetch recent releases from all enabled indexers.
	// An indexer that fails is logged by the indexer service; what the
	// others returned is still used.
	releases, _ := idxSvc.GetRecent(ctx)
	tl.considered = len(releases)
	if len(releases) == 0 {
		return 0, nil
	}

	// 2. List all monitored movies.
	movies, err := q.ListMonitoredMovies(ctx)
	if err != nil {
		return 0, fmt.Errorf("listing monitored movies: %w", err)
	}
	if len(movies) == 0 {
		return 0, nil
	}

	// 3. Build a set of movie IDs that already have an active grab so we
	//    don't queue duplicate downloads.
	activeGrabs, err := q.ListActiveGrabs(ctx)
	if err != nil {
		return 0, fmt.Errorf("listing active grabs: %w", err)
	}
	activeMovies := make(map[string]bool, len(activeGrabs))
	for _, g := range activeGrabs {
		activeMovies[g.MovieID] = true
	}

	// 4. Process each monitored movie.
	var grabbed int
	for _, m := range movies {
		ctx := beaconlog.With(ctx, "movie_id", m.ID)
		if activeMovies[m.ID] {
			continue // already downloading something for this movie
		}
		if m.HeldSince != nil {
			continue // its file was removed; fetched again only when a person asks
		}

		// Skip movies that haven't reached their minimum availability threshold.
		if !movieEligibleForGrab(m.MinimumAvailability, m.Status) {
			continue
		}

		// Load the quality profile.
		prof, err := qualSvc.Get(ctx, m.QualityProfileID)
		if err != nil {
			logger.WarnContext(ctx, "skipping movie: could not load quality profile",
				"title", m.Title,
				"profile_id", m.QualityProfileID,
				"error", err,
			)
			continue
		}

		// Determine current file quality (nil = no file on disk).
		var currentQuality *plugin.Quality
		if files, _ := q.ListMovieFiles(ctx, m.ID); len(files) > 0 {
			best := bestFileQuality(files)
			currentQuality = &best
		}

		// Find the best matching, wanted release.
		best, ok := bestMatchingRelease(releases, m.Title, int(m.Year), prof, currentQuality, func(r indexer.SearchResult, reason string) {
			tl.matched = append(tl.matched, r.Title)
			if reason == "" {
				tl.passed++
				return
			}
			tl.rejected[autosearch.SkipReason(reason)]++
			logger.DebugContext(ctx, "release rejected", "title", m.Title, "release", r.Title, "indexer", r.Indexer, "reason", reason,
				"quality", r.Quality.Name, "size", r.Size, "seeds", r.Seeds)
		})
		if !ok {
			continue
		}

		// Submit to a download client.
		dcID, itemID, err := dlSvc.Add(ctx, best.Release, nil)
		if err != nil {
			if errors.Is(err, downloader.ErrNoCompatibleClient) {
				tl.failures.Failed(ctx, m.ID, true, "no download client configured for protocol",
					"title", m.Title,
					"release", best.Title,
					"protocol", best.Protocol,
				)
			} else {
				tl.failures.Failed(ctx, m.ID, applog.Refused(err), "could not submit release to download client",
					"title", m.Title,
					"release", best.Title,
					"error", err,
				)
			}
			continue
		}
		tl.failures.OK(ctx, m.ID, "download client takes releases again", "title", m.Title)

		// Compute score breakdown for history storage.
		_, breakdown := prof.ScoreWithBreakdown(best.Release.Quality)
		breakdownJSON, _ := json.Marshal(breakdown)

		// Record the grab in history.
		if _, err := idxSvc.Grab(ctx, m.ID, best.IndexerID, best.Release, dcID, itemID, string(breakdownJSON)); err != nil {
			logger.ErrorContext(ctx, "could not record grab history",
				"title", m.Title,
				"release", best.Title,
				"error", err,
			)
			continue
		}
		idxSvc.NoteAdvertisedSeeds(ctx, best.IndexerID, best.GUID, best.ListedSeeds())

		grabbed++
		activeMovies[m.ID] = true // prevent a second grab if movie appears again
	}

	return grabbed, nil
}

// bestMatchingRelease returns the first release from rs (ordered best→worst
// quality) that matches the movie by title+year and is wanted by the profile.
// considered is called for each release for this movie it looks at, with why
// it was turned down, or "" for the one returned.
func bestMatchingRelease(
	rs []indexer.SearchResult,
	title string,
	year int,
	prof quality.Profile,
	currentQuality *plugin.Quality,
	considered func(r indexer.SearchResult, reason string),
) (indexer.SearchResult, bool) {
	for _, r := range rs {
		if !titlematch.Matches(r.Title, title, year) {
			continue
		}
		if prof.WantRelease(r.Quality, currentQuality) {
			considered(r, "")
			return r, true
		}
		considered(r, prof.RejectReason(r.Quality, currentQuality))
	}
	return indexer.SearchResult{}, false
}

// bestFileQuality returns the highest-scoring quality among the given files.
func bestFileQuality(files []dbgen.MovieFile) plugin.Quality {
	var best plugin.Quality
	for _, f := range files {
		var q plugin.Quality
		if err := json.Unmarshal([]byte(f.QualityJson), &q); err != nil {
			continue
		}
		if q.BetterThan(best) {
			best = q
		}
	}
	return best
}

// movieEligibleForGrab reports whether a movie's TMDB status has reached the
// user-configured minimum availability threshold. The four thresholds map to
// TMDB status strings as follows:
//
//	tba / announced → always eligible (grab as soon as monitored)
//	in_cinemas      → "In Production", "Post Production", or "Released"
//	released        → "Released" only
func movieEligibleForGrab(minAvail, tmdbStatus string) bool {
	switch minAvail {
	case "tba", "announced", "":
		return true
	case "in_cinemas":
		switch tmdbStatus {
		case "In Production", "Post Production", "Released":
			return true
		}
		return false
	case "released":
		return tmdbStatus == "Released"
	default:
		return true
	}
}
