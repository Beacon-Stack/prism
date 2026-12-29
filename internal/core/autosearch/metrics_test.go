package autosearch_test

import (
	"context"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/beacon-stack/prism/internal/testutil"
	"github.com/beacon-stack/prism/pkg/plugin"
)

// A search is counted by what came of it; one that found nothing worth
// grabbing did not fail.
func TestInstrument(t *testing.T) {
	env := setup(t)
	reg := prometheus.NewRegistry()
	env.svc.Instrument(reg)
	seedWithIndexerAndDownloader(t, env)
	mov := testutil.SeedMovie(t, env.q)
	ctx := context.Background()

	_, _ = env.svc.SearchMovie(ctx, mov.ID) // nothing found
	env.mockIdx.releases = []plugin.Release{{
		GUID: "r1", Title: "Inception 2010 1080p", Protocol: plugin.ProtocolTorrent, DownloadURL: "http://x/1",
		Quality: plugin.Quality{Resolution: "1080p", Source: "bluray", Codec: "x264"}, Seeds: 10,
	}}
	_, _ = env.svc.SearchMovie(ctx, mov.ID)       // grabbed
	_, _ = env.svc.SearchMovie(ctx, mov.ID)       // already downloading
	_, _ = env.svc.SearchMovie(ctx, "no-such-id") // cannot be searched

	for _, outcome := range []string{"no_match", "grabbed", "skipped", "failed"} {
		if n := testutil.MetricValue(t, reg, "prism_auto_searches_total", "outcome="+outcome); n != 1 {
			t.Errorf("%s = %v, want 1", outcome, n)
		}
	}
}
