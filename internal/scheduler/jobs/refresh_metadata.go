package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/beacon-stack/prism/internal/core/movie"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/internal/scheduler"
)

// RefreshMetadata returns a Job that re-fetches TMDB metadata for all
// monitored movies. Runs every 24 hours. Silently skips movies that are
// removed mid-run and exits early if TMDB is not configured.
func RefreshMetadata(movieSvc *movie.Service, q dbgen.Querier, logger *slog.Logger) scheduler.Job {
	return scheduler.Job{
		Name:     "refresh_metadata",
		Interval: 24 * time.Hour,
		Fn: func(ctx context.Context) error {
			start := time.Now()

			movies, err := q.ListMonitoredMovies(ctx)
			if err != nil {
				failed(ctx, logger, start, err)
				return err
			}

			var refreshed, failures int
			for _, m := range movies {
				if _, err := movieSvc.RefreshMetadata(ctx, m.ID); err != nil {
					if errors.Is(err, movie.ErrTMDBNotConfigured) {
						logger.InfoContext(ctx, "task skipped: TMDB not configured",
							"duration_ms", time.Since(start).Milliseconds(),
						)
						return nil
					}
					if errors.Is(err, movie.ErrNotFound) {
						continue // deleted mid-run
					}
					logger.WarnContext(ctx, "metadata refresh failed",
						"movie_id", m.ID,
						"movie_title", m.Title,
						"error", err,
					)
					failures++
					continue
				}
				refreshed++
			}

			finished(ctx, logger, start, refreshed+failures, "refreshed", refreshed, "failed", failures)
			// One movie TMDB no longer has is not a failed run.
			if failures > 0 && refreshed == 0 {
				return fmt.Errorf("all %d metadata refreshes failed", failures)
			}
			return nil
		},
	}
}
