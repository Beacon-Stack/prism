package v1

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/beacon-stack/prism/internal/core/autosearch"
	"github.com/beacon-stack/prism/internal/core/blocklist"
	"github.com/beacon-stack/prism/internal/core/indexer"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/internal/testutil"
	"github.com/beacon-stack/prism/pkg/plugin"
)

const stalledHash = "e153b91ee97f0908aee5fd6b9ac1b77340543365"

// fakeClients stands in for the download clients and records what was
// removed.
type fakeClients struct {
	plugin.DownloadClient
	removed     []string
	deleteFiles bool
	fail        error
}

func (f *fakeClients) ClientFor(context.Context, string) (plugin.DownloadClient, error) {
	return f, f.fail
}

func (f *fakeClients) Remove(_ context.Context, id string, deleteFiles bool) error {
	f.removed = append(f.removed, id)
	f.deleteFiles = deleteFiles
	return nil
}

type researchEnv struct {
	q       *dbgen.Queries
	grabs   *indexer.Service
	blocked *blocklist.Service
	clients *fakeClients
	movie   dbgen.Movie
	grab    dbgen.GrabHistory
	// searched holds the movie ids searched.
	searched []string
	answer   *autosearch.Result
	deps     researchDeps
}

// newResearchEnv seeds one movie whose only grab is a stalled torrent.
func newResearchEnv(t *testing.T) *researchEnv {
	t.Helper()
	q := testutil.NewTestDB(t)
	e := &researchEnv{
		q: q, grabs: indexer.NewService(q, nil, nil, nil), blocked: blocklist.NewService(q),
		clients: &fakeClients{}, movie: testutil.SeedMovie(t, q),
	}
	ctx := context.Background()
	var err error
	e.grab, err = e.grabs.Grab(ctx, e.movie.ID, "", plugin.Release{
		GUID: "guid-stalled", Title: "Inception.2010.2160p.REMUX-DEAD", Protocol: plugin.ProtocolTorrent, Size: 1000,
	}, "", stalledHash, "")
	if err != nil {
		t.Fatal(err)
	}
	// The grab went to a client. Its id is set here, past the foreign
	// key, because the test has no client row.
	client := "client-1"
	e.grab.DownloadClientID = &client
	e.answer = &autosearch.Result{
		MovieID: e.movie.ID, Status: autosearch.StatusGrabbed,
		Grab: &autosearch.GrabInfo{ReleaseTitle: "Inception.2010.1080p.BluRay-ALIVE"},
	}
	e.deps = researchDeps{
		grabs: grabsWithClient{e.grabs, &e.grab}, blocklist: e.blocked, clients: e.clients,
		replace: func(ctx context.Context, old dbgen.GrabHistory) (*autosearch.Result, error) {
			e.searched = append(e.searched, old.MovieID)
			if len(e.clients.removed) != 0 {
				t.Error("the stalled torrent was removed before another release was found")
			}
			return e.answer, nil
		},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	return e
}

// grabsWithClient answers the lookup with the test's grab, which names
// a download client, and passes everything else to the real service.
type grabsWithClient struct {
	*indexer.Service
	grab *dbgen.GrabHistory
}

func (g grabsWithClient) GrabByClientItemID(ctx context.Context, id string) (dbgen.GrabHistory, error) {
	row, err := g.Service.GrabByClientItemID(ctx, id)
	if err != nil {
		return row, err
	}
	row.DownloadClientID = g.grab.DownloadClientID
	return row, nil
}

func TestResearchByHash_ReplacesTheStalledDownload(t *testing.T) {
	e := newResearchEnv(t)
	ctx := context.Background()

	// Haul may send the hash in capitals.
	body, err := researchByHash(ctx, e.deps, "E153B91EE97F0908AEE5FD6B9AC1B77340543365")
	if err != nil {
		t.Fatal(err)
	}
	if body.Result != "grabbed" || body.ReleaseTitle != "Inception.2010.1080p.BluRay-ALIVE" {
		t.Errorf("body = %+v", body)
	}

	if blocked, _ := e.blocked.IsBlocklisted(ctx, "guid-stalled"); !blocked {
		t.Error("the stalled release was not blocklisted, so the search could pick it again")
	}
	if len(e.clients.removed) != 1 || e.clients.removed[0] != stalledHash {
		t.Errorf("removed from the client: %v; want the stalled torrent", e.clients.removed)
	}
	if e.clients.deleteFiles {
		t.Error("the downloaded data was deleted; it must stay on disk")
	}
	if len(e.searched) != 1 || e.searched[0] != e.movie.ID {
		t.Errorf("searched %v; want the grab's movie", e.searched)
	}
}

func TestResearchByHash_UnknownHashTouchesNothing(t *testing.T) {
	e := newResearchEnv(t)
	_, err := researchByHash(context.Background(), e.deps, "0000000000000000000000000000000000000000")
	if !errors.Is(err, errNoGrabForHash) {
		t.Fatalf("err = %v; want errNoGrabForHash", err)
	}
	if len(e.searched) != 0 || len(e.clients.removed) != 0 {
		t.Errorf("searched %v, removed %v; want nothing done", e.searched, e.clients.removed)
	}
}

// When nothing better is found the stalled download stays as it was.
func TestResearchByHash_NothingBetterChangesNothing(t *testing.T) {
	e := newResearchEnv(t)
	e.answer = &autosearch.Result{MovieID: e.movie.ID, Status: autosearch.StatusNoMatch, Reason: "no releases found from any indexer"}
	body, err := researchByHash(context.Background(), e.deps, stalledHash)
	if err != nil {
		t.Fatal(err)
	}
	if body.Result != "no_match" || body.Reason == "" || body.ReleaseTitle != "" {
		t.Errorf("body = %+v", body)
	}
	if len(e.clients.removed) != 0 {
		t.Errorf("removed %v from the client; want the stalled torrent kept", e.clients.removed)
	}
	if blocked, _ := e.blocked.IsBlocklisted(context.Background(), "guid-stalled"); blocked {
		t.Error("the stalled release was blocklisted though nothing replaced it")
	}
}

// A client that does not answer, or a torrent already gone, must not
// keep the movie from getting another release.
func TestResearchByHash_ClientFailureDoesNotStopTheSearch(t *testing.T) {
	e := newResearchEnv(t)
	e.clients.fail = errors.New("connection refused")
	body, err := researchByHash(context.Background(), e.deps, stalledHash)
	if err != nil {
		t.Fatal(err)
	}
	if body.Result != "grabbed" || len(e.searched) != 1 {
		t.Errorf("body = %+v, searched %v", body, e.searched)
	}
}

// Asking twice for the same torrent finds the release already
// blocklisted; that is not an error.
func TestResearchByHash_AlreadyBlocklistedIsFine(t *testing.T) {
	e := newResearchEnv(t)
	ctx := context.Background()
	if err := e.blocked.Add(ctx, e.movie.ID, "guid-stalled", "x", "", "torrent", 1, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := researchByHash(ctx, e.deps, stalledHash); err != nil {
		t.Fatal(err)
	}
}
