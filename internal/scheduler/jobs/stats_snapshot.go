package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/beacon-stack/prism/internal/core/stats"
	"github.com/beacon-stack/prism/internal/scheduler"
)

// StatsSnapshot returns a Job that records a storage snapshot once per day
// and prunes snapshots older than 90 days.
func StatsSnapshot(svc *stats.Service, logger *slog.Logger) scheduler.Job {
	return scheduler.Job{
		Name:     "stats_snapshot",
		Interval: 24 * time.Hour,
		Fn: func(ctx context.Context) error {
			start := time.Now()

			if err := svc.TakeSnapshot(ctx); err != nil {
				failed(ctx, logger, start, err)
				return err
			}

			if err := svc.PruneSnapshots(ctx, 90*24*time.Hour); err != nil {
				logger.ErrorContext(ctx, "snapshot prune failed", "error", err)
			}

			finished(ctx, logger, start, 0)
			return nil
		},
	}
}
