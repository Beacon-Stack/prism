package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/beacon-stack/prism/internal/core/watchsync"
	"github.com/beacon-stack/prism/internal/scheduler"
)

// WatchSync returns a Job that polls media servers for watch history
// every 6 hours.
func WatchSync(svc *watchsync.Service, logger *slog.Logger) scheduler.Job {
	return scheduler.Job{
		Name:     "watch_sync",
		Interval: 6 * time.Hour,
		Fn: func(ctx context.Context) error {
			start := time.Now()

			if err := svc.Sync(ctx); err != nil {
				logger.WarnContext(ctx, "task finished with errors",
					"error", err,
					"duration_ms", time.Since(start).Milliseconds(),
				)
				return err
			}

			// The sync logs its own summary when it found something.
			finished(ctx, logger, start, 0)
			return nil
		},
	}
}
