package jobs

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/beacon-stack/prism/internal/applog"
	"github.com/beacon-stack/prism/internal/core/autosearch"
	"github.com/beacon-stack/prism/internal/core/downloader"
	"github.com/beacon-stack/prism/internal/core/indexer"
	"github.com/beacon-stack/prism/internal/core/quality"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/internal/events"
	"github.com/beacon-stack/prism/internal/ratelimit"
	"github.com/beacon-stack/prism/internal/registry"
	"github.com/beacon-stack/prism/internal/testutil"
	"github.com/beacon-stack/prism/pkg/plugin"
)

type rssIndexer struct{ releases []plugin.Release }

func (r *rssIndexer) Name() string                 { return "rss-mock" }
func (r *rssIndexer) Protocol() plugin.Protocol    { return plugin.ProtocolTorrent }
func (r *rssIndexer) Test(_ context.Context) error { return nil }
func (r *rssIndexer) Capabilities(_ context.Context) (plugin.Capabilities, error) {
	return plugin.Capabilities{}, nil
}
func (r *rssIndexer) Search(_ context.Context, _ plugin.SearchQuery) ([]plugin.Release, error) {
	return r.releases, nil
}
func (r *rssIndexer) GetRecent(_ context.Context) ([]plugin.Release, error) { return r.releases, nil }

type rssDownloader struct{ added int }

func (d *rssDownloader) Name() string                 { return "rss-dl" }
func (d *rssDownloader) Protocol() plugin.Protocol    { return plugin.ProtocolTorrent }
func (d *rssDownloader) Test(_ context.Context) error { return nil }
func (d *rssDownloader) Add(_ context.Context, _ plugin.Release) (string, error) {
	d.added++
	return "item-1", nil
}
func (d *rssDownloader) Status(_ context.Context, _ string) (plugin.QueueItem, error) {
	return plugin.QueueItem{}, nil
}
func (d *rssDownloader) GetQueue(_ context.Context) ([]plugin.QueueItem, error) { return nil, nil }
func (d *rssDownloader) Remove(_ context.Context, _ string, _ bool) error       { return nil }

// A movie whose file was removed through a removal request is held: RSS
// sync, which runs every 15 minutes, must not fetch it again even though
// it is monitored, has no file and a matching release turns up.
func TestRSSSync_SkipsHeldMovie(t *testing.T) {
	for _, held := range []bool{false, true} {
		q := testutil.NewTestDB(t)
		ctx := context.Background()
		logger := slog.Default()
		bus := events.New(logger)
		idx := &rssIndexer{releases: []plugin.Release{{
			GUID: "g1", Title: "Inception 2010 1080p BluRay x264", Protocol: plugin.ProtocolTorrent,
			DownloadURL: "http://x/1", Seeds: 50,
			Quality: plugin.Quality{Resolution: "1080p", Source: "bluray", Codec: "x264"},
		}}}
		dl := &rssDownloader{}
		reg := registry.New()
		reg.RegisterIndexer("rss-mock", func(json.RawMessage) (plugin.Indexer, error) { return idx, nil })
		reg.RegisterDownloader("rss-dl", func(json.RawMessage) (plugin.DownloadClient, error) { return dl, nil })
		now := time.Now().UTC().Format(time.RFC3339)
		if _, err := q.CreateIndexerConfig(ctx, dbgen.CreateIndexerConfigParams{
			ID: uuid.NewString(), Name: "i", Kind: "rss-mock", Enabled: true, Priority: 1, Settings: "{}",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := q.CreateDownloadClientConfig(ctx, dbgen.CreateDownloadClientConfigParams{
			ID: uuid.NewString(), Name: "d", Kind: "rss-dl", Enabled: true, Priority: 1, Settings: "{}",
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		m := testutil.SeedMovie(t, q, func(p *dbgen.CreateMovieParams) { p.MinimumAvailability = "announced" })
		if held {
			if err := q.HoldMovie(ctx, dbgen.HoldMovieParams{HeldSince: &now, ID: m.ID}); err != nil {
				t.Fatal(err)
			}
		}

		grabbed, err := runRSSSync(ctx, indexer.NewService(q, reg, bus, ratelimit.New()),
			downloader.NewService(q, reg, bus), quality.NewService(q, bus), q, logger,
			&rssTally{rejected: map[autosearch.SkipReason]int{}, failures: applog.NewFailures(logger)})
		if err != nil {
			t.Fatal(err)
		}
		want := 1
		if held {
			want = 0
		}
		if grabbed != want || dl.added != want {
			t.Errorf("held=%v: grabbed %d, sent %d to the client; want %d", held, grabbed, dl.added, want)
		}
	}
}
