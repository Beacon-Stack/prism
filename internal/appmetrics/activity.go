package appmetrics

import (
	"context"
	"time"

	"github.com/beacon-stack/pulse/pkg/metrics"

	"github.com/beacon-stack/prism/internal/core/health"
	"github.com/beacon-stack/prism/internal/core/removal"
	"github.com/beacon-stack/prism/pkg/plugin"
)

var (
	// The states of a download that is still in the queue.
	queueStatuses = []string{string(plugin.StatusQueued), string(plugin.StatusDownloading), string(plugin.StatusPaused)}
	// Those, and how a download can have ended.
	grabStatuses = append([]string{string(plugin.StatusCompleted), string(plugin.StatusFailed), "removed"}, queueStatuses...)
	protocols    = []string{string(plugin.ProtocolTorrent), string(plugin.ProtocolNZB), string(plugin.ProtocolUnknown)}
)

// queue sums up the downloads in progress.
func (d Deps) queue(ctx context.Context, s *metrics.Set) error {
	items, err := d.Queue.GetQueue(ctx)
	if err != nil {
		return err
	}
	counts := map[string]int{}
	var size, done, rate int64
	var slow, measured int
	var oldest time.Time
	for _, it := range items {
		counts[oneOf(it.Status, queueStatuses)]++
		size += it.Size
		done += it.DownloadedBytes
		if !it.GrabbedAt.IsZero() && (oldest.IsZero() || it.GrabbedAt.Before(oldest)) {
			oldest = it.GrabbedAt
		}
		if it.Health != nil {
			measured++
			rate += it.Health.DownloadRate
			if it.Health.Slow {
				slow++
			}
		}
	}
	for _, status := range append([]string{"other"}, queueStatuses...) {
		s.Gauge("prism_queue_items", "Downloads in progress, by status.", float64(counts[status]), "status", status)
	}
	s.Gauge("prism_queue_size_bytes", "Size of the downloads in progress.", float64(size))
	s.Gauge("prism_queue_downloaded_bytes", "How much of the downloads in progress is in.", float64(done))
	s.Gauge("prism_queue_measured_items", "Downloads whose speed the last poll could read; only Haul tells.", float64(measured))
	s.Gauge("prism_queue_download_rate_bytes_per_second", "Speed of the measured downloads together, at the last poll.", float64(rate))
	s.Gauge("prism_queue_slow_items", "Measured downloads that are not moving, or would take more than 8 hours.", float64(slow))
	if !oldest.IsZero() {
		s.Gauge("prism_queue_oldest_grab_timestamp_seconds", "When the download longest in the queue was grabbed, in Unix time. Absent when the queue is empty.", float64(oldest.Unix()))
	}
	return nil
}

// history counts the records of what was grabbed, blocklisted and marked
// for removal. They go when their movie is deleted, so these are not
// counters.
func (d Deps) history(ctx context.Context, s *metrics.Set) error {
	grabs, err := d.Q.CountGrabsByStatus(ctx)
	if err != nil {
		return err
	}
	type key struct{ a, b string }
	counts := map[key]int64{}
	for _, g := range grabs {
		counts[key{oneOf(g.DownloadStatus, grabStatuses), oneOf(g.Protocol, protocols)}] += g.Count
	}
	for k, n := range counts {
		s.Gauge("prism_grab_history", "Grabs on record for the movies in the library, by how the download went and protocol.", float64(n), "status", k.a, "protocol", k.b)
	}

	byIndexer, err := d.Q.CountGrabsByIndexer(ctx)
	if err != nil {
		return err
	}
	counts = map[key]int64{}
	for _, g := range byIndexer {
		counts[key{g.IndexerID, oneOf(g.DownloadStatus, grabStatuses)}] += g.Count
	}
	for k, n := range counts {
		s.Gauge("prism_indexer_grab_history", "Grabs on record from an indexer, by how the download went.", float64(n), "indexer_id", k.a, "status", k.b)
	}

	blocked, err := d.Q.CountBlocklist(ctx)
	if err != nil {
		return err
	}
	s.Gauge("prism_blocklist_releases", "Releases on the blocklist.", float64(blocked))

	requests, err := d.Q.CountRemovalRequestsByStatus(ctx)
	if err != nil {
		return err
	}
	byStatus := map[string]int64{}
	for _, r := range requests {
		byStatus[r.Status] = r.Count
	}
	for _, status := range []string{removal.StatusPending, removal.StatusRemoved, removal.StatusDismissed} {
		s.Gauge("prism_removal_requests", "Files other apps asked to have removed, by what became of it. pending waits for a person.", float64(byStatus[status]), "status", status)
	}
	return nil
}

// setup counts what is set up in Prism, and names what other metrics
// label by id.
func (d Deps) setup(ctx context.Context, s *metrics.Set) error {
	type key struct {
		kind    string
		enabled bool
	}
	group := func(name, help string, counts map[key]int) {
		for k, n := range counts {
			s.Gauge(name, help, float64(n), "kind", k.kind, "enabled", yesNo(k.enabled))
		}
	}

	indexers, err := d.Q.ListIndexerConfigs(ctx)
	if err != nil {
		return err
	}
	counts := map[key]int{}
	for _, c := range indexers {
		counts[key{c.Kind, c.Enabled}]++
		s.Gauge("prism_indexer_info", "Always 1; names the indexer behind an indexer_id.", 1, "indexer_id", c.ID, "indexer", c.Name, "kind", c.Kind, "enabled", yesNo(c.Enabled))
	}
	group("prism_indexers", "Indexers set up, by kind and whether they are switched on.", counts)

	clients, err := d.Q.ListDownloadClientConfigs(ctx)
	if err != nil {
		return err
	}
	counts = map[key]int{}
	for _, c := range clients {
		counts[key{c.Kind, c.Enabled}]++
		s.Gauge("prism_download_client_info", "Always 1; names the download client behind a download_client_id.", 1, "download_client_id", c.ID, "download_client", c.Name, "kind", c.Kind, "enabled", yesNo(c.Enabled))
	}
	group("prism_download_clients", "Download clients set up, by kind and whether they are switched on.", counts)

	servers, err := d.Q.ListMediaServerConfigs(ctx)
	if err != nil {
		return err
	}
	counts = map[key]int{}
	for _, c := range servers {
		counts[key{c.Kind, c.Enabled}]++
		s.Gauge("prism_media_server_info", "Always 1; names the media server behind a media_server_id.", 1, "media_server_id", c.ID, "media_server", c.Name, "kind", c.Kind, "enabled", yesNo(c.Enabled))
	}
	group("prism_media_servers", "Media servers set up, by kind and whether they are switched on.", counts)

	lists, err := d.Q.ListImportListConfigs(ctx)
	if err != nil {
		return err
	}
	counts = map[key]int{}
	for _, c := range lists {
		counts[key{c.Kind, c.Enabled}]++
		s.Gauge("prism_import_list_info", "Always 1; names the import list behind an import_list_id.", 1, "import_list_id", c.ID, "import_list", c.Name, "kind", c.Kind, "enabled", yesNo(c.Enabled))
	}
	group("prism_import_lists", "Import lists set up, by kind and whether they are switched on.", counts)

	totals, err := d.Q.GetSetupTotals(ctx)
	if err != nil {
		return err
	}
	s.Gauge("prism_quality_profiles", "Quality profiles.", float64(totals.QualityProfiles))
	s.Gauge("prism_custom_formats", "Custom formats.", float64(totals.CustomFormats))
	s.Gauge("prism_tags", "Tags.", float64(totals.Tags))
	s.Gauge("prism_collections", "Collections followed.", float64(totals.Collections))
	s.Gauge("prism_import_exclusions", "Movies import lists may not add.", float64(totals.ImportExclusions))
	return nil
}

// watched sums up the watch history read from the media servers.
func (d Deps) watched(ctx context.Context, s *metrics.Set) error {
	totals, err := d.Q.GetWatchTotals(ctx)
	if err != nil {
		return err
	}
	s.Gauge("prism_movies_watched", "Movies on disk that somebody has watched.", float64(totals.Watched))
	s.Gauge("prism_watch_history_plays", "Plays on record for the movies in the library.", float64(totals.Plays))
	states, err := d.Q.ListWatchSyncStates(ctx)
	if err != nil {
		return err
	}
	for _, st := range states {
		if at, err := time.Parse(time.RFC3339, st.LastSyncAt); err == nil {
			s.Gauge("prism_media_server_last_watch_sync_timestamp_seconds", "When a media server's watch history was last read, in Unix time.", float64(at.Unix()), "media_server_id", st.MediaServerID)
		}
	}
	return nil
}

// indexers says what Prism has learned about each indexer.
func (d Deps) indexers(ctx context.Context, s *metrics.Set) error {
	configs, err := d.Q.ListIndexerConfigs(ctx)
	if err != nil {
		return err
	}
	accuracy := d.Indexers.SeedAccuracy(ctx)
	for _, c := range configs {
		s.Gauge("prism_indexer_struggling", "1 when an indexer missed two of its last three searches; one a person is watching then waits for it less.", flag(d.Indexers.Struggling(c.ID)), "indexer_id", c.ID)
		if a, ok := accuracy[c.ID]; ok {
			s.Gauge("prism_indexer_seed_checks", "Releases of the last 60 days whose listed seed count was compared with what trackers report.", float64(a.Samples), "indexer_id", c.ID)
			s.Gauge("prism_indexer_seed_accuracy_ratio", "Seeds trackers report per seed the indexer lists: 0.5 means it lists twice what is there.", a.Ratio(), "indexer_id", c.ID)
		}
	}
	return nil
}

// health repeats what the last health check found. It runs none: a check
// pings every indexer and download client.
func (d Deps) health(_ context.Context, s *metrics.Set) error {
	last := d.Health.Last()
	if last.At.IsZero() {
		return nil // nothing is known yet, which is not the same as healthy
	}
	s.Gauge("prism_health_last_check_timestamp_seconds", "When the health checks last ran, in Unix time. They run every 15 minutes and when the health page is opened.", float64(last.At.Unix()))
	for _, c := range last.Report.Checks {
		for _, status := range []health.Status{health.StatusHealthy, health.StatusDegraded, health.StatusUnhealthy} {
			s.Gauge("prism_health_check_status", "1 for the status a health check found last time, 0 for the others.", flag(c.Status == status), "check", c.Name, "status", string(status))
		}
	}
	for _, up := range []struct {
		name, help, label string
		answered          map[string]bool
	}{
		{"prism_library_up", "1 when the last health check could read a library's folder and found something in it.", "library_id", last.Libraries},
		{"prism_download_client_up", "1 when a download client answered the last health check.", "download_client_id", last.DownloadClients},
		{"prism_indexer_up", "1 when an indexer answered the last health check.", "indexer_id", last.Indexers},
	} {
		for id, ok := range up.answered {
			s.Gauge(up.name, up.help, flag(ok), up.label, id)
		}
	}
	return nil
}
