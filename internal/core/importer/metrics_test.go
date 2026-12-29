package importer_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/beacon-stack/prism/internal/core/importer"
	"github.com/beacon-stack/prism/internal/core/mediamanagement"
	"github.com/beacon-stack/prism/internal/events"
	"github.com/beacon-stack/prism/internal/testutil"
)

// Both ways an import starts are counted: a finished download, and
// somebody asking for one from Haul's history.
func TestInstrument(t *testing.T) {
	tmp := t.TempDir()
	libRoot := filepath.Join(tmp, "library")
	if err := os.MkdirAll(libRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(tmp, "Inception.2010.1080p.BluRay.x264.mkv")
	if err := os.WriteFile(src, []byte("fake video data"), 0o644); err != nil {
		t.Fatal(err)
	}
	fq := &fakeQuerier{
		grab:     newTestGrab("movie-1"),
		movie:    newTestMovie("movie-1", "lib-1"),
		lib:      newTestLibrary("lib-1", libRoot),
		fileDone: make(chan struct{}),
	}
	logger := slog.New(slog.DiscardHandler)
	bus := events.New(logger)
	reg := prometheus.NewRegistry()
	svc := importer.NewService(fq, bus, logger, mediamanagement.NewService(fq), nil, nil)
	svc.Instrument(reg)
	svc.Subscribe()

	bus.Publish(context.Background(), events.Event{
		Type: events.TypeDownloadDone, MovieID: "movie-1",
		Data: map[string]any{"grab_id": "grab-1", "content_path": src},
	})
	imports := func(outcome string) float64 {
		return testutil.MetricValue(t, reg, "prism_imports_total", "outcome="+outcome)
	}
	for deadline := time.Now().Add(2 * time.Second); imports("ok") == 0 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	if err := svc.ImportFromHaulRecord(context.Background(), "movie-1", filepath.Join(tmp, "gone.mkv")); err == nil {
		t.Fatal("a file that is not there was imported")
	}
	if ok, failed := imports("ok"), imports("failed"); ok != 1 || failed != 1 {
		t.Errorf("ok = %v, failed = %v, want 1 and 1", ok, failed)
	}
}
