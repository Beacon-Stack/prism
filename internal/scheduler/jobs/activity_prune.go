package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/beacon-stack/prism/internal/core/activity"
	"github.com/beacon-stack/prism/internal/scheduler"
)

// ActivityPrune returns a Job that deletes activity log entries older than
// 30 days. Runs once per day.
func ActivityPrune(svc *activity.Service, logger *slog.Logger) scheduler.Job {
	return scheduler.Job{
		Name:     "activity_prune",
		Interval: 24 * time.Hour,
		Fn: func(ctx context.Context) error {
			start := time.Now()
			err := svc.Prune(ctx, 30*24*time.Hour)
			if err != nil {
				failed(ctx, logger, start, err)
				return err
			}
			finished(ctx, logger, start, 0)
			return nil
		},
	}
}
