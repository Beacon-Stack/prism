// Package watchsync ingests watch history from media servers and stores it
// locally for watch-aware library management.
package watchsync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/beacon-stack/prism/internal/applog"
	"github.com/beacon-stack/prism/internal/core/mediaserver"
	"github.com/beacon-stack/prism/internal/core/movie"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/internal/instrument"
	"github.com/beacon-stack/prism/internal/registry"
	"github.com/beacon-stack/prism/pkg/plugin"
)

// WatchStatus is the derived watch state for a single movie.
type WatchStatus struct {
	Watched       bool    `json:"watched"`
	PlayCount     int64   `json:"play_count"`
	LastWatchedAt *string `json:"last_watched_at,omitempty"`
}

// WatchStats is aggregate watch statistics.
type WatchStats struct {
	WatchedCount int64   `json:"watched_count"`
	TotalCount   int64   `json:"total_count"`
	Percentage   float64 `json:"percentage"`
}

// Service manages watch history sync from media servers.
type Service struct {
	q        dbgen.Querier
	msSvc    *mediaserver.Service
	movieSvc *movie.Service
	reg      *registry.Registry
	logger   *slog.Logger
	reads    *instrument.Calls // nil until Instrument
	failures *applog.Failures  // by media server ID
}

// Instrument counts and times reads of media servers' watch history. Call
// it once, before the first Sync.
func (s *Service) Instrument(reg prometheus.Registerer) {
	s.reads = instrument.NewCalls(reg, instrument.Opts{
		Total:    "prism_watch_history_reads_total",
		Help:     "Reads of a media server's watch history, by outcome (ok, timeout, cancelled, failed).",
		Duration: "prism_watch_history_read_duration_seconds",
		Labels:   []string{"media_server_id"},
	})
}

// NewService creates a new watch sync service.
func NewService(q dbgen.Querier, msSvc *mediaserver.Service, movieSvc *movie.Service, reg *registry.Registry, logger *slog.Logger) *Service {
	return &Service{q: q, msSvc: msSvc, movieSvc: movieSvc, reg: reg, logger: logger, failures: applog.NewFailures(logger)}
}

// Sync polls all configured media servers for new watch events and stores them.
func (s *Service) Sync(ctx context.Context) error {
	servers, err := s.msSvc.List(ctx)
	if err != nil {
		return fmt.Errorf("listing media servers: %w", err)
	}

	var syncErrors []error
	for _, cfg := range servers {
		ms, err := s.reg.NewMediaServer(cfg.Kind, cfg.Settings)
		if err != nil {
			s.failures.Failed(ctx, cfg.ID, true, "media server settings cannot be used", "media_server", cfg.Name, "media_server_id", cfg.ID, "error", err)
			continue
		}

		wp, ok := ms.(plugin.WatchProvider)
		if !ok {
			continue // plugin doesn't support watch history
		}

		// The whole history is read every time, not only what is new since
		// the last sync: a play of a movie added to the library afterwards
		// is then still picked up. Plays already stored are skipped by the
		// insert.
		start := time.Now()
		events, err := wp.WatchHistory(ctx, time.Time{})
		s.reads.Done(start, instrument.Outcome(ctx, err), cfg.ID)
		if err != nil {
			s.failures.Failed(ctx, cfg.ID, applog.Refused(err), "watch history could not be read", "media_server", cfg.Name, "media_server_id", cfg.ID, "error", err)
			syncErrors = append(syncErrors, err)
			continue
		}

		s.failures.OK(ctx, cfg.ID, "watch history can be read again", "media_server", cfg.Name, "media_server_id", cfg.ID)

		inserted := 0
		for _, e := range events {
			// Match TMDB ID to a movie in our library.
			m, err := s.movieSvc.GetByTMDBID(ctx, e.TMDBID)
			if err != nil {
				continue // not in library — skip
			}

			err = s.q.InsertWatchEvent(ctx, dbgen.InsertWatchEventParams{
				ID:        uuid.New().String(),
				MovieID:   m.ID,
				TmdbID:    int64(e.TMDBID),
				WatchedAt: e.WatchedAt.UTC().Format(time.RFC3339),
				UserName:  e.UserName,
				Source:    cfg.Kind,
			})
			if err != nil {
				continue
			}
			inserted++
		}

		// Record when this server was last read successfully.
		now := time.Now().UTC().Format(time.RFC3339)
		_ = s.q.UpsertSyncState(ctx, dbgen.UpsertSyncStateParams{
			MediaServerID: cfg.ID,
			LastSyncAt:    now,
		})

		s.logger.InfoContext(ctx, "watch history synced", "media_server", cfg.Name, "plays", len(events), "matched", inserted,
			"duration_ms", time.Since(start).Milliseconds())
	}

	if len(syncErrors) > 0 {
		return fmt.Errorf("watch sync had %d error(s)", len(syncErrors))
	}
	return nil
}

// WatchStatusForMovie returns the watch status for a single movie.
func (s *Service) WatchStatusForMovie(ctx context.Context, movieID string) (*WatchStatus, error) {
	row, err := s.q.WatchStatusForMovie(ctx, movieID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return &WatchStatus{}, nil
		}
		return nil, err
	}

	ws := &WatchStatus{
		Watched:   row.PlayCount > 0,
		PlayCount: row.PlayCount,
	}
	if s, ok := row.LastWatchedAt.(string); ok && s != "" {
		ws.LastWatchedAt = &s
	}
	return ws, nil
}

// Stats returns aggregate watch statistics.
func (s *Service) Stats(ctx context.Context) (*WatchStats, error) {
	row, err := s.q.WatchStats(ctx)
	if err != nil {
		return nil, err
	}

	pct := 0.0
	if row.TotalCount > 0 {
		pct = float64(row.WatchedCount) / float64(row.TotalCount) * 100
	}

	return &WatchStats{
		WatchedCount: row.WatchedCount,
		TotalCount:   row.TotalCount,
		Percentage:   pct,
	}, nil
}
