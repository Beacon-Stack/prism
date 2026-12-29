package scheduler

import (
	"context"
	"log/slog"
	"testing"
	"time"
)

// A job started by RunNow keeps running after the caller's context is
// cancelled, as happens when the HTTP request that triggered it returns.
func TestRunNow_JobOutlivesTheCaller(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	result := make(chan error, 1)

	s := New(slog.Default())
	s.Add(Job{
		Name:     "slow",
		Interval: time.Hour,
		Fn: func(ctx context.Context) error {
			close(started)
			<-release
			result <- ctx.Err()
			return nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	if err := s.RunNow(ctx, "slow"); err != nil {
		t.Fatalf("RunNow() = %v", err)
	}
	<-started
	cancel()
	close(release)

	if err := <-result; err != nil {
		t.Errorf("the job's context was cancelled with the caller's: %v", err)
	}
}

func TestRunNow_UnknownJob(t *testing.T) {
	if err := New(slog.Default()).RunNow(context.Background(), "nope"); err == nil {
		t.Error("RunNow() = nil for a job that is not registered")
	}
}
