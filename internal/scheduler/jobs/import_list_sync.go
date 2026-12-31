package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/beacon-stack/prism/internal/core/importlist"
	"github.com/beacon-stack/prism/internal/scheduler"
)

// ImportListSync returns a Job that syncs all enabled import lists every 6 hours.
func ImportListSync(svc *importlist.Service, logger *slog.Logger) scheduler.Job {
	return scheduler.Job{
		Name:     "import_list_sync",
		Interval: 6 * time.Hour,
		Fn: func(ctx context.Context) error {
			start := time.Now()

			result := svc.Sync(ctx)

			finished(ctx, logger, start, result.MoviesAdded+len(result.Errors),
				"lists_processed", result.ListsProcessed,
				"movies_added", result.MoviesAdded,
				"movies_skipped", result.MoviesSkipped,
				"errors", len(result.Errors),
			)

			for _, e := range result.Errors {
				logger.WarnContext(ctx, "import list sync error",
					"error", e,
				)
			}
			if n := len(result.Errors); n > 0 {
				return fmt.Errorf("import list sync had %d error(s)", n)
			}
			return nil
		},
	}
}
