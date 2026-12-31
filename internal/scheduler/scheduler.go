// Package scheduler runs recurring background jobs at fixed intervals.
package scheduler

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"

	"github.com/beacon-stack/prism/internal/applog"
)

// Job describes a recurring background task.
type Job struct {
	// Name is used in log output.
	Name string
	// Interval is how often the job runs.
	Interval time.Duration
	// Fn is the work to perform. It receives a context that is cancelled when
	// the scheduler is stopped. The error it returns only marks the run as
	// failed in the metrics; Fn logs its own problems.
	Fn func(ctx context.Context) error
}

// Scheduler runs a set of Jobs at their configured intervals.
// Jobs run sequentially within their own goroutine; they do not block each other.
type Scheduler struct {
	jobs    []Job
	logger  *slog.Logger
	metrics *taskMetrics // nil until Instrument
}

// New creates a Scheduler.
func New(logger *slog.Logger) *Scheduler {
	return &Scheduler{logger: logger}
}

// Add registers a job. Must be called before Start.
func (s *Scheduler) Add(j Job) {
	s.jobs = append(s.jobs, j)
}

// Jobs returns a snapshot of all registered jobs.
func (s *Scheduler) Jobs() []Job {
	result := make([]Job, len(s.jobs))
	copy(result, s.jobs)
	return result
}

// RunNow triggers the named job immediately in a new goroutine.
// Returns an error if no job with that name is registered.
//
// The job outlives the caller: ctx is usually an HTTP request's, which is
// cancelled as soon as the response is sent, so the job gets a copy that
// is never cancelled.
func (s *Scheduler) RunNow(ctx context.Context, name string) error {
	for _, j := range s.jobs {
		if j.Name == name {
			go s.run(context.WithoutCancel(ctx), j)
			return nil
		}
	}
	return fmt.Errorf("task %q not found", name)
}

// run does one run of a job. Every line logged with the job's context
// carries the task's name and an id for this run.
func (s *Scheduler) run(ctx context.Context, j Job) {
	ctx = beaconlog.With(ctx, "task", j.Name, "run_id", applog.NewID())
	s.logger.DebugContext(ctx, "task started")
	defer func() {
		// A panic ends the process, as it would without this; it is
		// logged first so that the log says which task it was.
		if p := recover(); p != nil {
			s.logger.ErrorContext(ctx, "task panicked", "error", fmt.Sprint(p), "stack", string(debug.Stack()))
			panic(p)
		}
	}()
	finished := s.metrics.started(j.Name)
	finished(j.Fn(ctx))
}

// Start launches all jobs and blocks until ctx is cancelled.
// Each job runs in its own goroutine on its own ticker.
func (s *Scheduler) Start(ctx context.Context) {
	for _, j := range s.jobs {
		j := j
		go func() {
			ticker := time.NewTicker(j.Interval)
			defer ticker.Stop()
			s.logger.Debug("scheduler job registered", "task", j.Name, "interval", j.Interval)
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					s.run(ctx, j)
				}
			}
		}()
	}
	<-ctx.Done()
}
