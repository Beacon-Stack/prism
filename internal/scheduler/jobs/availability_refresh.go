package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/beacon-stack/prism/internal/applog"
	"github.com/beacon-stack/prism/internal/availability"
	"github.com/beacon-stack/prism/internal/scheduler"
)

// AvailabilityRefresh returns a Job that re-reads what the media servers
// hold, so a movie shows as available soon after the server picks it up.
// Runs every 2 minutes; it is one request per movie library.
func AvailabilityRefresh(svc *availability.Service, logger *slog.Logger) scheduler.Job {
	failures := applog.NewFailures(logger)
	return scheduler.Job{
		Name:     "availability_refresh",
		Interval: 2 * time.Minute,
		Fn: func(ctx context.Context) error {
			start := time.Now()
			err := svc.Refresh(ctx)
			switch {
			case err != nil && ctx.Err() == nil:
				failures.Failed(ctx, "refresh", applog.Refused(err), "could not read what the media servers hold", "error", err)
			case err == nil:
				failures.OK(ctx, "refresh", "media servers answer again")
				finished(ctx, logger, start, 0)
			}
			return err
		},
	}
}
