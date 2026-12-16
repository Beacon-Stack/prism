package autosearch_test

import (
	"context"
	"errors"
	"testing"

	"github.com/beacon-stack/prism/internal/core/autosearch"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/internal/testutil"
	"github.com/beacon-stack/prism/pkg/plugin"
)

func inception(guid, title string) plugin.Release {
	return plugin.Release{GUID: guid, Title: title, Protocol: plugin.ProtocolTorrent, DownloadURL: "http://x/" + guid,
		Quality: plugin.Quality{Resolution: "1080p", Source: "bluray", Codec: "x264"}, Seeds: 50}
}

// stalledGrab has the movie's one active grab be a stalled torrent.
func stalledGrab(t *testing.T, env *testEnv) dbgen.GrabHistory {
	t.Helper()
	seedWithIndexerAndDownloader(t, env)
	mov := testutil.SeedMovie(t, env.q)
	env.mockDL.itemID = "old-hash"
	env.mockIdx.releases = []plugin.Release{inception("dead", "Inception 2010 1080p Dead")}
	res, err := env.svc.SearchMovie(context.Background(), mov.ID)
	if err != nil || res.Status != autosearch.StatusGrabbed {
		t.Fatalf("seeding the stalled grab: %+v, %v", res, err)
	}
	old, err := env.q.GetGrabByID(context.Background(), res.Grab.ID)
	if err != nil {
		t.Fatal(err)
	}
	env.mockDL.itemID = "new-hash"
	return old
}

func grabStatus(t *testing.T, env *testEnv, id string) string {
	t.Helper()
	row, err := env.q.GetGrabByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return row.DownloadStatus
}

func TestReplaceGrab_SwapsToAnotherRelease(t *testing.T) {
	env := setup(t)
	old := stalledGrab(t, env)
	// The first two are the stalled release, the second from another indexer.
	env.mockIdx.releases = []plugin.Release{
		inception("dead", "Inception 2010 1080p Dead"),
		inception("dead-elsewhere", "Inception.2010.1080p-Dead"),
		inception("live", "Inception 2010 1080p Live"),
	}
	res, err := env.svc.ReplaceGrab(context.Background(), old)
	if err != nil || res.Status != autosearch.StatusGrabbed || res.Grab.ReleaseTitle != "Inception 2010 1080p Live" {
		t.Fatalf("res = %+v, %v; want the live release", res, err)
	}
	if got := grabStatus(t, env, old.ID); got != "failed" {
		t.Errorf("stalled grab is %q; want failed", got)
	}
	// Asked again for the old torrent, it must not start a third.
	res, err = env.svc.ReplaceGrab(context.Background(), old)
	if err != nil || res.Status != autosearch.StatusSkipped {
		t.Errorf("second replacement = %+v, %v; want skipped", res, err)
	}
}

// Whatever stops the swap, the stalled grab stays the movie's active one.
func TestReplaceGrab_LeavesTheGrabWhenNothingReplacesIt(t *testing.T) {
	live := []plugin.Release{inception("live", "Inception 2010 1080p Live")}
	for name, arrange := range map[string]func(*testEnv){
		"only the stalled release is listed": func(e *testEnv) {
			e.mockIdx.releases = []plugin.Release{inception("dead", "Inception 2010 1080p Dead")}
		},
		"the client refuses the new one": func(e *testEnv) {
			e.mockIdx.releases, e.mockDL.err = live, errors.New("refused")
		},
		"the new one is the same torrent": func(e *testEnv) {
			e.mockIdx.releases, e.mockDL.itemID = live, "OLD-HASH"
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := setup(t)
			old := stalledGrab(t, env)
			arrange(env)
			res, err := env.svc.ReplaceGrab(context.Background(), old)
			if err != nil || res.Status != autosearch.StatusNoMatch {
				t.Fatalf("res = %+v, %v; want no_match", res, err)
			}
			if got := grabStatus(t, env, old.ID); got != old.DownloadStatus {
				t.Errorf("stalled grab went from %q to %q", old.DownloadStatus, got)
			}
		})
	}
}
