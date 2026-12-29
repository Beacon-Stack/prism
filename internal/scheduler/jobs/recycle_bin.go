package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/beacon-stack/prism/internal/core/recyclebin"
	"github.com/beacon-stack/prism/internal/scheduler"
)

// RecycleBinCleanup returns a Job that deletes files that have been in the
// recycle bin longer than the cleanup period. Runs once per day.
func RecycleBinCleanup(svc *recyclebin.Service, logger *slog.Logger) scheduler.Job {
	return scheduler.Job{
		Name:     "recycle_bin_cleanup",
		Interval: 24 * time.Hour,
		Fn: func(ctx context.Context) error {
			_, err := svc.Cleanup(ctx)
			if err != nil {
				logger.Warn("recycle bin cleanup failed", "task", "recycle_bin_cleanup", "error", err)
			}
			return err
		},
	}
}
