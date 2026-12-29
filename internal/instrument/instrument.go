// Package instrument counts and times the calls Prism makes to other
// systems (indexers, download clients, TMDB) as Prometheus metrics. A
// service keeps a *Calls, sets it in its Instrument method, and reports
// each call; a nil *Calls does nothing, so a service nobody instrumented
// behaves the same.
//
// It imports nothing of Prism's, so any package can use it. The figures
// counted from the database are in internal/appmetrics.
package instrument

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// What a call came to, as the outcome label.
const (
	OK = "ok"
	// Cancelled: Prism stopped waiting (a closed search window, a
	// shutdown), which says nothing about the other side.
	Cancelled = "cancelled"
	Timeout   = "timeout"
	Failed    = "failed"

	// Only from HTTPOutcome.
	Unauthorized = "unauthorized"
	NotFound     = "not_found"
	RateLimited  = "rate_limited"
	HTTPError    = "http_error"
)

// Buckets for calls that take from a fraction of a second to the 25 to 30
// seconds Prism waits at most.
var CallBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20, 30}

// Calls counts calls by outcome and, when it has a duration metric, times
// them.
type Calls struct {
	total *prometheus.CounterVec
	took  *prometheus.HistogramVec
}

// Opts describes a Calls. Label values must come from a small fixed set:
// an operation's name, or the id of something set up in Prism. Never a
// title, a path or a URL.
type Opts struct {
	Total string // the counter's name, ending in _total
	Help  string // the counter's help
	// Duration is the histogram's name, ending in _duration_seconds.
	// Empty leaves the calls untimed.
	Duration string
	Buckets  []float64 // nil means CallBuckets
	Labels   []string  // besides outcome
	// Outcomes are present from the start, so "no failures yet" reads as
	// 0. Only without Labels; nil means OK and Failed.
	Outcomes []string
}

// NewCalls registers the metrics on reg.
func NewCalls(reg prometheus.Registerer, o Opts) *Calls {
	c := &Calls{total: prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: o.Total, Help: o.Help,
	}, append(append([]string(nil), o.Labels...), "outcome"))}
	reg.MustRegister(c.total)
	if len(o.Labels) == 0 {
		outcomes := o.Outcomes
		if outcomes == nil {
			outcomes = []string{OK, Failed}
		}
		for _, outcome := range outcomes {
			c.total.WithLabelValues(outcome)
		}
	}
	if o.Duration != "" {
		buckets := o.Buckets
		if buckets == nil {
			buckets = CallBuckets
		}
		c.took = prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: o.Duration, Help: "Time taken by what " + o.Total + " counts, cancelled ones left out.", Buckets: buckets,
		}, o.Labels)
		reg.MustRegister(c.took)
	}
	return c
}

// Done records a call that began at start. labels are the values for
// Opts.Labels, in order.
func (c *Calls) Done(start time.Time, outcome string, labels ...string) {
	if c == nil {
		return
	}
	c.Count(outcome, labels...)
	if c.took != nil && outcome != Cancelled {
		c.took.WithLabelValues(labels...).Observe(time.Since(start).Seconds())
	}
}

// Count records a call without timing it.
func (c *Calls) Count(outcome string, labels ...string) {
	if c == nil {
		return
	}
	c.total.WithLabelValues(append(append([]string(nil), labels...), outcome)...).Inc()
}

// Outcome names what err means for a call made with ctx, the caller's
// context: OK, Cancelled, Timeout or Failed.
func Outcome(ctx context.Context, err error) string {
	switch {
	case err == nil:
		return OK
	case errors.Is(ctx.Err(), context.Canceled):
		return Cancelled
	case isTimeout(err):
		return Timeout
	}
	return Failed
}

// HTTPOutcome is Outcome for an HTTP request, telling apart the answers
// that call for different action. status is 0 when no answer came.
func HTTPOutcome(ctx context.Context, status int, err error) string {
	switch {
	case status == 0 || status == http.StatusOK:
		return Outcome(ctx, err)
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return Unauthorized
	case status == http.StatusNotFound:
		return NotFound
	case status == http.StatusTooManyRequests:
		return RateLimited
	}
	return HTTPError
}

func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	// net/http's own client timeout.
	var t interface{ Timeout() bool }
	return errors.As(err, &t) && t.Timeout()
}
