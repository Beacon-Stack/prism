// Package indexer manages indexer configurations and orchestrates release searches.
package indexer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"
	"github.com/google/uuid"

	"github.com/beacon-stack/prism/internal/applog"
	"github.com/beacon-stack/prism/internal/core/dbutil"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/internal/events"
	"github.com/beacon-stack/prism/internal/parser"
	"github.com/beacon-stack/prism/internal/ratelimit"
	"github.com/beacon-stack/prism/internal/registry"
	"github.com/beacon-stack/prism/pkg/plugin"
)

// ErrNotFound is returned when an indexer config does not exist.
var ErrNotFound = errors.New("indexer not found")

// Config is the domain representation of a stored indexer configuration.
type Config struct {
	ID         string
	Name       string
	Kind       string // "torznab", "newznab"
	Enabled    bool
	Priority   int
	Settings   json.RawMessage
	MinSeeders int // releases below this threshold get tagged with a filter reason
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// CreateRequest carries the fields needed to create an indexer config.
type CreateRequest struct {
	Name       string
	Kind       string
	Enabled    bool
	Priority   int
	Settings   json.RawMessage
	MinSeeders int // 0 means "use the sensible default (5)"
}

// UpdateRequest carries the fields needed to update an indexer config.
type UpdateRequest = CreateRequest

// SearchResult pairs a plugin release with its parsed quality score.
type SearchResult struct {
	plugin.Release
	// IndexerID is the DB UUID of the indexer that returned this release.
	IndexerID      string
	QualityScore   int
	ScoreBreakdown plugin.ScoreBreakdown
	// OtherSources lists the OTHER indexer names that reported the same
	// torrent (matched by info_hash) and whose seed/peer counts were folded
	// into the median displayed on this row. Empty when the release came
	// from a single indexer or the info_hash couldn't be determined. See
	// dedupeByInfoHash for the merge logic.
	OtherSources []string
	// FilterReasons accumulates one human-readable string per safety
	// filter that flagged this release ("below minimum seeders (3 < 5)",
	// "blocklisted", etc.). The manual-search UI renders flagged rows
	// grayed-with-an-override-button so the user keeps agency; auto-grab
	// skips any row with non-empty FilterReasons. Hiding rows outright
	// creates content-loss traps, which is why we tag instead of drop.
	FilterReasons []string
	// SeedsVerified is true when Seeds and Peers hold what trackers
	// reported just now (see ApplyVerifiedSeeds), not the indexer's
	// figure, which is then kept in AdvertisedSeeds.
	SeedsVerified   bool
	AdvertisedSeeds int
	// SeedsEstimated is true when Seeds is the indexer's figure scaled
	// down by its record of inflating seed counts (see SeedAccuracy);
	// the listed figure is then in AdvertisedSeeds.
	SeedsEstimated bool
}

// maxConcurrentIndexerSearches bounds in-flight indexer HTTP searches across
// the whole service so a bulk auto-search (many movies, each fanning out to
// every enabled indexer) can't open an unbounded number of outbound
// connections at once. Shared so the bound holds across concurrent calls.
const maxConcurrentIndexerSearches = 8

// perIndexerSearchTimeout bounds how long a single indexer call may run (and
// thus hold a semaphore slot). It inherits any earlier deadline on the parent
// context, so a tight per-request budget still wins; this only stops one hung
// indexer from starving the pool or stalling the whole fan-out.
const perIndexerSearchTimeout = 25 * time.Second

// Service manages indexer configuration and search orchestration.
type Service struct {
	q     dbgen.Querier
	reg   *registry.Registry
	bus   *events.Bus
	rl    *ratelimit.Registry
	cache sync.Map      // config ID → plugin.Indexer
	sem   chan struct{} // bounds concurrent indexer searches

	health       indexerHealth // which indexers keep missing (search.go)
	healthSaveMu sync.Mutex

	metrics *searchMetrics // nil until Instrument (metrics.go)

	logger   *slog.Logger
	failures *applog.Failures // by indexer ID
}

// NewService creates a new Service.
func NewService(q dbgen.Querier, reg *registry.Registry, bus *events.Bus, rl *ratelimit.Registry) *Service {
	return &Service{
		q:   q,
		reg: reg,
		bus: bus,
		rl:  rl,
		sem: make(chan struct{}, maxConcurrentIndexerSearches),

		logger:   applog.Discard(),
		failures: applog.NewFailures(applog.Discard()),
	}
}

// SetLogger gives the service a logger. Without one it logs nothing.
func (s *Service) SetLogger(logger *slog.Logger) {
	s.logger = logger
	s.failures = applog.NewFailures(logger)
}

// answered records how a request to an indexer went, for the log. A
// request the caller gave up on says nothing about the indexer.
func (s *Service) answered(ctx context.Context, cfg Config, doing string, err error) {
	if ctx.Err() != nil {
		return
	}
	if err == nil {
		s.failures.OK(ctx, cfg.ID, "indexer answers again", "indexer", cfg.Name, "indexer_id", cfg.ID)
		return
	}
	cause := any(err)
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errSearchTimedOut) {
		cause = "timed out"
	}
	s.failures.Failed(ctx, cfg.ID, applog.Refused(err), "indexer failed",
		"indexer", cfg.Name, "indexer_id", cfg.ID, "doing", doing, "error", cause)
}

// cachedIndexer returns a cached or freshly-created indexer for the given config.
func (s *Service) cachedIndexer(kind, id string, settings json.RawMessage) (plugin.Indexer, error) {
	if v, ok := s.cache.Load(id); ok {
		return v.(plugin.Indexer), nil
	}
	idx, err := s.reg.NewIndexer(kind, settings)
	if err != nil {
		return nil, err
	}
	actual, _ := s.cache.LoadOrStore(id, idx)
	return actual.(plugin.Indexer), nil
}

// evictIndexer removes a cached indexer instance.
func (s *Service) evictIndexer(id string) {
	s.cache.Delete(id)
}

// Create persists a new indexer configuration.
func (s *Service) Create(ctx context.Context, req CreateRequest) (Config, error) {
	settings := req.Settings
	if len(settings) == 0 {
		settings = json.RawMessage("{}")
	}
	// Validate that the kind is registered.
	if _, err := s.reg.NewIndexer(req.Kind, settings); err != nil {
		return Config{}, fmt.Errorf("invalid indexer kind or settings: %w", err)
	}

	priority := req.Priority
	if priority <= 0 {
		priority = 25
	}
	minSeeders := req.MinSeeders
	if minSeeders <= 0 {
		minSeeders = 5 // matches the migration default; rejects 0–4 dead-band releases.
	}

	now := time.Now().UTC()
	row, err := s.q.CreateIndexerConfig(ctx, dbgen.CreateIndexerConfigParams{
		ID:         uuid.New().String(),
		Name:       req.Name,
		Kind:       req.Kind,
		Enabled:    req.Enabled,
		Priority:   int64(priority),
		Settings:   string(settings),
		MinSeeders: int64(minSeeders),
		CreatedAt:  now.Format(time.RFC3339),
		UpdatedAt:  now.Format(time.RFC3339),
	})
	if err != nil {
		return Config{}, fmt.Errorf("inserting indexer config: %w", err)
	}
	s.logger.InfoContext(ctx, "indexer created", "indexer", row.Name, "indexer_id", row.ID, "kind", row.Kind, "enabled", row.Enabled)

	return rowToConfig(row)
}

// Get returns an indexer config by ID. Returns ErrNotFound if absent.
func (s *Service) Get(ctx context.Context, id string) (Config, error) {
	row, err := s.q.GetIndexerConfig(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Config{}, ErrNotFound
		}
		return Config{}, fmt.Errorf("fetching indexer %q: %w", id, err)
	}
	return rowToConfig(row)
}

// List returns all indexer configs, ordered by priority then name.
func (s *Service) List(ctx context.Context) ([]Config, error) {
	rows, err := s.q.ListIndexerConfigs(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing indexer configs: %w", err)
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

// Update replaces the mutable fields of an indexer config.
// Returns ErrNotFound if the indexer does not exist.
func (s *Service) Update(ctx context.Context, id string, req UpdateRequest) (Config, error) {
	existing, err := s.q.GetIndexerConfig(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Config{}, ErrNotFound
		}
		return Config{}, fmt.Errorf("fetching indexer %q for update: %w", id, err)
	}

	// Merge: keys absent from req.Settings are preserved from existing settings.
	// This ensures secret fields (API keys) are not erased when omitted by the client.
	settings := dbutil.MergeSettings(json.RawMessage(existing.Settings), req.Settings)
	if len(settings) == 0 {
		settings = json.RawMessage("{}")
	}

	priority := req.Priority
	if priority <= 0 {
		priority = 25
	}
	// 0 from the client means "don't change", since UpdateIndexerConfig
	// sets every column unconditionally. Preserve the existing value.
	minSeeders := req.MinSeeders
	if minSeeders <= 0 {
		minSeeders = int(existing.MinSeeders)
	}
	if minSeeders <= 0 {
		minSeeders = 5
	}

	row, err := s.q.UpdateIndexerConfig(ctx, dbgen.UpdateIndexerConfigParams{
		ID:         id,
		Name:       req.Name,
		Kind:       req.Kind,
		Enabled:    req.Enabled,
		Priority:   int64(priority),
		Settings:   string(settings),
		MinSeeders: int64(minSeeders),
		UpdatedAt:  time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return Config{}, fmt.Errorf("updating indexer %q: %w", id, err)
	}
	s.evictIndexer(id)
	s.logger.InfoContext(ctx, "indexer changed", "indexer", row.Name, "indexer_id", id, "kind", row.Kind, "enabled", row.Enabled,
		"priority", row.Priority, "min_seeders", row.MinSeeders, "settings_changed", existing.Settings != row.Settings)
	return rowToConfig(row)
}

// Delete removes an indexer config. Returns ErrNotFound if absent.
func (s *Service) Delete(ctx context.Context, id string) error {
	existing, err := s.q.GetIndexerConfig(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("fetching indexer %q for delete: %w", id, err)
	}
	if err := s.q.DeleteIndexerConfig(ctx, id); err != nil {
		return fmt.Errorf("deleting indexer %q: %w", id, err)
	}
	s.rl.Remove(id)
	s.evictIndexer(id)
	s.logger.InfoContext(ctx, "indexer deleted", "indexer", existing.Name, "indexer_id", id)
	return nil
}

// Test checks the indexer because a person asked, and logs the answer.
func (s *Service) Test(ctx context.Context, id string) error {
	err := s.Ping(ctx, id)
	applog.Tested(ctx, s.logger, "indexer", id, err)
	return err
}

// Ping instantiates the indexer plugin and verifies connectivity.
func (s *Service) Ping(ctx context.Context, id string) error {
	cfg, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if err := s.rl.Wait(ctx, cfg.ID, extractRateLimit(cfg.Settings)); err != nil {
		return fmt.Errorf("rate limit wait: %w", err)
	}
	idx, err := s.reg.NewIndexer(cfg.Kind, cfg.Settings)
	if err != nil {
		return fmt.Errorf("instantiating indexer plugin: %w", err)
	}
	return idx.Test(ctx)
}

// Search queries enabled indexers for the given search query and returns
// scored, sorted results. If allowedIDs is non-nil, only indexers whose ID
// appears in the slice are searched (tag-based filtering). Pass nil to search
// all enabled indexers.
func (s *Service) Search(ctx context.Context, query plugin.SearchQuery, allowedIDs []string) ([]SearchResult, error) {
	// Automatic searches give every indexer the full wait, so they don't
	// lose a slow indexer's results (nobody re-searches for them).
	snap, err := s.search(ctx, query, allowedIDs, nil, false)
	return snap.Results, err
}

// GetRecent fetches the most recent releases from all enabled indexers and
// returns them merged and sorted by quality score descending. Errors from
// individual indexers are collected and returned alongside any results gathered.
func (s *Service) GetRecent(ctx context.Context) ([]SearchResult, error) {
	rows, err := s.q.ListEnabledIndexers(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing enabled indexers: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}

	type indexerResult struct {
		indexerID   string
		indexerName string
		releases    []plugin.Release
		err         error
		took        time.Duration
	}

	began := time.Now()
	resultsCh := make(chan indexerResult, len(rows))
	var wg sync.WaitGroup

	for _, row := range rows {
		wg.Add(1)
		go func(row dbgen.IndexerConfig) {
			defer wg.Done()
			cfg, _ := rowToConfig(row)

			// Rate limit first, holding nothing; then the same global
			// concurrency bound and per-indexer timeout as Search.
			if err := s.rl.Wait(ctx, cfg.ID, extractRateLimit(cfg.Settings)); err != nil {
				resultsCh <- indexerResult{indexerID: cfg.ID, indexerName: cfg.Name, err: err}
				return
			}
			if s.sem != nil {
				select {
				case s.sem <- struct{}{}:
					defer func() { <-s.sem }()
				case <-ctx.Done():
					resultsCh <- indexerResult{indexerID: cfg.ID, indexerName: cfg.Name, err: ctx.Err()}
					return
				}
			}
			sctx, cancel := context.WithTimeout(ctx, perIndexerSearchTimeout)
			defer cancel()
			idx, err := s.cachedIndexer(cfg.Kind, cfg.ID, cfg.Settings)
			if err != nil {
				s.answered(ctx, cfg, "recent releases", err)
				resultsCh <- indexerResult{indexerID: cfg.ID, indexerName: cfg.Name, err: err}
				return
			}
			start := time.Now()
			releases, err := idx.GetRecent(sctx)
			s.metrics.done(ctx, start, cfg.ID, "recent", len(releases), err)
			s.answered(ctx, cfg, "recent releases", err)
			resultsCh <- indexerResult{
				took:        time.Since(start),
				indexerID:   cfg.ID,
				indexerName: cfg.Name,
				releases:    releases,
				err:         err,
			}
		}(row)
	}

	wg.Wait()
	close(resultsCh)

	var allResults []SearchResult
	var errs []error
	var answers []string

	for res := range resultsCh {
		answers = append(answers, answerText(res.indexerName, len(res.releases), res.took, res.err))
		if res.err != nil {
			errs = append(errs, fmt.Errorf("indexer %q: %w", res.indexerName, res.err))
			continue
		}
		for _, r := range res.releases {
			if r.Indexer == "" {
				r.Indexer = res.indexerName
			}
			parsed := parser.Parse(r.Title)
			if r.Quality.Source == "" || r.Quality.Source == plugin.SourceUnknown {
				r.Quality = parsed.Quality()
			}
			if r.Edition == "" && parsed.Edition != "" {
				r.Edition = parsed.Edition
			}
			if r.ReleaseGroup == "" {
				r.ReleaseGroup = parsed.ReleaseGroup
			}
			allResults = append(allResults, SearchResult{
				Release:      r,
				IndexerID:    res.indexerID,
				QualityScore: r.Quality.Score(),
			})
		}
	}

	// Same min-seeders pass as Search.
	minByIndexer := make(map[string]int, len(rows))
	for _, r := range rows {
		minByIndexer[r.ID] = int(r.MinSeeders)
	}
	applySeedDiscount(allResults, s.SeedAccuracy(ctx))
	applyMinSeedersFilter(allResults, minByIndexer)

	sort.Slice(allResults, func(i, j int) bool {
		si, sj := allResults[i].QualityScore, allResults[j].QualityScore
		if si != sj {
			return si > sj
		}
		return allResults[i].Seeds > allResults[j].Seeds
	})

	// Same dedup pass as Search — collapse cross-indexer duplicates by info_hash.
	allResults = dedupeByInfoHash(allResults)

	// Every 15 minutes, and nearly always the same: the task says at INFO
	// what came of it when something did.
	s.logger.DebugContext(ctx, "read recent releases", "indexers", answers, "results", len(allResults),
		"duration_ms", time.Since(began).Milliseconds())

	var combinedErr error
	if len(errs) > 0 {
		msgs := make([]string, len(errs))
		for i, e := range errs {
			msgs[i] = e.Error()
		}
		combinedErr = fmt.Errorf("%d indexer(s) failed: %v", len(errs), msgs)
	}

	return allResults, combinedErr
}

// Grab records a grab to history and links it to the download client that
// accepted the release. Pass empty strings for downloadClientID / clientItemID
// when no client is involved. scoreBreakdownJSON is a pre-serialized
// plugin.ScoreBreakdown; pass "" when not available.
func (s *Service) Grab(ctx context.Context, movieID, indexerID string, r plugin.Release, downloadClientID, clientItemID, scoreBreakdownJSON string) (dbgen.GrabHistory, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	row, err := s.q.CreateGrabHistory(ctx, dbgen.CreateGrabHistoryParams{
		ID:                uuid.New().String(),
		MovieID:           movieID,
		IndexerID:         dbutil.NullStringFromString(indexerID),
		ReleaseGuid:       r.GUID,
		ReleaseTitle:      r.Title,
		ReleaseSource:     string(r.Quality.Source),
		ReleaseResolution: string(r.Quality.Resolution),
		ReleaseCodec:      string(r.Quality.Codec),
		ReleaseHdr:        string(r.Quality.HDR),
		Protocol:          string(r.Protocol),
		Size:              r.Size,
		DownloadClientID:  dbutil.NullStringFromString(downloadClientID),
		ClientItemID:      dbutil.NullStringFromString(clientItemID),
		GrabbedAt:         now,
		DownloadStatus:    "queued",
		DownloadedBytes:   0,
		ScoreBreakdown:    scoreBreakdownJSON,
		ReleaseEdition:    dbutil.NullStringFromString(r.Edition),
	})
	if err != nil {
		return dbgen.GrabHistory{}, fmt.Errorf("recording grab history: %w", err)
	}

	ctx = beaconlog.With(ctx, "grab_id", row.ID, "movie_id", movieID)
	client := ""
	if downloadClientID != "" {
		if dc, dcErr := s.q.GetDownloadClientConfig(ctx, downloadClientID); dcErr == nil {
			client = dc.Name
		}
	}
	s.logger.InfoContext(ctx, "release grabbed", "release", r.Title, "indexer", r.Indexer, "quality", r.Quality.Name,
		"size", r.Size, "download_client", client, "client_item_id", clientItemID)

	if s.bus != nil {
		// release_title and indexer are the keys the activity classifier
		// reads (internal/core/activity/service.go); without them the
		// activity row has no title.
		s.bus.Publish(ctx, events.Event{
			Type:    events.TypeGrabStarted,
			MovieID: movieID,
			Data: map[string]any{
				"release_title": r.Title,
				"indexer":       r.Indexer,
			},
		})
	}

	return row, nil
}

// GrabByClientItemID returns the newest grab the download client knows
// by this id: for a torrent, its info hash. sql.ErrNoRows when there is
// none.
func (s *Service) GrabByClientItemID(ctx context.Context, clientItemID string) (dbgen.GrabHistory, error) {
	return s.q.GetLatestGrabByClientItemID(ctx, clientItemID)
}

// MarkGrabFailed closes a grab as failed, which frees its movie for
// another grab. The bytes downloaded so far are kept.
func (s *Service) MarkGrabFailed(ctx context.Context, grab dbgen.GrabHistory) error {
	err := s.q.UpdateGrabStatus(ctx, dbgen.UpdateGrabStatusParams{
		ID: grab.ID, DownloadStatus: "failed", DownloadedBytes: grab.DownloadedBytes,
	})
	if err == nil {
		s.logger.InfoContext(ctx, "grab closed as failed", "grab_id", grab.ID, "movie_id", grab.MovieID, "release", grab.ReleaseTitle)
	}
	return err
}

// RestoreGrab puts back the status grab had when it was read, undoing
// MarkGrabFailed.
func (s *Service) RestoreGrab(ctx context.Context, grab dbgen.GrabHistory) error {
	err := s.q.UpdateGrabStatus(ctx, dbgen.UpdateGrabStatusParams{
		ID: grab.ID, DownloadStatus: grab.DownloadStatus, DownloadedBytes: grab.DownloadedBytes,
	})
	if err == nil {
		s.logger.InfoContext(ctx, "grab reopened", "grab_id", grab.ID, "movie_id", grab.MovieID, "release", grab.ReleaseTitle, "status", grab.DownloadStatus)
	}
	return err
}

// GrabHistory returns the grab history for a movie, newest first.
func (s *Service) GrabHistory(ctx context.Context, movieID string) ([]dbgen.GrabHistory, error) {
	return s.q.ListGrabHistoryByMovie(ctx, movieID)
}

// ActiveGrabForMovie returns the active (non-terminal) grab for a movie, if
// any. The grab_history table has a partial unique index that prevents more
// than one such row per movie — this method is the read-side counterpart that
// callers can use to detect "already downloading" state before attempting
// another grab. Returns (nil, nil) when no active grab exists.
//
// Active = download_status NOT IN ('completed', 'failed', 'removed') —
// matches the WHERE clause on idx_grab_history_active_movie.
func (s *Service) ActiveGrabForMovie(ctx context.Context, movieID string) (*dbgen.GrabHistory, error) {
	rows, err := s.q.ListGrabHistoryByMovie(ctx, movieID)
	if err != nil {
		return nil, fmt.Errorf("listing grab history: %w", err)
	}
	for i := range rows {
		switch rows[i].DownloadStatus {
		case "completed", "failed", "removed":
			continue
		}
		return &rows[i], nil
	}
	return nil, nil
}

// ListHistory returns the most recent grab history entries across all movies,
// optionally filtered by download status and/or protocol.
func (s *Service) ListHistory(ctx context.Context, limit int, status, protocol string) ([]dbgen.GrabHistory, error) {
	switch {
	case status != "" && protocol != "":
		return s.q.ListGrabHistoryByStatusAndProtocol(ctx, dbgen.ListGrabHistoryByStatusAndProtocolParams{
			DownloadStatus: status,
			Protocol:       protocol,
			Limit:          int64(limit),
		})
	case status != "":
		return s.q.ListGrabHistoryByStatus(ctx, dbgen.ListGrabHistoryByStatusParams{
			DownloadStatus: status,
			Limit:          int64(limit),
		})
	case protocol != "":
		return s.q.ListGrabHistoryByProtocol(ctx, dbgen.ListGrabHistoryByProtocolParams{
			Protocol: protocol,
			Limit:    int64(limit),
		})
	default:
		return s.q.ListGrabHistory(ctx, int64(limit))
	}
}

// answerText is one indexer's part of a search line: "Name: 12 in 1.2s".
func answerText(name string, results int, took time.Duration, err error) string {
	took = took.Round(10 * time.Millisecond)
	switch {
	case err == nil:
		return fmt.Sprintf("%s: %d in %s", name, results, took)
	case errors.Is(err, errSearchTimedOut), errors.Is(err, context.DeadlineExceeded):
		return fmt.Sprintf("%s: timed out after %s", name, took)
	case errors.Is(err, context.Canceled):
		return name + ": cancelled"
	default:
		return fmt.Sprintf("%s: failed after %s", name, took)
	}
}

func rowToConfig(row dbgen.IndexerConfig) (Config, error) {
	createdAt, err := time.Parse(time.RFC3339, row.CreatedAt)
	if err != nil {
		createdAt = time.Time{}
	}
	updatedAt, err := time.Parse(time.RFC3339, row.UpdatedAt)
	if err != nil {
		updatedAt = time.Time{}
	}
	return Config{
		ID:         row.ID,
		Name:       row.Name,
		Kind:       row.Kind,
		Enabled:    row.Enabled,
		Priority:   int(row.Priority),
		Settings:   json.RawMessage(row.Settings),
		MinSeeders: int(row.MinSeeders),
		CreatedAt:  createdAt,
		UpdatedAt:  updatedAt,
	}, nil
}

// extractRateLimit reads the rate_limit field from an indexer's settings JSON.
// Returns 0 (unlimited) if the field is absent or unparseable.
func extractRateLimit(settings json.RawMessage) int {
	var s struct {
		RateLimit int `json:"rate_limit"`
	}
	_ = json.Unmarshal(settings, &s)
	return s.RateLimit
}

// SeedCriteria holds the per-indexer seeding requirements applied to torrents
// after import. Zero values mean "use download client default".
type SeedCriteria struct {
	SeedRatio       float64 // 0 = use client default
	SeedTimeMinutes int     // 0 = no limit
}

// GetSeedCriteria loads the seed criteria from an indexer's settings JSON.
func (s *Service) GetSeedCriteria(ctx context.Context, indexerID string) (SeedCriteria, error) {
	cfg, err := s.Get(ctx, indexerID)
	if err != nil {
		return SeedCriteria{}, err
	}
	return ExtractSeedCriteria(cfg.Settings), nil
}

// ExtractSeedCriteria parses seed_ratio and seed_time_minutes from an indexer's
// settings JSON. Returns zero values if the fields are absent.
func ExtractSeedCriteria(settings json.RawMessage) SeedCriteria {
	var s struct {
		SeedRatio       float64 `json:"seed_ratio"`
		SeedTimeMinutes int     `json:"seed_time_minutes"`
	}
	_ = json.Unmarshal(settings, &s)
	return SeedCriteria{SeedRatio: s.SeedRatio, SeedTimeMinutes: s.SeedTimeMinutes}
}
