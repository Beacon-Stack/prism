package applog_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"

	"github.com/beacon-stack/prism/internal/core/autosearch"
	"github.com/beacon-stack/prism/internal/core/blocklist"
	"github.com/beacon-stack/prism/internal/core/downloader"
	"github.com/beacon-stack/prism/internal/core/downloadhandling"
	"github.com/beacon-stack/prism/internal/core/importer"
	"github.com/beacon-stack/prism/internal/core/indexer"
	"github.com/beacon-stack/prism/internal/core/mediamanagement"
	"github.com/beacon-stack/prism/internal/core/movie"
	"github.com/beacon-stack/prism/internal/core/quality"
	"github.com/beacon-stack/prism/internal/core/queue"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/internal/events"
	"github.com/beacon-stack/prism/internal/ratelimit"
	"github.com/beacon-stack/prism/internal/registry"
	"github.com/beacon-stack/prism/internal/scheduler"
	"github.com/beacon-stack/prism/internal/scheduler/jobs"
	"github.com/beacon-stack/prism/internal/testutil"
	_ "github.com/beacon-stack/prism/plugins/downloaders/haul"
	_ "github.com/beacon-stack/prism/plugins/indexers/torznab"
)

// Keys no log line may ever hold.
const (
	indexerKey = "INDEXERSECRET0123456789"
	brokenKey  = "BROKENSECRET0123456789"
	clientKey  = "CLIENTSECRET0123456789"
	linkKey    = "LINKSECRET0123456789"
	passKey    = "PASSKEYSECRET0123456789"
)

const (
	releaseTitle = "Inception.2010.1080p.BluRay.x264-GROUP"
	infoHash     = "0123456789abcdef0123456789abcdef01234567"
)

// app is Prism from search to import, talking over HTTP to stand-ins for
// two indexers and a Haul. The second indexer fails while broken.
type app struct {
	log     *testutil.LogCapture
	q       *dbgen.Queries
	movie   dbgen.Movie
	library string
	search  *autosearch.Service
	queue   *queue.Service
	logger  *slog.Logger
	broken  atomic.Bool
}

func newApp(t *testing.T) *app {
	t.Helper()
	a := &app{library: filepath.Join(t.TempDir(), "movies")}
	a.broken.Store(true)
	a.logger, a.log = testutil.NewLog(t)
	before := slog.Default()
	slog.SetDefault(a.logger) // where plugins' outbound calls are logged
	t.Cleanup(func() { slog.SetDefault(before) })

	download := filepath.Join(t.TempDir(), "done", releaseTitle+".mkv")
	for _, dir := range []string{a.library, filepath.Dir(download)} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(download, make([]byte, 1024), 0o600); err != nil {
		t.Fatal(err)
	}

	working := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dl" {
			// A plain header: http.Redirect would rewrite the magnet.
			w.Header().Set("Location", "magnet:?xt=urn:btih:"+infoHash+"&tr=http://tracker.example/"+passKey+"/announce")
			w.WriteHeader(http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		fmt.Fprintf(w, `<rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel>
%s%s</channel></rss>`, item(r.Host, releaseTitle, 7516192768), item(r.Host, "Inception.2010.2160p.WEBDL.x265.HDR-SCENE", 21474836480))
	}))
	t.Cleanup(working.Close)
	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if a.broken.Load() {
			// Cut the connection: the error then carries the whole address, key included.
			panic(http.ErrAbortHandler)
		}
		fmt.Fprint(w, `<rss version="2.0"><channel></channel></rss>`)
	}))
	t.Cleanup(flaky.Close)
	haul := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			fmt.Fprintf(w, `{"info_hash":%q}`, infoHash)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"info_hash": infoHash, "name": releaseTitle, "status": "completed", "size": 1024, "downloaded": 1024, "content_path": download,
		})
	}))
	t.Cleanup(haul.Close)

	q, sqlDB := testutil.NewTestDBWithSQL(t)
	a.q = q
	part := func(name string) *slog.Logger { return beaconlog.Component(a.logger, name) }
	bus := events.New(part("events"))
	indexers := indexer.NewService(q, registry.Default, bus, ratelimit.New())
	indexers.SetLogger(part("indexer"))
	clients := downloader.NewService(q, registry.Default, bus)
	clients.SetLogger(part("downloader"))
	blocked := blocklist.NewService(q)
	blocked.SetLogger(part("blocklist"))
	movies := movie.NewService(q, nil, bus, part("movies"), movie.WithDB(sqlDB))
	a.search = autosearch.NewService(indexers, movies, clients, blocked, quality.NewService(q, bus), nil, nil, bus, part("autosearch"))
	a.queue = queue.NewService(q, clients, bus, part("queue"))
	importer.NewService(q, bus, part("importer"), mediamanagement.NewService(q), downloadhandling.NewService(q), nil, sqlDB).Subscribe()

	ctx := context.Background()
	profile := testutil.SeedQualityProfile(t, q)
	now := time.Now().UTC().Format(time.RFC3339)
	lib, err := q.CreateLibrary(ctx, dbgen.CreateLibraryParams{
		ID: "lib-1", Name: "Movies", RootPath: a.library, DefaultQualityProfileID: profile.ID,
		TagsJson: "[]", CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	a.movie = testutil.SeedMovieInLibrary(t, q, lib.ID, profile.ID, func(p *dbgen.CreateMovieParams) { p.MinimumAvailability = "announced" })

	for _, i := range []struct{ name, url, key string }{{"Good", working.URL, indexerKey}, {"Flaky", flaky.URL, brokenKey}} {
		settings, _ := json.Marshal(map[string]string{"url": i.url, "api_key": i.key})
		if _, err := indexers.Create(ctx, indexer.CreateRequest{Name: i.name, Kind: "torznab", Enabled: true, Priority: 1, Settings: settings}); err != nil {
			t.Fatal(err)
		}
	}
	settings, _ := json.Marshal(map[string]string{"url": haul.URL, "api_key": clientKey})
	if _, err := clients.Create(ctx, downloader.CreateRequest{Name: "Haul", Kind: "haul", Enabled: true, Priority: 1, Settings: settings}); err != nil {
		t.Fatal(err)
	}
	return a
}

func item(host, title string, size int) string {
	return fmt.Sprintf(`<item><title>%[2]s</title><guid isPermaLink="false">http://%[1]s/%[2]s</guid><pubDate>%[4]s</pubDate>
<enclosure url="http://%[1]s/dl?file=%[2]s&amp;apikey=%[5]s" length="%[3]d" type="application/x-bittorrent"/><torznab:attr name="size" value="%[3]d"/><torznab:attr name="seeders" value="50"/></item>`,
		host, title, size, time.Now().Add(-24*time.Hour).UTC().Format(time.RFC1123Z), linkKey)
}

// one returns the only line with msg and fields.
func (a *app) one(t *testing.T, msg string, fields ...any) beaconlog.Entry {
	t.Helper()
	got := a.log.Find(msg, fields...)
	if len(got) != 1 {
		t.Fatalf("%d lines %q with %v, want 1. Log:\n%s", len(got), msg, fields, a.log.Text())
	}
	return got[0]
}

func (a *app) searchMovie(t *testing.T) *autosearch.Result {
	t.Helper()
	res, err := a.search.SearchMovie(context.Background(), a.movie.ID)
	if err != nil {
		t.Fatalf("SearchMovie: %v", err)
	}
	return res
}

func (a *app) download(t *testing.T) {
	t.Helper()
	if err := a.queue.PollAndUpdate(context.Background()); err != nil {
		t.Fatalf("PollAndUpdate: %v", err)
	}
	// The import runs from the event bus, in the background.
	for range 200 {
		if len(a.log.Find("import finished")) > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the download was never imported. Log:\n%s", a.log.Text())
}

// One id finds everything that happened to a release: what was grabbed,
// that it finished downloading, and where it was put.
func TestStory_OneGrabIDFromGrabToImport(t *testing.T) {
	a := newApp(t)
	res := a.searchMovie(t)
	if res.Grab == nil {
		t.Fatalf("nothing grabbed: %+v. Log:\n%s", res, a.log.Text())
	}
	a.download(t)

	for msg, component := range map[string]string{
		"release grabbed":    "indexer",
		"download completed": "queue",
		"import started":     "importer",
		"import finished":    "importer",
	} {
		e := a.one(t, msg, "grab_id", res.Grab.ID, "movie_id", a.movie.ID, "component", component)
		if e.Level != "info" && e.Level != "INFO" {
			t.Errorf("%q is at %s, want INFO", msg, e.Level)
		}
	}

	done := a.one(t, "import finished")
	if dst := fmt.Sprint(done.Fields["destination"]); !strings.HasPrefix(dst, a.library) {
		t.Errorf("import finished says destination %q, want a path in the library", dst)
	}
	a.one(t, "search finished: grabbed a release", "movie_id", a.movie.ID, "trigger", "automatic")
	// The release that lost is explained at DEBUG.
	if len(a.log.Find("release rejected", "movie_id", a.movie.ID)) == 0 {
		t.Error("no line says why the 2160p release was not taken")
	}
}

// A failing indexer is one WARN when it starts, nothing while it goes on,
// and one line when it answers again. The working one is never named.
func TestStory_FailingIndexerSaysSoOnce(t *testing.T) {
	a := newApp(t)
	for range 3 {
		a.searchMovie(t)
	}
	var warned int
	for _, e := range a.log.AtLeast(slog.LevelWarn) {
		if e.Message != "indexer failed" {
			t.Errorf("unexpected line at %s: %q", e.Level, e.Message)
			continue
		}
		warned++
		if e.Fields["indexer"] != "Flaky" {
			t.Errorf("the failing indexer is named %v, want Flaky", e.Fields["indexer"])
		}
	}
	if warned != 1 {
		t.Errorf("%d warnings for three failed searches, want 1", warned)
	}

	a.broken.Store(false)
	a.searchMovie(t)
	a.one(t, "indexer answers again", "indexer", "Flaky")
}

// No key reaches the log, even at DEBUG and even when an error repeats
// the address it was sent to.
func TestStory_NoSecretsInTheLog(t *testing.T) {
	a := newApp(t)
	a.searchMovie(t)
	a.download(t)

	text := a.log.Text()
	if len(a.log.Find("outbound call", "component", "indexer")) == 0 || len(a.log.Find("outbound call", "component", "downloader")) == 0 {
		t.Fatalf("outbound calls were not logged, so this test proves nothing. Log:\n%s", text)
	}
	for _, secret := range []string{indexerKey, brokenKey, clientKey, linkKey, passKey, "apikey="} {
		if strings.Contains(text, secret) {
			t.Errorf("the log holds %q", secret)
		}
	}
}

// A task that finds nothing to do is not worth a line at INFO.
func TestStory_IdleTaskIsQuiet(t *testing.T) {
	logger, log := testutil.NewLog(t)
	q := testutil.NewTestDB(t)
	bus := events.New(logger)
	svc := queue.NewService(q, downloader.NewService(q, registry.New(), bus), bus, logger)
	sched := scheduler.New(logger)
	sched.Add(jobs.QueuePoll(svc, time.Minute, logger))

	if err := sched.RunNow(context.Background(), "queue_poll"); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		if len(log.Find("task finished")) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	done := log.Find("task finished", "task", "queue_poll")
	if len(done) != 1 {
		t.Fatalf("task finished logged %d times, want 1 (at DEBUG)", len(done))
	}
	if id, _ := done[0].Fields["run_id"].(string); id == "" {
		t.Error("task finished has no run_id")
	}
	if loud := log.AtLeast(slog.LevelInfo); len(loud) != 0 {
		t.Errorf("an idle task logged %d lines at INFO or above, first %q", len(loud), loud[0].Message)
	}
}
