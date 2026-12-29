package indexer

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/beacon-stack/prism/internal/instrument"
)

// searchMetrics counts requests to indexers. A nil *searchMetrics
// records nothing.
type searchMetrics struct {
	calls   *instrument.Calls
	results *prometheus.CounterVec
}

// Instrument counts and times every request to an indexer. Indexers are
// labelled by id; prism_indexer_info (internal/appmetrics) gives each id
// its name. Call it once, before the service is used.
func (s *Service) Instrument(reg prometheus.Registerer) {
	m := &searchMetrics{
		calls: instrument.NewCalls(reg, instrument.Opts{
			Total:    "prism_indexer_searches_total",
			Help:     "Requests to an indexer, by type (search: for one movie, recent: its newest releases) and outcome (ok, timeout, cancelled, failed).",
			Duration: "prism_indexer_search_duration_seconds",
			Labels:   []string{"indexer_id", "type"},
		}),
		results: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "prism_indexer_search_results_total",
			Help: "Releases an indexer returned, by type of request (search, recent).",
		}, []string{"indexer_id", "type"}),
	}
	reg.MustRegister(m.results)
	s.metrics = m
}

// done records a request. ctx is the caller's, not the one holding the
// indexer's own time limit: that is what tells a slow indexer from a
// search somebody closed.
func (m *searchMetrics) done(ctx context.Context, start time.Time, indexerID, kind string, results int, err error) {
	if m == nil {
		return
	}
	m.calls.Done(start, instrument.Outcome(ctx, err), indexerID, kind)
	m.results.WithLabelValues(indexerID, kind).Add(float64(results))
}

// Struggling reports whether the indexer keeps missing (see
// indexerHealth), so that searches a person watches wait for it less.
func (s *Service) Struggling(id string) bool { return s.health.struggling(id) }
