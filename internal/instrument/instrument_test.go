package instrument

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

func TestOutcome(t *testing.T) {
	live := context.Background()
	stopped, cancel := context.WithCancel(live)
	cancel()
	broken := errors.New("broken")
	cases := []struct {
		name   string
		ctx    context.Context
		status int
		err    error
		want   string
	}{
		{"worked", live, 200, nil, OK},
		{"no answer", live, 0, broken, Failed},
		{"answer that can't be read", live, 200, broken, Failed},
		{"timed out", live, 0, fmt.Errorf("asking: %w", context.DeadlineExceeded), Timeout},
		{"caller left", stopped, 0, broken, Cancelled},
		{"bad key", live, 401, broken, Unauthorized},
		{"unknown id", live, 404, broken, NotFound},
		{"too many requests", live, 429, broken, RateLimited},
		{"server error", live, 503, broken, HTTPError},
	}
	for _, c := range cases {
		if got := HTTPOutcome(c.ctx, c.status, c.err); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// A service nobody instrumented has a nil *Calls.
func TestCalls_NilDoesNothing(_ *testing.T) {
	var c *Calls
	c.Done(time.Now(), OK, "a")
	c.Count(Failed)
}

// A cancelled call is counted but not timed: how long someone waited
// before giving up is not how long the other side takes.
func TestCalls_CancelledIsNotTimed(t *testing.T) {
	reg := prometheus.NewRegistry()
	c := NewCalls(reg, Opts{Total: "x_total", Help: "X.", Duration: "x_duration_seconds", Labels: []string{"id"}})
	c.Done(time.Now(), OK, "a")
	c.Done(time.Now(), Cancelled, "a")
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() == "x_duration_seconds" {
			if n := f.GetMetric()[0].GetHistogram().GetSampleCount(); n != 1 {
				t.Errorf("timed %d calls, want 1", n)
			}
		}
		if f.GetName() == "x_total" && len(f.GetMetric()) != 2 {
			t.Errorf("counted %d outcomes, want 2", len(f.GetMetric()))
		}
	}
}
