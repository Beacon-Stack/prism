// Package queue tracks active downloads and synchronises their status with
// the download clients.
package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/beacon-stack/prism/internal/applog"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/internal/events"
	"github.com/beacon-stack/prism/internal/instrument"
	"github.com/beacon-stack/prism/pkg/plugin"
)

// Item is the queue-service view of an active download, enriching the raw
// plugin.QueueItem with grab_history context.
type Item struct {
	GrabID           string
	MovieID          string
	ReleaseTitle     string
	Protocol         string
	Size             int64
	DownloadedBytes  int64
	Status           string
	ClientItemID     string
	DownloadClientID string
	GrabbedAt        time.Time
	// Health is nil until a poll has measured the download, and for
	// download clients that can't report speed and swarm.
	Health *Health
}

// DownloaderClient is the minimal interface the queue service needs from the
// downloader service — just enough to talk to specific clients.
type DownloaderClient interface {
	ClientFor(ctx context.Context, configID string) (plugin.DownloadClient, error)
}

// Service polls download clients and keeps grab_history status up to date.
type Service struct {
	q          dbgen.Querier
	downloader DownloaderClient
	bus        *events.Bus
	logger     *slog.Logger
	health     healthBook
	now        func() time.Time
	seeds      SeedRecorder
	checks     *instrument.Calls // nil until Instrument
	failures   *applog.Failures  // by download client ID
}

// Instrument counts the status checks the queue poll makes, one per
// download. It runs every minute or so, which makes this the quickest
// sign of a download client that stopped answering while something is
// downloading. Call it once, before the first poll.
func (s *Service) Instrument(reg prometheus.Registerer) {
	s.checks = instrument.NewCalls(reg, instrument.Opts{
		Total:  "prism_download_client_status_checks_total",
		Help:   "Times a download client was asked how a download is doing, by outcome (ok, gone: it no longer has the download, timeout, cancelled, failed).",
		Labels: []string{"download_client_id"},
	})
}

// SeedRecorder is told the seed count trackers report for a download,
// to compare with what its indexer listed.
type SeedRecorder interface {
	RecordObservedSeeds(ctx context.Context, indexerID, releaseGUID string, seeds int)
}

// SetSeedRecorder makes the queue poll report each download's
// tracker-reported seed count to r.
func (s *Service) SetSeedRecorder(r SeedRecorder) { s.seeds = r }

// NewService creates a new queue Service.
func NewService(q dbgen.Querier, downloader DownloaderClient, bus *events.Bus, logger *slog.Logger) *Service {
	return &Service{q: q, downloader: downloader, bus: bus, logger: logger, now: time.Now, failures: applog.NewFailures(logger)}
}

// GetQueue returns all active downloads (those with a client_item_id that are
// not yet completed, failed, or removed) using the status cached in grab_history.
func (s *Service) GetQueue(ctx context.Context) ([]Item, error) {
	grabs, err := s.q.ListActiveGrabs(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing active grabs: %w", err)
	}

	items := make([]Item, 0, len(grabs))
	for _, g := range grabs {
		grabbedAt, _ := time.Parse(time.RFC3339, g.GrabbedAt)
		item := Item{
			GrabID:          g.ID,
			MovieID:         g.MovieID,
			ReleaseTitle:    g.ReleaseTitle,
			Protocol:        g.Protocol,
			Size:            g.Size,
			DownloadedBytes: g.DownloadedBytes,
			Status:          g.DownloadStatus,
			GrabbedAt:       grabbedAt,
		}
		if g.ClientItemID != nil {
			item.ClientItemID = *g.ClientItemID
		}
		if g.DownloadClientID != nil {
			item.DownloadClientID = *g.DownloadClientID
		}
		if h, ok := s.health.get(g.ID); ok {
			item.Health = &h
		}
		items = append(items, item)
	}
	return items, nil
}

// GetQueueItem returns a single active queue item by its grab ID.
// Returns an error if the item is not found.
func (s *Service) GetQueueItem(ctx context.Context, grabID string) (Item, error) {
	g, err := s.q.GetGrabByID(ctx, grabID)
	if err != nil {
		return Item{}, fmt.Errorf("grab %q not found: %w", grabID, err)
	}
	grabbedAt, _ := time.Parse(time.RFC3339, g.GrabbedAt)
	item := Item{
		GrabID:       g.ID,
		MovieID:      g.MovieID,
		ReleaseTitle: g.ReleaseTitle,
		Protocol:     g.Protocol,
		Size:         g.Size,
		Status:       g.DownloadStatus,
		GrabbedAt:    grabbedAt,
	}
	if g.ClientItemID != nil {
		item.ClientItemID = *g.ClientItemID
	}
	if g.DownloadClientID != nil {
		item.DownloadClientID = *g.DownloadClientID
	}
	return item, nil
}

// RemoveFromQueue removes a download from the client and marks the grab as removed.
// If deleteFiles is true the downloaded data is also deleted on disk.
func (s *Service) RemoveFromQueue(ctx context.Context, grabID string, deleteFiles bool) error {
	grab, err := s.q.GetGrabByID(ctx, grabID)
	if err != nil {
		return fmt.Errorf("grab %q not found: %w", grabID, err)
	}
	ctx = beaconlog.With(ctx, "grab_id", grab.ID, "movie_id", grab.MovieID)
	target := &grab
	if target.DownloadClientID == nil || target.ClientItemID == nil {
		return errors.New("grab has no associated download client")
	}

	client, err := s.downloader.ClientFor(ctx, *target.DownloadClientID)
	if err != nil {
		return fmt.Errorf("getting download client for grab: %w", err)
	}

	if err := client.Remove(ctx, *target.ClientItemID, deleteFiles); err != nil {
		s.logger.WarnContext(ctx, "could not remove download from its client", "release", grab.ReleaseTitle, "error", err)
		return fmt.Errorf("removing from download client: %w", err)
	}

	if err := s.q.MarkGrabRemoved(ctx, grabID); err != nil {
		return fmt.Errorf("marking grab as removed: %w", err)
	}
	s.logger.InfoContext(ctx, "download removed", "release", grab.ReleaseTitle, "files_deleted", deleteFiles)
	return nil
}

// PollAndUpdate fetches the current status of every active download from its
// download client and updates grab_history. Fires events for transitions to
// completed or failed.
func (s *Service) PollAndUpdate(ctx context.Context) error {
	grabs, err := s.q.ListActiveGrabs(ctx)
	if err != nil {
		return fmt.Errorf("listing active grabs: %w", err)
	}
	active := make(map[string]bool, len(grabs))
	for _, g := range grabs {
		active[g.ID] = true
	}
	s.health.keepOnly(active)
	if len(grabs) == 0 {
		return nil
	}

	// Group grabs by download client to minimize API calls.
	byClient := make(map[string][]dbgen.GrabHistory)
	for _, g := range grabs {
		if g.DownloadClientID == nil || g.ClientItemID == nil {
			continue
		}
		byClient[*g.DownloadClientID] = append(byClient[*g.DownloadClientID], g)
	}

	for clientID, clientGrabs := range byClient {
		if err := s.pollClient(ctx, clientID, clientGrabs); err != nil {
			s.failures.Failed(ctx, clientID, true, "download client cannot be used", "download_client_id", clientID, "error", err)
		}
	}
	s.logger.DebugContext(ctx, "queue polled", "downloads", len(grabs), "download_clients", len(byClient))
	return nil
}

func (s *Service) pollClient(ctx context.Context, clientID string, grabs []dbgen.GrabHistory) error {
	client, err := s.downloader.ClientFor(ctx, clientID)
	if err != nil {
		return fmt.Errorf("getting client %q: %w", clientID, err)
	}

	for _, g := range grabs {
		if g.ClientItemID == nil {
			continue
		}

		ctx := beaconlog.With(ctx, "grab_id", g.ID, "movie_id", g.MovieID)
		item, err := client.Status(ctx, *g.ClientItemID)
		if errors.Is(err, plugin.ErrItemNotFound) {
			s.checks.Count("gone", clientID)
		} else {
			s.checks.Count(instrument.Outcome(ctx, err), clientID)
		}
		if err != nil {
			// If the client says the item is definitively gone (not a
			// transient network error), mark the grab as removed so the
			// unique-active-grab index frees up and the user can grab
			// another release for this movie. Without this, a user who
			// removes a torrent directly in Haul would be permanently
			// locked out of grabbing anything else for that movie until
			// they also manually cleaned grab_history. See the
			// ErrItemNotFound contract in pkg/plugin/downloader.go.
			if errors.Is(err, plugin.ErrItemNotFound) {
				s.failures.OK(ctx, clientID, "download client answers again", "download_client", client.Name(), "download_client_id", clientID)
				s.logger.InfoContext(ctx, "download is gone from its client, grab closed",
					"release", g.ReleaseTitle,
					"download_client", client.Name(),
					"client_item_id", *g.ClientItemID,
				)
				if mErr := s.q.MarkGrabRemoved(ctx, g.ID); mErr != nil {
					s.logger.ErrorContext(ctx, "could not close the grab of a download that is gone",
						"release", g.ReleaseTitle,
						"error", mErr,
					)
				}
				continue
			}
			// Transient error — retry next poll cycle. A brief haul
			// restart or network blip must not clear the queue.
			if ctx.Err() == nil {
				s.failures.Failed(ctx, clientID, applog.Refused(err), "download client did not say how a download is doing",
					"download_client", client.Name(), "download_client_id", clientID, "release", g.ReleaseTitle, "error", err)
			}
			continue
		}
		s.failures.OK(ctx, clientID, "download client answers again", "download_client", client.Name(), "download_client_id", clientID)
		s.logger.DebugContext(ctx, "download checked", "release", g.ReleaseTitle, "status", string(item.Status), "downloaded", item.Downloaded, "size", g.Size)

		s.measure(ctx, client, g, item.Status)

		newStatus := string(item.Status)
		if newStatus == g.DownloadStatus && item.Downloaded == g.DownloadedBytes {
			continue // no change
		}

		if err := s.q.UpdateGrabStatus(ctx, dbgen.UpdateGrabStatusParams{
			ID:              g.ID,
			DownloadStatus:  newStatus,
			DownloadedBytes: item.Downloaded,
		}); err != nil {
			s.logger.ErrorContext(ctx, "could not record a download's status",
				"release", g.ReleaseTitle,
				"error", err,
			)
			continue
		}

		// Fire events on terminal state transitions.
		if g.DownloadStatus != newStatus {
			s.fireTransitionEvent(ctx, g, newStatus, item.ContentPath)
		}
	}
	return nil
}

// measure records how a downloading grab is doing, when its client can
// say. The first time a download turns slow it is also logged.
func (s *Service) measure(ctx context.Context, client plugin.DownloadClient, g dbgen.GrabHistory, status plugin.DownloadStatus) {
	reporter, ok := client.(transferReporter)
	if !ok || g.ClientItemID == nil {
		return
	}
	if status != plugin.StatusDownloading {
		s.health.forget(g.ID)
		return
	}
	t, err := reporter.Transfer(ctx, *g.ClientItemID)
	if err != nil {
		s.logger.DebugContext(ctx, "queue: could not measure download", "release", g.ReleaseTitle, "error", err)
		return
	}
	if s.seeds != nil && t.TrackerKnown && g.IndexerID != nil {
		s.seeds.RecordObservedSeeds(ctx, *g.IndexerID, g.ReleaseGuid, t.TrackerSeeders)
	}
	now := s.now()
	grabbedAt, _ := time.Parse(time.RFC3339, g.GrabbedAt)
	h := assess(t, now.Sub(grabbedAt), now)
	prev, had := s.health.get(g.ID)
	s.health.set(g.ID, h)
	if h.Slow && !(had && prev.Slow) {
		s.logger.WarnContext(ctx, "download is slow", "release", g.ReleaseTitle, "reason", h.Reason)
	}
}

func (s *Service) fireTransitionEvent(ctx context.Context, g dbgen.GrabHistory, newStatus, contentPath string) {
	switch plugin.DownloadStatus(newStatus) {
	case plugin.StatusCompleted:
		s.logger.InfoContext(ctx, "download completed", "release", g.ReleaseTitle, "path", contentPath, "took", s.sinceGrab(g))
	case plugin.StatusFailed:
		s.logger.WarnContext(ctx, "download failed", "release", g.ReleaseTitle, "after", s.sinceGrab(g))
	default:
		s.logger.DebugContext(ctx, "download changed status", "release", g.ReleaseTitle, "from", g.DownloadStatus, "to", newStatus)
	}
	if s.bus == nil {
		return
	}
	switch plugin.DownloadStatus(newStatus) {
	case plugin.StatusCompleted:
		// release_title is the key the activity classifier reads
		// (classify in internal/core/activity/service.go); without it
		// the activity row has no title.
		s.bus.Publish(ctx, events.Event{
			Type:    events.TypeDownloadDone,
			MovieID: g.MovieID,
			Data: map[string]any{
				"grab_id":       g.ID,
				"release_title": g.ReleaseTitle,
				"content_path":  contentPath,
			},
		})
	case plugin.StatusFailed:
		s.bus.Publish(ctx, events.Event{
			Type:    events.TypeGrabFailed,
			MovieID: g.MovieID,
			Data: map[string]any{
				"grab_id":       g.ID,
				"release_title": g.ReleaseTitle,
				"reason":        "download client reported failed",
			},
		})
	default:
		// StatusQueued, StatusDownloading, StatusPaused — no event to fire.
	}
}

// sinceGrab is how long ago a release was grabbed, for the log.
func (s *Service) sinceGrab(g dbgen.GrabHistory) string {
	at, err := time.Parse(time.RFC3339, g.GrabbedAt)
	if err != nil {
		return ""
	}
	return s.now().Sub(at).Round(time.Second).String()
}
