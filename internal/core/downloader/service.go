// Package downloader manages download client configurations and orchestrates
// adding releases to the appropriate download client.
package downloader

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/beacon-stack/prism/internal/applog"
	"github.com/beacon-stack/prism/internal/core/dbutil"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/internal/events"
	"github.com/beacon-stack/prism/internal/instrument"
	"github.com/beacon-stack/prism/internal/registry"
	"github.com/beacon-stack/prism/pkg/plugin"
)

// ErrNotFound is returned when a download client config does not exist.
var ErrNotFound = errors.New("download client not found")

// ErrNoCompatibleClient is returned when no enabled client supports the release protocol.
var ErrNoCompatibleClient = errors.New("no enabled download client configured for this protocol")

// Config is the domain representation of a stored download client configuration.
type Config struct {
	ID        string
	Name      string
	Kind      string // "qbittorrent", "transmission", etc.
	Enabled   bool
	Priority  int
	Settings  json.RawMessage
	CreatedAt time.Time
	UpdatedAt time.Time
}

// CreateRequest carries the fields needed to create a download client config.
type CreateRequest struct {
	Name     string
	Kind     string
	Enabled  bool
	Priority int
	Settings json.RawMessage
}

// UpdateRequest carries the fields needed to update a download client config.
type UpdateRequest = CreateRequest

// Service manages download client configuration and release submission.
type Service struct {
	q     dbgen.Querier
	reg   *registry.Registry
	bus   *events.Bus
	cache sync.Map // config ID → plugin.DownloadClient

	submissions *instrument.Calls // nil until Instrument
	logger      *slog.Logger
}

// SetLogger gives the service a logger. Without one it logs nothing.
func (s *Service) SetLogger(logger *slog.Logger) { s.logger = logger }

// Instrument counts and times the releases handed to download clients.
// Clients are labelled by id; prism_download_client_info
// (internal/appmetrics) gives each id its name. Call it once, before the
// service is used.
func (s *Service) Instrument(reg prometheus.Registerer) {
	s.submissions = instrument.NewCalls(reg, instrument.Opts{
		Total:    "prism_download_client_submissions_total",
		Help:     "Releases handed to a download client, by outcome (ok, timeout, cancelled, failed). no_client, with download_client_id none, is a release no enabled client can take.",
		Duration: "prism_download_client_submission_duration_seconds",
		Labels:   []string{"download_client_id"},
	})
}

// NewService creates a new Service.
func NewService(q dbgen.Querier, reg *registry.Registry, bus *events.Bus) *Service {
	return &Service{q: q, reg: reg, bus: bus, logger: applog.Discard()}
}

// clientFor returns a cached or freshly-created download client for the given
// config. Cached clients persist across calls, avoiding repeated auth round-trips.
func (s *Service) cachedClient(kind string, id string, settings json.RawMessage) (plugin.DownloadClient, error) {
	if v, ok := s.cache.Load(id); ok {
		return v.(plugin.DownloadClient), nil
	}
	client, err := s.reg.NewDownloader(kind, settings)
	if err != nil {
		return nil, err
	}
	// Store returns the existing value if another goroutine raced us — use that.
	actual, _ := s.cache.LoadOrStore(id, client)
	return actual.(plugin.DownloadClient), nil
}

// evictClient removes a cached client instance, forcing re-creation on next use.
func (s *Service) evictClient(id string) {
	s.cache.Delete(id)
}

// Create persists a new download client configuration.
func (s *Service) Create(ctx context.Context, req CreateRequest) (Config, error) {
	settings := req.Settings
	if len(settings) == 0 {
		settings = json.RawMessage("{}")
	}
	if _, err := s.reg.NewDownloader(req.Kind, settings); err != nil {
		return Config{}, fmt.Errorf("invalid downloader kind or settings: %w", err)
	}

	priority := req.Priority
	if priority <= 0 {
		priority = 25
	}

	now := time.Now().UTC()
	row, err := s.q.CreateDownloadClientConfig(ctx, dbgen.CreateDownloadClientConfigParams{
		ID:        uuid.New().String(),
		Name:      req.Name,
		Kind:      req.Kind,
		Enabled:   req.Enabled,
		Priority:  int64(priority),
		Settings:  string(settings),
		CreatedAt: now.Format(time.RFC3339),
		UpdatedAt: now.Format(time.RFC3339),
	})
	if err != nil {
		return Config{}, fmt.Errorf("inserting download client config: %w", err)
	}
	s.logger.InfoContext(ctx, "download client created", "download_client", row.Name, "download_client_id", row.ID, "kind", row.Kind, "enabled", row.Enabled)
	return rowToConfig(row)
}

// Get returns a download client config by ID. Returns ErrNotFound if absent.
func (s *Service) Get(ctx context.Context, id string) (Config, error) {
	row, err := s.q.GetDownloadClientConfig(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Config{}, ErrNotFound
		}
		return Config{}, fmt.Errorf("fetching download client %q: %w", id, err)
	}
	return rowToConfig(row)
}

// List returns all download client configs ordered by priority then name.
func (s *Service) List(ctx context.Context) ([]Config, error) {
	rows, err := s.q.ListDownloadClientConfigs(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing download client configs: %w", err)
	}
	configs := make([]Config, 0, len(rows))
	for _, row := range rows {
		cfg, err := rowToConfig(row)
		if err != nil {
			return nil, err
		}
		configs = append(configs, cfg)
	}
	return configs, nil
}

// Update replaces the mutable fields of a download client config.
// Returns ErrNotFound if the config does not exist.
func (s *Service) Update(ctx context.Context, id string, req UpdateRequest) (Config, error) {
	existing, err := s.q.GetDownloadClientConfig(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Config{}, ErrNotFound
		}
		return Config{}, fmt.Errorf("fetching download client %q for update: %w", id, err)
	}

	// Merge: keys absent from req.Settings are preserved from existing settings.
	// This ensures secret fields (passwords) are not erased when omitted by the client.
	settings := dbutil.MergeSettings(json.RawMessage(existing.Settings), req.Settings)
	if len(settings) == 0 {
		settings = json.RawMessage("{}")
	}

	priority := req.Priority
	if priority <= 0 {
		priority = 25
	}

	row, err := s.q.UpdateDownloadClientConfig(ctx, dbgen.UpdateDownloadClientConfigParams{
		ID:        id,
		Name:      req.Name,
		Kind:      req.Kind,
		Enabled:   req.Enabled,
		Priority:  int64(priority),
		Settings:  string(settings),
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return Config{}, fmt.Errorf("updating download client %q: %w", id, err)
	}
	s.evictClient(id)
	s.logger.InfoContext(ctx, "download client changed", "download_client", row.Name, "download_client_id", id, "kind", row.Kind,
		"enabled", row.Enabled, "priority", row.Priority, "settings_changed", existing.Settings != row.Settings)
	return rowToConfig(row)
}

// Delete removes a download client config. Returns ErrNotFound if absent.
func (s *Service) Delete(ctx context.Context, id string) error {
	existing, err := s.q.GetDownloadClientConfig(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("fetching download client %q for delete: %w", id, err)
	}
	if err := s.q.DeleteDownloadClientConfig(ctx, id); err != nil {
		return fmt.Errorf("deleting download client %q: %w", id, err)
	}
	s.evictClient(id)
	s.logger.InfoContext(ctx, "download client deleted", "download_client", existing.Name, "download_client_id", id)
	return nil
}

// Test checks the download client because a person asked, and logs the
// answer.
func (s *Service) Test(ctx context.Context, id string) error {
	err := s.Ping(ctx, id)
	applog.Tested(ctx, s.logger, "download client", id, err)
	return err
}

// Ping instantiates the plugin and verifies connectivity to the download client.
func (s *Service) Ping(ctx context.Context, id string) error {
	cfg, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	client, err := s.reg.NewDownloader(cfg.Kind, cfg.Settings)
	if err != nil {
		return fmt.Errorf("instantiating downloader plugin: %w", err)
	}
	return client.Test(ctx)
}

// Add finds the first enabled download client that supports the release's
// protocol and submits the release. If allowedIDs is non-nil, only clients
// whose ID appears in the slice are considered (tag-based filtering). Pass nil
// to consider all enabled clients. Returns the download client config ID and
// the client-assigned item ID.
func (s *Service) Add(ctx context.Context, r plugin.Release, allowedIDs []string) (downloadClientID, clientItemID string, err error) {
	rows, err := s.q.ListEnabledDownloadClients(ctx)
	if err != nil {
		return "", "", fmt.Errorf("listing enabled download clients: %w", err)
	}

	// Build allowed set for O(1) lookup when filtering by tags.
	var allowedSet map[string]struct{}
	if allowedIDs != nil {
		allowedSet = make(map[string]struct{}, len(allowedIDs))
		for _, id := range allowedIDs {
			allowedSet[id] = struct{}{}
		}
	}

	for _, row := range rows {
		// Skip clients not in the allowed set.
		if allowedSet != nil {
			if _, ok := allowedSet[row.ID]; !ok {
				continue
			}
		}
		cfg, err := rowToConfig(row)
		if err != nil {
			return "", "", fmt.Errorf("parsing download client config %q: %w", row.ID, err)
		}
		client, err := s.cachedClient(cfg.Kind, cfg.ID, cfg.Settings)
		if err != nil {
			return "", "", fmt.Errorf("initialising download client %q (%s): %w", cfg.Name, cfg.Kind, err)
		}
		if client.Protocol() != r.Protocol {
			s.logger.DebugContext(ctx, "download client passed over: other protocol", "download_client", cfg.Name, "release", r.Title, "protocol", r.Protocol)
			continue
		}

		start := time.Now()
		itemID, err := client.Add(ctx, r)
		s.submissions.Done(start, instrument.Outcome(ctx, err), cfg.ID)
		s.logger.DebugContext(ctx, "handed release to download client", "download_client", cfg.Name, "release", r.Title,
			"accepted", err == nil, "duration_ms", time.Since(start).Milliseconds())
		if err != nil {
			return "", "", fmt.Errorf("adding release to %q (%s): %w", cfg.Name, cfg.Kind, err)
		}

		// TypeGrabStarted is published by indexer.Service.Grab once the
		// grab_history row lands — emitting here too would double-count
		// every grab in the activity log without adding any context (no
		// movie_id, no release_title). Don't reintroduce the duplicate.

		return cfg.ID, itemID, nil
	}

	s.submissions.Count("no_client", "none")
	return "", "", ErrNoCompatibleClient
}

// ClientFor returns a (cached) plugin.DownloadClient for the given config ID.
// Used by the queue service to communicate with a specific client.
func (s *Service) ClientFor(ctx context.Context, configID string) (plugin.DownloadClient, error) {
	cfg, err := s.Get(ctx, configID)
	if err != nil {
		return nil, err
	}
	return s.cachedClient(cfg.Kind, cfg.ID, cfg.Settings)
}

// Helpers

func rowToConfig(row dbgen.DownloadClientConfig) (Config, error) {
	createdAt, _ := time.Parse(time.RFC3339, row.CreatedAt)
	updatedAt, _ := time.Parse(time.RFC3339, row.UpdatedAt)
	return Config{
		ID:        row.ID,
		Name:      row.Name,
		Kind:      row.Kind,
		Enabled:   row.Enabled,
		Priority:  int(row.Priority),
		Settings:  json.RawMessage(row.Settings),
		CreatedAt: createdAt,
		UpdatedAt: updatedAt,
	}, nil
}
