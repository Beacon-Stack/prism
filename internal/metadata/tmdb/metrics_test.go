package tmdb

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/beacon-stack/prism/internal/testutil"
)

// Requests are counted by how TMDB answered; a lookup served from the
// cache is no request.
func TestMetrics(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/movie/1":
			_, _ = w.Write([]byte(`{"id":1,"title":"One"}`))
		case "/movie/2":
			w.WriteHeader(http.StatusNotFound)
		case "/movie/3":
			w.WriteHeader(http.StatusTooManyRequests)
		case "/movie/4":
			_, _ = w.Write([]byte(`not JSON`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer srv.Close()
	reg := prometheus.NewRegistry()
	c := newTestClient(srv.URL)
	c.CountIn(NewMetrics(reg))
	for _, id := range []int{1, 1, 2, 3, 4, 5} {
		_, _ = c.GetMovie(context.Background(), id)
	}

	for _, outcome := range []string{"ok", "not_found", "rate_limited", "failed", "unauthorized"} {
		if n := testutil.MetricValue(t, reg, "prism_tmdb_requests_total", "outcome="+outcome); n != 1 {
			t.Errorf("%s = %v, want 1", outcome, n)
		}
	}
	if n := testutil.MetricValue(t, reg, "prism_tmdb_cache_hits_total"); n != 1 {
		t.Errorf("cache hits = %v, want 1", n)
	}
	if n := testutil.MetricValue(t, reg, "prism_tmdb_request_duration_seconds"); n != 5 {
		t.Errorf("timed %v requests, want 5", n)
	}
}
