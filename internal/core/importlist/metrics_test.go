package importlist_test

import (
	"context"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/beacon-stack/prism/internal/core/importlist"
	"github.com/beacon-stack/prism/internal/testutil"
	"github.com/beacon-stack/prism/pkg/plugin"
)

func TestInstrument(t *testing.T) {
	svc, q, _ := newTestService(t, newTestReg(&mockImportList{name: "test", items: []plugin.ImportListItem{
		{TMDbID: 100, Title: "Movie A", Year: 2024},
		{TMDbID: 200, Title: "Movie B", Year: 2024},
	}}))
	reg := prometheus.NewRegistry()
	svc.Instrument(reg)
	ctx := context.Background()
	libID, profID := seedFixtures(t, q)
	list, err := svc.Create(ctx, importlist.CreateRequest{
		Name: "L", Kind: "mock", Enabled: true, Settings: sampleSettings(), QualityProfileID: profID, LibraryID: libID,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.Sync(ctx)
	svc.Sync(ctx) // finds both already there

	id := "import_list_id=" + list.ID
	for _, want := range []struct {
		metric, outcome string
		n               float64
	}{
		{"prism_import_list_syncs_total", "ok", 2},
		{"prism_import_list_movies_total", "added", 2},
		{"prism_import_list_movies_total", "skipped", 2},
		{"prism_import_list_movies_total", "failed", 0},
	} {
		if n := testutil.MetricValue(t, reg, want.metric, id, "outcome="+want.outcome); n != want.n {
			t.Errorf("%s %s = %v, want %v", want.metric, want.outcome, n, want.n)
		}
	}
}
