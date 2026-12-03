package importer_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"

	"github.com/beacon-stack/prism/internal/core/importer"
	"github.com/beacon-stack/prism/internal/core/mediamanagement"
	"github.com/beacon-stack/prism/internal/core/subtitles"
	"github.com/beacon-stack/prism/internal/events"
)

// An import asks the subtitle service to keep the new movie file
// subtitled, naming the release it was grabbed as.
func TestImport_TellsSubtitleService(t *testing.T) {
	var mu sync.Mutex
	var requests []map[string]any
	morse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/requests" {
			t.Errorf("unexpected call to the subtitle service: %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		requests = append(requests, body)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(morse.Close)

	tmp := t.TempDir()
	libRoot := filepath.Join(tmp, "library")
	srcDir := filepath.Join(tmp, "downloads")
	for _, d := range []string{libRoot, srcDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	srcFile := filepath.Join(srcDir, "inception.mkv")
	if err := os.WriteFile(srcFile, []byte("fake video data"), 0o644); err != nil {
		t.Fatal(err)
	}

	movie := newTestMovie("movie-1", "lib-1")
	movie.TmdbID = 27205
	imdb := "tt1375666"
	movie.ImdbID = &imdb
	fq := &fakeQuerier{
		grab:     newTestGrab("movie-1"),
		movie:    movie,
		lib:      newTestLibrary("lib-1", libRoot),
		fileDone: make(chan struct{}),
	}
	logger, _ := beaconlog.New(beaconlog.Config{Service: "prism-test", Level: "error", Format: "text"})
	bus := events.New(logger)
	done := make(chan struct{})
	bus.Subscribe(func(_ context.Context, e events.Event) {
		if e.Type == events.TypeImportComplete {
			close(done)
		}
	})

	subs := subtitles.New("prism", func(context.Context) (subtitles.Endpoint, bool, error) {
		return subtitles.Endpoint{URL: morse.URL}, true, nil
	}, nil, logger)
	svc := importer.NewService(fq, bus, logger, mediamanagement.NewService(fq), nil, nil)
	svc.SetSubtitles(subs)
	svc.Subscribe()

	bus.Publish(context.Background(), events.Event{
		Type:    events.TypeDownloadDone,
		MovieID: "movie-1",
		Data:    map[string]any{"grab_id": "grab-1", "content_path": srcFile},
	})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timeout: the import never completed")
	}
	subs.Wait()

	cf := fq.getCreatedFile()
	if cf == nil {
		t.Fatal("no movie file was recorded")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 1 {
		t.Fatalf("subtitle requests = %d, want 1", len(requests))
	}
	got := requests[0]
	want := map[string]any{
		"media_type": "movie", "file_path": cf.Path, "title": "Inception", "year": float64(2010),
		"tmdb_id": "27205", "imdb_id": "tt1375666",
		"release_name": "Inception.2010.1080p.BluRay.x264",
		"source":       map[string]any{"service": "prism", "id": cf.ID},
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("subtitle request\n got %s\nwant %s", gotJSON, wantJSON)
	}
}
