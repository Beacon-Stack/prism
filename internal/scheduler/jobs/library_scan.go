package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/beacon-stack/prism/internal/core/library"
	"github.com/beacon-stack/prism/internal/scheduler"
)

// LibraryScan returns a Job that scans all libraries: it confirms tracked
// files, corrects the paths of ones that moved, links files on disk to
// movies that have none, and marks movies whose files are gone. Runs
// every 24 hours.
func LibraryScan(svc *library.Service, logger *slog.Logger) scheduler.Job {
	return scheduler.Job{
		Name:     "library_scan",
		Interval: 24 * time.Hour,
		Fn: func(ctx context.Context) error {
			start := time.Now()

			libs, err := svc.List(ctx)
			if err != nil {
				failed(ctx, logger, start, err)
				return err
			}

			var scanErrs, changed int
			for _, lib := range libs {
				res, err := svc.Scan(ctx, lib.ID)
				if err != nil {
					scanErrs++
					continue
				}
				changed += res.Relinked + res.Attached + res.Missing + res.Removed
			}

			if scanErrs > 0 {
				logger.WarnContext(ctx, "task finished with errors",
					"libraries_scanned", len(libs),
					"errors", scanErrs,
					"duration_ms", time.Since(start).Milliseconds(),
				)
				return fmt.Errorf("%d of %d library scans failed", scanErrs, len(libs))
			}
			finished(ctx, logger, start, changed, "libraries_scanned", len(libs), "files_changed", changed)
			return nil
		},
	}
}
