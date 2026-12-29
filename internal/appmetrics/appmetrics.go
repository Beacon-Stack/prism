// Package appmetrics adds Prism's own figures to what /metrics serves:
// the library, the downloads, and the services Prism depends on. The
// figures every Beacon app has in common (requests, log lines, memory)
// come from pulse/pkg/metrics.
//
// What is here is read when the metrics are asked for, or counted from
// events. Calls to other systems are counted where they are made, by the
// Instrument method of the service that makes them (internal/instrument).
//
// Label values must come from a small fixed set. A title, path, release
// name, user or address is never one. Something set up in Prism (an
// indexer, a library) is labelled by id, and a prism_..._info metric
// gives the id its name.
package appmetrics

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/beacon-stack/pulse/pkg/metrics"

	"github.com/beacon-stack/prism/internal/availability"
	"github.com/beacon-stack/prism/internal/core/health"
	"github.com/beacon-stack/prism/internal/core/indexer"
	"github.com/beacon-stack/prism/internal/core/library"
	"github.com/beacon-stack/prism/internal/core/mediainfo"
	"github.com/beacon-stack/prism/internal/core/movie"
	"github.com/beacon-stack/prism/internal/core/queue"
	"github.com/beacon-stack/prism/internal/core/stats"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/internal/events"
)

// Deps is where the figures are read from. Q is required; anything else
// that is nil is left out.
type Deps struct {
	Q            dbgen.Querier
	Bus          *events.Bus
	Movies       *movie.Service
	Stats        *stats.Service
	Availability *availability.Service
	Queue        *queue.Service
	Indexers     *indexer.Service
	Health       *health.Service
	MediaInfo    *mediainfo.Service
	// WSClients is how many browsers hold a live-update connection.
	WSClients func() int
	// TraktConfigured is whether there is a client ID.
	TraktConfigured bool
}

// Register adds Prism's figures to m.
func Register(m *metrics.Registry, d Deps) {
	if m == nil {
		return
	}
	// Separate snapshots, so one that cannot be read leaves the others.
	m.Snapshot("movies", d.movies)
	m.Snapshot("libraries", d.libraries)
	disks := &diskReader{free: library.DiskFree, timeout: 3 * time.Second}
	m.Snapshot("disks", func(ctx context.Context, s *metrics.Set) error { return d.disks(ctx, s, disks) })
	m.Snapshot("history", d.history)
	m.Snapshot("setup", d.setup)
	m.Snapshot("watched", d.watched)
	if d.Stats != nil {
		m.Snapshot("quality", d.quality)
	}
	if d.Availability != nil {
		m.Snapshot("availability", d.availability)
		m.Gauge("prism_media_server_movies", "Movies the media servers held when last read.", func() float64 { return float64(d.Availability.Known()) })
	}
	if d.Queue != nil {
		m.Snapshot("queue", d.queue)
	}
	if d.Indexers != nil {
		m.Snapshot("indexers", d.indexers)
	}
	if d.Health != nil {
		m.Snapshot("health", d.health)
	}
	if d.WSClients != nil {
		m.Gauge("prism_websocket_clients", "Browsers holding a live-update connection.", func() float64 { return float64(d.WSClients()) })
	}
	if d.MediaInfo != nil {
		m.Gauge("prism_ffprobe_available", "1 when ffprobe was found, so movie files can be scanned.", func() float64 { return flag(d.MediaInfo.Available()) })
	}
	if d.Movies != nil {
		m.Gauge("prism_tmdb_configured", "1 when there is a TMDB key; without one nothing can be looked up or added.", func() float64 { return flag(d.Movies.HasMetadataProvider()) })
	}
	m.Gauge("prism_trakt_configured", "1 when there is a Trakt client ID, which Trakt import lists need.", func() float64 { return flag(d.TraktConfigured) })
	if d.Bus != nil {
		countEvents(m.Registerer(), d.Bus)
	}
}

// countEvents counts what is announced on the event bus. The tables that
// record the same things lose rows when a movie is deleted, so they
// cannot serve as counters.
func countEvents(reg prometheus.Registerer, bus *events.Bus) {
	grabs := prometheus.NewCounter(prometheus.CounterOpts{
		Name: "prism_grabs_total",
		Help: "Releases sent to a download client and recorded in the history.",
	})
	downloads := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "prism_downloads_total",
		Help: "Downloads that ended, as the download client reported it (completed, failed).",
	}, []string{"outcome"})
	changes := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "prism_movie_changes_total",
		Help: "Movies added to, updated in and deleted from the library.",
	}, []string{"change"})
	reg.MustRegister(grabs, downloads, changes)
	for _, outcome := range []string{"completed", "failed"} {
		downloads.WithLabelValues(outcome)
	}
	for _, change := range []string{"added", "updated", "deleted"} {
		changes.WithLabelValues(change)
	}
	bus.Subscribe(func(_ context.Context, e events.Event) {
		switch e.Type {
		case events.TypeGrabStarted:
			grabs.Inc()
		case events.TypeDownloadDone:
			downloads.WithLabelValues("completed").Inc()
		case events.TypeGrabFailed:
			// Without a grab the client refused the release and nothing
			// was downloaded: prism_download_client_submissions_total
			// has that.
			if id, _ := e.Data["grab_id"].(string); id != "" {
				downloads.WithLabelValues("failed").Inc()
			}
		case events.TypeMovieAdded:
			changes.WithLabelValues("added").Inc()
		case events.TypeMovieUpdated:
			changes.WithLabelValues("updated").Inc()
		case events.TypeMovieDeleted:
			changes.WithLabelValues("deleted").Inc()
		default:
			// Counted where it happens, or not a figure worth having.
		}
	})
}

func flag(on bool) float64 {
	if on {
		return 1
	}
	return 0
}

func yesNo(on bool) string {
	if on {
		return "true"
	}
	return "false"
}

// oneOf returns v when it is one of the values the label is meant to
// have, else "other": the columns these come from are free text, and an
// API client can put anything in some of them.
func oneOf(v string, known []string) string {
	for _, k := range known {
		if v == k {
			return v
		}
	}
	return "other"
}
