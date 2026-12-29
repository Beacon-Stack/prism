package appmetrics_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/beacon-stack/pulse/pkg/metrics"

	"github.com/beacon-stack/prism/internal/api"
	"github.com/beacon-stack/prism/internal/api/ws"
	"github.com/beacon-stack/prism/internal/appmetrics"
	"github.com/beacon-stack/prism/internal/availability"
	"github.com/beacon-stack/prism/internal/config"
	"github.com/beacon-stack/prism/internal/core/downloader"
	"github.com/beacon-stack/prism/internal/core/health"
	"github.com/beacon-stack/prism/internal/core/indexer"
	"github.com/beacon-stack/prism/internal/core/library"
	"github.com/beacon-stack/prism/internal/core/mediaserver"
	"github.com/beacon-stack/prism/internal/core/movie"
	"github.com/beacon-stack/prism/internal/core/queue"
	"github.com/beacon-stack/prism/internal/core/stats"
	"github.com/beacon-stack/prism/internal/events"
	"github.com/beacon-stack/prism/internal/ratelimit"
	"github.com/beacon-stack/prism/internal/registry"
	"github.com/beacon-stack/prism/internal/scheduler"
	"github.com/beacon-stack/prism/internal/testutil"
	"github.com/beacon-stack/prism/internal/testutil/mock"
	"github.com/beacon-stack/prism/pkg/plugin"
)

const apiKey = "test-api-key-12345"

// clientPassword is in a download client's settings, to check it stays
// out of the scrape.
const clientPassword = "hunter2-client-password"

// fakeIndexer answers a search with two releases, or fails when its
// settings say so.
type fakeIndexer struct{ broken bool }

func (f fakeIndexer) Name() string              { return "fake" }
func (f fakeIndexer) Protocol() plugin.Protocol { return plugin.ProtocolTorrent }
func (f fakeIndexer) Capabilities(context.Context) (plugin.Capabilities, error) {
	return plugin.Capabilities{SearchAvailable: true}, nil
}
func (f fakeIndexer) Search(context.Context, plugin.SearchQuery) ([]plugin.Release, error) {
	if f.broken {
		return nil, errors.New("site is down")
	}
	return []plugin.Release{{GUID: "1", Title: "Secret.Title.2020"}, {GUID: "2", Title: "Other.2020"}}, nil
}
func (f fakeIndexer) GetRecent(context.Context) ([]plugin.Release, error) { return nil, nil }
func (f fakeIndexer) Test(context.Context) error {
	if f.broken {
		return errors.New("site is down")
	}
	return nil
}

type app struct {
	*httptest.Server
	bus      *events.Bus
	indexers *indexer.Service
	clients  *downloader.Service
	queue    *queue.Service
	health   *health.Service
	sched    *scheduler.Scheduler
}

// server is Prism with a small library, wired the way main wires it.
func server(t *testing.T) app {
	t.Helper()
	ctx := context.Background()
	q, sqlDB := testutil.NewTestDBWithSQL(t)
	root := t.TempDir() // an empty folder: readable, but nothing in it
	const hd = `{"resolution":"1080p","source":"bluray","codec":"x264","hdr":"none"}`
	const sd = `{"resolution":"480p","source":"dvd","codec":"x264","hdr":"none"}`
	for _, stmt := range []string{
		`INSERT INTO quality_profiles (id, name, cutoff_json, created_at, updated_at) VALUES ('p1', 'HD', '` + hd + `', '', '')`,
		`INSERT INTO libraries (id, name, root_path, default_quality_profile_id, min_free_space_gb, created_at, updated_at) VALUES
			('l1', 'Films', '` + root + `', 'p1', 5, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z'),
			('l2', 'Unmounted', '/nowhere/at/all', 'p1', 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO movies (id, tmdb_id, title, original_title, year, status, monitored, library_id, quality_profile_id, path, added_at, updated_at, minimum_availability, held_since) VALUES
			('m1', 1, 'Good', 'Good', 2001, 'downloaded', TRUE,  'l1', 'p1', '/x/1', '', '', 'released', NULL),
			('m2', 2, 'Poor', 'Poor', 2002, 'downloaded', TRUE,  'l1', 'p1', '/x/2', '', '', 'released', NULL),
			('m3', 3, 'Want', 'Want', 2003, 'released',   TRUE,  'l1', 'p1', NULL,   '', '', 'released', NULL),
			('m4', 4, 'Soon', 'Soon', 2030, 'announced',  TRUE,  'l1', 'p1', NULL,   '', '', 'in_cinemas', NULL),
			('m5', 5, 'Held', 'Held', 2005, 'missing',    FALSE, 'l1', 'p1', NULL,   '', '', 'released', '2026-01-01T00:00:00Z'),
			('m6', 6, 'Odd',  'Odd',  2006, 'released',   FALSE, 'l1', 'p1', NULL,   '', '', 'made up by a client', NULL)`,
		`INSERT INTO movie_files (id, movie_id, path, size_bytes, quality_json, imported_at, indexed_at, mediainfo_json) VALUES
			('f1', 'm1', '/x/1/a.mkv', 3000, '` + hd + `', '', '', '{}'),
			('f2', 'm2', '/x/2/a.avi', 1000, '` + sd + `', '', '', '')`,
		`INSERT INTO library_file_candidates (library_id, file_path, scanned_at) VALUES ('l1', '/x/stray.mkv', '')`,
		`INSERT INTO indexer_configs (id, name, kind, enabled, settings, created_at, updated_at) VALUES
			('i1', 'Alpha', 'torznab', TRUE,  '{}', '', ''),
			('i2', 'Beta',  'torznab', TRUE,  '{"broken":true}', '', ''),
			('i3', 'Gamma', 'newznab', FALSE, '{}', '', '')`,
		`INSERT INTO indexer_seed_checks (indexer_id, release_guid, advertised, verified, checked_at) VALUES
			('i1', 'a', 100, 25, '` + time.Now().UTC().Format(time.RFC3339) + `')`,
		`INSERT INTO download_client_configs (id, name, kind, enabled, settings, created_at, updated_at) VALUES
			('d1', 'Haul', 'haul', TRUE, '{"password":"` + clientPassword + `"}', '', '')`,
		`INSERT INTO media_server_configs (id, name, kind, enabled, created_at, updated_at) VALUES ('s1', 'Den', 'plex', TRUE, '', '')`,
		`INSERT INTO import_list_configs (id, name, kind, enabled, created_at, updated_at) VALUES ('t1', 'Popular', 'tmdb_popular', TRUE, '', '')`,
		`INSERT INTO watch_sync_state (media_server_id, last_sync_at) VALUES ('s1', '2026-12-28T12:00:00Z')`,
		`INSERT INTO watch_history (id, movie_id, tmdb_id, watched_at, source) VALUES
			('w1', 'm1', 1, '2026-01-01T00:00:00Z', 'plex'), ('w2', 'm1', 1, '2026-02-01T00:00:00Z', 'plex')`,
		`INSERT INTO grab_history (id, movie_id, indexer_id, release_guid, release_title, protocol, size, downloaded_bytes, download_client_id, client_item_id, grabbed_at, download_status) VALUES
			('g1', 'm1', 'i1', 'a', 'Secret.Title.2020', 'torrent', 3000, 3000, 'd1', 'h1', '2026-12-01T00:00:00Z', 'completed'),
			('g2', 'm2', 'i1', 'b', 'Secret.Title.2020', 'torrent', 1000, 0,    'd1', 'h2', '2026-12-02T00:00:00Z', 'failed'),
			('g3', 'm3', 'i1', 'c', 'Secret.Title.2020', 'torrent', 5000, 1500, 'd1', 'h3', '2026-12-28T12:00:00Z', 'downloading')`,
		`INSERT INTO blocklist (id, movie_id, release_guid, release_title, added_at) VALUES ('b1', 'm2', 'b', 'Secret.Title.2020', '')`,
		`INSERT INTO removal_requests (id, path, size_bytes, created_at) VALUES ('r1', '/x/1/a.mkv', 3000, '')`,
	} {
		if _, err := sqlDB.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}

	m := metrics.New(metrics.Options{App: "prism", Version: "test", BuildTime: "now"})
	logger := m.WrapLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	bus := events.New(logger)
	reg := registry.New()
	reg.RegisterIndexer("torznab", func(raw json.RawMessage) (plugin.Indexer, error) {
		var cfg struct{ Broken bool }
		err := json.Unmarshal(raw, &cfg)
		return fakeIndexer{broken: cfg.Broken}, err
	})
	reg.RegisterDownloader("haul", func(json.RawMessage) (plugin.DownloadClient, error) {
		return &mock.DownloadClient{
			StatusFunc: func(_ context.Context, id string) (plugin.QueueItem, error) {
				return plugin.QueueItem{ClientItemID: id, Status: plugin.StatusDownloading, Downloaded: 1500}, nil
			},
			AddFunc: func(context.Context, plugin.Release) (string, error) { return "h9", nil },
		}, nil
	})

	hub := ws.NewHub(logger)
	movieSvc := movie.NewService(q, nil, bus, logger)
	libSvc := library.NewService(q, bus, nil)
	idxSvc := indexer.NewService(q, reg, bus, ratelimit.New())
	idxSvc.Instrument(m.Registerer())
	dlSvc := downloader.NewService(q, reg, bus)
	dlSvc.Instrument(m.Registerer())
	queueSvc := queue.NewService(q, dlSvc, bus, logger)
	queueSvc.Instrument(m.Registerer())
	healthSvc := health.NewService(libSvc, dlSvc, idxSvc, logger)
	sched := scheduler.New(logger)
	sched.Add(scheduler.Job{Name: "works", Interval: time.Hour, Fn: func(context.Context) error { return nil }})
	sched.Add(scheduler.Job{Name: "breaks", Interval: time.Minute, Fn: func(context.Context) error { return errors.New("no") }})
	sched.Instrument(m.Registerer())
	m.DB(sqlDB, "main")
	appmetrics.Register(m, appmetrics.Deps{
		Q:            q,
		Bus:          bus,
		Movies:       movieSvc,
		Stats:        stats.NewService(q, movieSvc),
		Availability: availability.NewService(mediaserver.NewService(q, reg), queueSvc, logger),
		Queue:        queueSvc,
		Indexers:     idxSvc,
		Health:       healthSvc,
		WSClients:    hub.Clients,
	})

	ts := httptest.NewServer(api.NewRouter(api.RouterConfig{
		Auth: config.Secret(apiKey), Logger: logger, StartTime: time.Now(),
		LibraryService: libSvc, MovieService: movieSvc, IndexerService: idxSvc,
		DownloaderService: dlSvc, QueueService: queueSvc, HealthService: healthSvc,
		Scheduler: sched, WSHub: hub, Bus: bus, Metrics: m,
	}))
	t.Cleanup(ts.Close)
	return app{Server: ts, bus: bus, indexers: idxSvc, clients: dlSvc, queue: queueSvc, health: healthSvc, sched: sched}
}

func get(t *testing.T, url string, hdr ...string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

// lacking returns the wanted lines body does not have, each with the
// lines there are for the same metric.
func lacking(body string, lines ...string) []string {
	have := strings.Split(body, "\n")
	var out []string
next:
	for _, want := range lines {
		name, _, _ := strings.Cut(want, "{")
		var near []string
		for _, line := range have {
			if line == want {
				continue next
			}
			if strings.HasPrefix(line, name+"{") {
				near = append(near, "    "+line)
			}
		}
		out = append(out, "no line\n  "+want+"\n  among\n"+strings.Join(near, "\n"))
	}
	return out
}

// has waits for the lines: tasks and event handlers run on their own
// goroutines.
func has(t *testing.T, url string, lines ...string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		code, body := get(t, url+"/metrics", "X-Api-Key", apiKey)
		if code != http.StatusOK {
			t.Fatalf("/metrics = %d %s", code, body)
		}
		missing := lacking(body, lines...)
		if len(missing) == 0 {
			return body
		}
		if time.Now().After(deadline) {
			t.Fatal(strings.Join(missing, "\n"))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestMetrics_PrismFigures(t *testing.T) {
	a := server(t)
	ctx := context.Background()
	// A scrape keeps what it counted for ten seconds, so everything it
	// should see happens first.
	if _, err := a.indexers.Search(ctx, plugin.SearchQuery{Query: "x"}, nil); err == nil {
		t.Fatal("the broken indexer did not fail the search")
	}
	if _, _, err := a.clients.Add(ctx, plugin.Release{Protocol: plugin.ProtocolTorrent}, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.clients.Add(ctx, plugin.Release{Protocol: plugin.ProtocolNZB}, nil); err == nil {
		t.Fatal("a release no client can take was taken")
	}
	if err := a.queue.PollAndUpdate(ctx); err != nil {
		t.Fatal(err)
	}
	a.health.Check(ctx)
	for _, task := range []string{"works", "breaks"} {
		if err := a.sched.RunNow(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	a.bus.Publish(ctx, events.Event{Type: events.TypeGrabStarted})
	a.bus.Publish(ctx, events.Event{Type: events.TypeDownloadDone})
	a.bus.Publish(ctx, events.Event{Type: events.TypeGrabFailed, Data: map[string]any{"grab_id": "g2"}})
	a.bus.Publish(ctx, events.Event{Type: events.TypeGrabFailed}) // refused, never downloaded
	a.bus.Publish(ctx, events.Event{Type: events.TypeMovieAdded})
	get(t, a.URL+"/health")

	body := has(t, a.URL,
		// The library
		`prism_movies{app="prism",minimum_availability="released",monitored="true",status="downloaded"} 2`,
		`prism_movies{app="prism",minimum_availability="in_cinemas",monitored="true",status="announced"} 1`,
		`prism_movies{app="prism",minimum_availability="other",monitored="false",status="released"} 1`,
		`prism_movies_with_file{app="prism"} 2`,
		`prism_movies_missing{app="prism"} 2`,
		`prism_movies_cutoff_unmet{app="prism"} 1`,
		`prism_movies_held{app="prism"} 1`,
		`prism_movie_files_unscanned{app="prism"} 1`,
		`prism_edition_mismatches{app="prism"} 0`,
		`prism_movies_by_availability{app="prism",state="downloaded"} 2`,
		`prism_movies_by_availability{app="prism",state="downloading"} 1`,
		`prism_movies_by_availability{app="prism",state="upcoming"} 1`,
		`prism_movies_by_availability{app="prism",state="missing"} 1`,
		`prism_movies_by_availability{app="prism",state="unmonitored"} 1`,
		`prism_movies_by_availability{app="prism",state="available"} 0`,
		`prism_movies_by_quality{app="prism",resolution="1080p",source="bluray"} 1`,
		`prism_movies_by_quality{app="prism",resolution="480p",source="dvd"} 1`,
		`prism_libraries{app="prism"} 2`,
		`prism_library_info{app="prism",library="Films",library_id="l1"} 1`,
		`prism_library_movies{app="prism",library_id="l1"} 6`,
		`prism_library_files{app="prism",library_id="l1"} 2`,
		`prism_library_files_bytes{app="prism",library_id="l1"} 4000`,
		`prism_library_files_bytes{app="prism",library_id="l2"} 0`,
		`prism_library_untracked_files{app="prism",library_id="l1"} 1`,
		`prism_library_min_free_bytes{app="prism",library_id="l1"} 5.36870912e+09`,
		`prism_library_disk_readable{app="prism",library_id="l1"} 1`,
		`prism_library_disk_readable{app="prism",library_id="l2"} 0`,
		`prism_movies_watched{app="prism"} 1`,
		`prism_watch_history_plays{app="prism"} 2`,

		// Downloads
		`prism_queue_items{app="prism",status="downloading"} 1`,
		`prism_queue_items{app="prism",status="queued"} 0`,
		`prism_queue_size_bytes{app="prism"} 5000`,
		`prism_queue_downloaded_bytes{app="prism"} 1500`,
		`prism_queue_measured_items{app="prism"} 0`,
		`prism_queue_oldest_grab_timestamp_seconds{app="prism"} 1.7984592e+09`,
		`prism_grab_history{app="prism",protocol="torrent",status="completed"} 1`,
		`prism_grab_history{app="prism",protocol="torrent",status="failed"} 1`,
		`prism_indexer_grab_history{app="prism",indexer_id="i1",status="completed"} 1`,
		`prism_blocklist_releases{app="prism"} 1`,
		`prism_removal_requests{app="prism",status="pending"} 1`,
		`prism_removal_requests{app="prism",status="removed"} 0`,
		`prism_grabs_total{app="prism"} 1`,
		`prism_downloads_total{app="prism",outcome="completed"} 1`,
		`prism_downloads_total{app="prism",outcome="failed"} 1`,
		`prism_movie_changes_total{app="prism",change="added"} 1`,
		`prism_download_client_submissions_total{app="prism",download_client_id="d1",outcome="ok"} 1`,
		`prism_download_client_submissions_total{app="prism",download_client_id="none",outcome="no_client"} 1`,
		`prism_download_client_status_checks_total{app="prism",download_client_id="d1",outcome="ok"} 1`,

		// Indexers
		`prism_indexers{app="prism",enabled="true",kind="torznab"} 2`,
		`prism_indexers{app="prism",enabled="false",kind="newznab"} 1`,
		`prism_indexer_info{app="prism",enabled="true",indexer="Alpha",indexer_id="i1",kind="torznab"} 1`,
		`prism_indexer_searches_total{app="prism",indexer_id="i1",outcome="ok",type="search"} 1`,
		`prism_indexer_searches_total{app="prism",indexer_id="i2",outcome="failed",type="search"} 1`,
		`prism_indexer_search_results_total{app="prism",indexer_id="i1",type="search"} 2`,
		`prism_indexer_search_duration_seconds_count{app="prism",indexer_id="i1",type="search"} 1`,
		`prism_indexer_struggling{app="prism",indexer_id="i1"} 0`,
		`prism_indexer_seed_checks{app="prism",indexer_id="i1"} 1`,
		`prism_indexer_seed_accuracy_ratio{app="prism",indexer_id="i1"} 0.25`,

		// The rest of the setup
		`prism_download_client_info{app="prism",download_client="Haul",download_client_id="d1",enabled="true",kind="haul"} 1`,
		`prism_media_server_info{app="prism",enabled="true",kind="plex",media_server="Den",media_server_id="s1"} 1`,
		`prism_media_server_last_watch_sync_timestamp_seconds{app="prism",media_server_id="s1"} 1.7984592e+09`,
		`prism_import_list_info{app="prism",enabled="true",import_list="Popular",import_list_id="t1",kind="tmdb_popular"} 1`,
		`prism_quality_profiles{app="prism"} 1`,
		`prism_tmdb_configured{app="prism"} 0`,
		`prism_trakt_configured{app="prism"} 0`,
		`prism_websocket_clients{app="prism"} 0`,

		// Health, as last checked: one library is empty and the other
		// gone, one of two indexers is down
		`prism_health_check_status{app="prism",check="library_paths",status="degraded"} 1`,
		`prism_health_check_status{app="prism",check="indexers",status="degraded"} 1`,
		`prism_health_check_status{app="prism",check="download_clients",status="healthy"} 1`,
		`prism_health_check_status{app="prism",check="download_clients",status="unhealthy"} 0`,
		`prism_indexer_up{app="prism",indexer_id="i1"} 1`,
		`prism_indexer_up{app="prism",indexer_id="i2"} 0`,
		`prism_download_client_up{app="prism",download_client_id="d1"} 1`,
		`prism_library_up{app="prism",library_id="l2"} 0`,

		// Scheduled tasks
		`prism_task_runs_total{app="prism",outcome="ok",task="works"} 1`,
		`prism_task_runs_total{app="prism",outcome="failed",task="works"} 0`,
		`prism_task_runs_total{app="prism",outcome="failed",task="breaks"} 1`,
		`prism_task_running{app="prism",task="works"} 0`,
		`prism_task_interval_seconds{app="prism",task="breaks"} 60`,

		// The core every app has
		`beacon_http_requests_total{app="prism",method="GET",route="/health",status="200"} 1`,
		`beacon_db_open_connections{app="prism",db_name="main"} 1`,
		`beacon_metrics_collect_success{app="prism",collector="movies"} 1`,
	)

	if strings.Contains(body, `prism_library_free_bytes{app="prism",library_id="l2"}`) {
		t.Error("free space is given for a disk that could not be read")
	}
	if strings.Contains(body, `prism_task_last_success_timestamp_seconds{app="prism",task="breaks"}`) {
		t.Error("a task that only failed has a last success")
	}
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "beacon_metrics_collect_success{") && !strings.HasSuffix(line, " 1") {
			t.Errorf("a group of figures could not be read: %s", line)
		}
	}
	// Names of what is set up are fine; what is in the library, where it
	// is, and how to get into anything are not.
	for _, private := range []string{apiKey, clientPassword, "Secret.Title", "/x/", "/nowhere", "made up by a client"} {
		if strings.Contains(body, private) {
			t.Errorf("%q is in the scrape", private)
		}
	}
}

// Before the first health check nothing is known, and the scrape does not
// claim otherwise. A check whose caller left is not a result.
func TestMetrics_NoHealthUntilChecked(t *testing.T) {
	a := server(t)
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	a.health.Check(gone)
	if _, body := get(t, a.URL+"/metrics"); strings.Contains(body, "prism_health_") || strings.Contains(body, "prism_indexer_up") {
		t.Error("health is reported before anything was checked")
	}
}

// /metrics describes the library and names the services in use, so it is
// behind the gate like the rest of the API: an address that is not local
// gets nothing without the key.
func TestMetrics_NeedsTheSameAccessAsTheAPI(t *testing.T) {
	a := server(t)
	outside := []string{"X-Forwarded-For", "203.0.113.9"}
	for _, path := range []string{"/metrics", "/api/v1/tasks"} {
		if code, body := get(t, a.URL+path, outside...); code != http.StatusUnauthorized || strings.Contains(body, "prism_") {
			t.Errorf("a stranger got %d from %s: %.80s", code, path, body)
		}
		if code, _ := get(t, a.URL+path, append(outside, "X-Api-Key", "wrong")...); code != http.StatusUnauthorized {
			t.Errorf("a wrong key got %d from %s", code, path)
		}
		if code, body := get(t, a.URL+path, append(outside, "X-Api-Key", apiKey)...); code != http.StatusOK || strings.Contains(body, apiKey) {
			t.Errorf("the right key got %d from %s", code, path)
		}
		// What Prometheus can send without custom headers: params: {apikey: [...]}.
		if code, body := get(t, a.URL+path+"?apikey="+apiKey, outside...); code != http.StatusOK || strings.Contains(body, apiKey) {
			t.Errorf("?apikey= got %d from %s", code, path)
		}
		// A scraper on the same machine or network needs no key.
		if code, _ := get(t, a.URL+path); code != http.StatusOK {
			t.Errorf("a local caller got %d from %s", code, path)
		}
	}
}
