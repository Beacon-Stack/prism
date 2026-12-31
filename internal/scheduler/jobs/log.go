package jobs

import (
	"context"
	"log/slog"
	"time"
)

// longRun is how long a run may take before it is worth a line at INFO
// even when it changed nothing.
const longRun = 30 * time.Second

// finished logs the end of a run that worked: at INFO when it did
// something (did is how much) or took long, otherwise at DEBUG. The task's
// name and run id come from ctx, where the scheduler puts them.
func finished(ctx context.Context, logger *slog.Logger, start time.Time, did int, args ...any) {
	took := time.Since(start)
	level := slog.LevelDebug
	if did > 0 || took >= longRun {
		level = slog.LevelInfo
	}
	logger.Log(ctx, level, "task finished", append(args, "duration_ms", took.Milliseconds())...)
}

// failed logs a run that could not do its work because Prism's own
// database or files would not let it. Waiting does not mend that.
func failed(ctx context.Context, logger *slog.Logger, start time.Time, err error) {
	logger.ErrorContext(ctx, "task failed", "error", err, "duration_ms", time.Since(start).Milliseconds())
}
