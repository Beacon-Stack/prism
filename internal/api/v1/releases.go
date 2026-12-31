package v1

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"
	"github.com/danielgtaylor/huma/v2"

	"github.com/beacon-stack/prism/internal/applog"
	"github.com/beacon-stack/prism/internal/core/autosearch"
	"github.com/beacon-stack/prism/internal/core/blocklist"
	"github.com/beacon-stack/prism/internal/core/conflict"
	"github.com/beacon-stack/prism/internal/core/dbutil"
	"github.com/beacon-stack/prism/internal/core/downloader"
	"github.com/beacon-stack/prism/internal/core/indexer"
	"github.com/beacon-stack/prism/internal/core/movie"
	"github.com/beacon-stack/prism/internal/core/quality"
	"github.com/beacon-stack/prism/internal/core/queue"
	"github.com/beacon-stack/prism/internal/core/seedcheck"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/pkg/plugin"
)

// Request / response shapes

type releaseBody struct {
	GUID    string `json:"guid"`
	Title   string `json:"title"`
	Indexer string `json:"indexer"`
	// IndexerID is the UUID of the indexer config that returned the
	// release. The grab endpoint needs this to attribute the row in
	// grab_history; without it the Top Indexers stats card stays
	// permanently empty even after successful downloads.
	IndexerID       string                `json:"indexer_id,omitempty"`
	Protocol        string                `json:"protocol"`
	DownloadURL     string                `json:"download_url"`
	InfoURL         string                `json:"info_url,omitempty"`
	InfoHash        string                `json:"info_hash,omitempty" doc:"BitTorrent info hash, when the indexer gives one"`
	Size            int64                 `json:"size"`
	Seeds           int                   `json:"seeds,omitempty"`
	Peers           int                   `json:"peers,omitempty"`
	AgeDays         float64               `json:"age_days,omitempty"`
	Quality         plugin.Quality        `json:"quality"`
	Edition         string                `json:"edition,omitempty"      doc:"Detected edition (e.g. Director's Cut, Extended)"`
	QualityScore    int                   `json:"quality_score"`
	ScoreBreakdown  plugin.ScoreBreakdown `json:"score_breakdown"`
	OtherSources    []string              `json:"other_sources,omitempty" doc:"Other indexer names that reported this same torrent (matched by info_hash); seed/peer counts above are the median across all sources"`
	SeedsVerified   bool                  `json:"seeds_verified,omitempty" doc:"True when seeds and peers are what trackers reported just now, not the indexer's listing"`
	AdvertisedSeeds int                   `json:"advertised_seeds,omitempty" doc:"The indexer's seed count, when seeds_verified is true"`
	SeedsEstimated  bool                  `json:"seeds_estimated,omitempty" doc:"True when seeds is the indexer's figure scaled down by its record of inflating seed counts; advertised_seeds holds what it listed"`
	FilterReasons   []string              `json:"filter_reasons,omitempty" doc:"Reasons this release was flagged by safety filters (min seeders, blocklist, etc.). Auto-grab skips flagged rows; manual-search shows them grayed-out with an override option."`
	Conflicts       []conflict.Conflict   `json:"conflicts,omitempty" doc:"Regressions compared to current file on disk"`
	// AlreadyGrabbedAt, when set, means a grab_history row exists for
	// this release's GUID. The UI badges the row "already grabbed" and
	// asks for confirmation before grabbing again. Other AlreadyGrabbed*
	// fields surface the existing grab's id and status. Guardrail, not
	// a hard filter — the user can still confirm and re-grab.
	AlreadyGrabbedAt     string `json:"already_grabbed_at,omitempty"`
	AlreadyGrabbedID     string `json:"already_grabbed_id,omitempty"`
	AlreadyGrabbedStatus string `json:"already_grabbed_status,omitempty"`
}

type releaseListOutput struct {
	Body []*releaseBody
}

type releasesSearchInput struct {
	MovieID string `path:"id"`
}

// grabHistoryBody is a summary of one recorded grab.
type grabHistoryBody struct {
	ID               string          `json:"id"`
	MovieID          string          `json:"movie_id"`
	IndexerID        *string         `json:"indexer_id,omitempty"`
	ReleaseGUID      string          `json:"release_guid"`
	ReleaseTitle     string          `json:"release_title"`
	Protocol         string          `json:"protocol"`
	Size             int64           `json:"size"`
	DownloadClientID *string         `json:"download_client_id,omitempty"`
	ClientItemID     *string         `json:"client_item_id,omitempty"`
	DownloadStatus   string          `json:"download_status"`
	GrabbedAt        time.Time       `json:"grabbed_at"`
	ScoreBreakdown   json.RawMessage `json:"score_breakdown,omitempty"`
}

// grabInput carries the release the client wants to grab.
type grabInput struct {
	MovieID string `path:"id"`
	Body    grabReleaseBody
}

type grabReleaseBody struct {
	GUID        string          `json:"guid"`
	Title       string          `json:"title"`
	IndexerID   string          `json:"indexer_id,omitempty"`
	Protocol    string          `json:"protocol"`
	DownloadURL string          `json:"download_url"`
	Size        int64           `json:"size"`
	Quality     json.RawMessage `json:"quality,omitempty"`
	// ReplaceGrabID swaps releases: the movie's active download with this
	// grab ID is removed, with its partial data, once the new release has
	// been accepted by the download client.
	// UncheckedSeeds is the indexer's seed count for a release whose
	// count was not checked with trackers. It is compared with what the
	// download finds, to learn how far the indexer can be trusted.
	UncheckedSeeds int    `json:"unchecked_seeds,omitempty" doc:"The indexer's listed seed count, when it was not checked with trackers"`
	ReplaceGrabID  string `json:"replace_grab_id,omitempty" doc:"Grab ID of this movie's active download to remove in favour of this release"`
}

type grabOutput struct {
	Body *grabHistoryBody
}

// Auto-search shapes

type autoSearchInput struct {
	MovieID string `path:"id"`
}

type autoSearchOutput struct {
	Body *autosearch.Result
}

type bulkSearchInput struct {
	Body struct {
		MovieIDs []string `json:"movie_ids" minItems:"1" maxItems:"100" doc:"Movie UUIDs to search (max 100)"`
	}
}

type bulkSearchAcceptedBody struct {
	Message string `json:"message"`
	Total   int    `json:"total"`
}

type bulkSearchAcceptedOutput struct {
	Body bulkSearchAcceptedBody
}

// Helpers

func bestFileQuality(files []movie.FileInfo) plugin.Quality {
	var best plugin.Quality
	for _, f := range files {
		if f.Quality.BetterThan(best) {
			best = f.Quality
		}
	}
	return best
}

func bestFileEdition(files []movie.FileInfo) string {
	var bestQ plugin.Quality
	var bestEdition string
	for _, f := range files {
		if f.Quality.BetterThan(bestQ) {
			bestQ = f.Quality
			bestEdition = f.Edition
		}
	}
	return bestEdition
}

// indexLatestGrabsByGUID returns a map of release GUID → most-recent
// grab row for that GUID. The search handler uses this to badge
// releases the user has already grabbed (see "Already grabbed"
// guardrail).
//
// "Most recent" is determined by GrabbedAt string comparison. The
// column stores RFC3339 UTC timestamps which sort lexically the same
// as chronologically, so a string compare is the right tiebreaker.
func indexLatestGrabsByGUID(rows []dbgen.GrabHistory) map[string]dbgen.GrabHistory {
	out := make(map[string]dbgen.GrabHistory, len(rows))
	for _, gr := range rows {
		if existing, ok := out[gr.ReleaseGuid]; !ok || gr.GrabbedAt > existing.GrabbedAt {
			out[gr.ReleaseGuid] = gr
		}
	}
	return out
}

func indexerResultToBody(r indexer.SearchResult) *releaseBody {
	return &releaseBody{
		GUID:            r.GUID,
		Title:           r.Title,
		Indexer:         r.Indexer,
		IndexerID:       r.IndexerID,
		Protocol:        string(r.Protocol),
		DownloadURL:     r.DownloadURL,
		InfoURL:         r.InfoURL,
		InfoHash:        r.InfoHash,
		Size:            r.Size,
		Seeds:           r.Seeds,
		Peers:           r.Peers,
		AgeDays:         r.AgeDays,
		Quality:         r.Quality,
		Edition:         r.Edition,
		QualityScore:    r.QualityScore,
		ScoreBreakdown:  r.ScoreBreakdown,
		OtherSources:    r.OtherSources,
		FilterReasons:   r.FilterReasons,
		SeedsVerified:   r.SeedsVerified,
		AdvertisedSeeds: r.AdvertisedSeeds,
		SeedsEstimated:  r.SeedsEstimated,
	}
}

// Route registration

// RegisterReleaseRoutes registers the release search, grab, and auto-search endpoints.
// downloaderSvc may be nil; in that case grabs are recorded to history without
// being sent to a download client.
// blocklistSvc may be nil; in that case blocklist checking is skipped.
// qualitySvc may be nil; in that case score breakdowns are omitted from responses.
// autoSearchSvc may be nil; in that case auto-search endpoints are not registered.
// queueSvc may be nil; in that case a grab cannot replace an active download.
func RegisterReleaseRoutes(api huma.API, indexerSvc *indexer.Service, movieSvc *movie.Service, downloaderSvc *downloader.Service, blocklistSvc *blocklist.Service, qualitySvc *quality.Service, autoSearchSvc *autosearch.Service, queueSvc *queue.Service, logger *slog.Logger) {
	// Seed counts are checked through Haul, when there is one.
	var seedSvc *seedcheck.Service
	if downloaderSvc != nil {
		seedSvc = seedcheck.NewService(downloaderSvc)
	}

	// GET /api/v1/movies/{id}/releases
	huma.Register(api, huma.Operation{
		OperationID: "search-releases",
		Method:      http.MethodGet,
		Path:        "/api/v1/movies/{id}/releases",
		Summary:     "Search for releases for a movie across all enabled indexers",
		Tags:        []string{"Releases"},
	}, func(ctx context.Context, input *releasesSearchInput) (*releaseListOutput, error) {
		rs, err := newReleaseSearch(ctx, input.MovieID, indexerSvc, movieSvc, qualitySvc)
		if err != nil {
			return nil, err
		}
		ctx = manualSearch(ctx, rs.movie)
		results, searchErr := indexerSvc.Search(ctx, rs.query, nil)
		rs.verifySeeds(ctx, seedSvc, indexerSvc, results, logger)
		bodies := rs.bodies(results)
		rs.logShown(ctx, logger, len(results), len(bodies))
		if len(bodies) == 0 && searchErr != nil {
			return nil, huma.NewError(http.StatusBadGateway, searchErr.Error())
		}
		return &releaseListOutput{Body: bodies}, nil
	})

	// GET /api/v1/movies/{id}/releases/stream: the same search, sent as
	// it happens, for the search window.
	registerReleaseStream(api, indexerSvc, movieSvc, qualitySvc, seedSvc, logger)

	// POST /api/v1/movies/{id}/releases/grab
	huma.Register(api, huma.Operation{
		OperationID:   "grab-release",
		Method:        http.MethodPost,
		Path:          "/api/v1/movies/{id}/releases/grab",
		Summary:       "Grab a release — submits to a download client and records history",
		Tags:          []string{"Releases"},
		DefaultStatus: http.StatusCreated,
	}, func(ctx context.Context, input *grabInput) (*grabOutput, error) {
		out, err := grabRelease(ctx, grabDeps{
			indexerSvc: indexerSvc, movieSvc: movieSvc, downloaderSvc: downloaderSvc, blocklistSvc: blocklistSvc,
			qualitySvc: qualitySvc, queueSvc: queueSvc, logger: logger,
		}, input.MovieID, input.Body)
		if err != nil {
			return nil, err
		}
		return &grabOutput{Body: out}, nil
	})

	if autoSearchSvc == nil {
		return
	}

	registerResearchRoute(api, researchDeps{
		grabs: indexerSvc, blocklist: blocklistSvc, clients: downloaderSvc,
		replace: autoSearchSvc.ReplaceGrab, logger: logger,
	})

	// POST /api/v1/movies/{id}/search — single-movie automatic search.
	huma.Register(api, huma.Operation{
		OperationID: "auto-search-movie",
		Method:      http.MethodPost,
		Path:        "/api/v1/movies/{id}/search",
		Summary:     "Automatic search — find the best release and grab it",
		Description: "Searches all indexers, picks the best release that satisfies the movie's quality profile, and submits it to a download client. Works on both monitored and unmonitored movies.",
		Tags:        []string{"Releases"},
	}, func(ctx context.Context, input *autoSearchInput) (*autoSearchOutput, error) {
		result, err := searchAskedFor(movieSvc, autoSearchSvc)(ctx, input.MovieID)
		if err != nil {
			return nil, autoSearchError(err)
		}
		return &autoSearchOutput{Body: result}, nil
	})

	// GET /api/v1/movies/{id}/releases/explain — dry-run search returning per-candidate decisions.
	huma.Register(api, huma.Operation{
		OperationID: "explain-releases",
		Method:      http.MethodGet,
		Path:        "/api/v1/movies/{id}/releases/explain",
		Summary:     "Explain why each release candidate would be grabbed or skipped",
		Description: "Performs a dry-run search: evaluates every candidate against the quality profile and custom formats, returning a decision for each. Does not grab anything.",
		Tags:        []string{"Releases"},
	}, func(ctx context.Context, input *releasesSearchInput) (*struct{ Body *autosearch.ExplainResult }, error) {
		result, err := autoSearchSvc.SearchMovieExplain(applog.Trigger(ctx, "manual"), input.MovieID)
		if err != nil {
			if errors.Is(err, movie.ErrNotFound) {
				return nil, huma.Error404NotFound("movie not found")
			}
			return nil, huma.NewError(http.StatusInternalServerError, err.Error())
		}
		return &struct{ Body *autosearch.ExplainResult }{Body: result}, nil
	})

	// POST /api/v1/movies/search — bulk automatic search (async).
	huma.Register(api, huma.Operation{
		OperationID:   "bulk-auto-search",
		Method:        http.MethodPost,
		Path:          "/api/v1/movies/search",
		Summary:       "Bulk automatic search — search and grab for multiple movies",
		Description:   "Accepts up to 100 movie IDs, returns 202 immediately, and processes searches asynchronously. Progress is pushed via WebSocket events (bulk_search_progress, bulk_search_complete).",
		Tags:          []string{"Releases"},
		DefaultStatus: http.StatusAccepted,
	}, func(ctx context.Context, input *bulkSearchInput) (*bulkSearchAcceptedOutput, error) {
		ids := input.Body.MovieIDs
		if len(ids) > autosearch.MaxBulkMovies {
			return nil, huma.NewError(http.StatusBadRequest,
				"too many movie IDs (max 100)")
		}

		// Run async — detach from the HTTP request context.
		go autoSearchSvc.SearchMovies(applog.Trigger(beaconlog.Detach(ctx), "manual"), ids)

		return &bulkSearchAcceptedOutput{Body: bulkSearchAcceptedBody{
			Message: "bulk search started",
			Total:   len(ids),
		}}, nil
	})
}

// searchAskedFor returns the search for a movie a person asked for: the
// movie's Search button, or grabbing a removed file again. A person asking
// ends the movie's hold first; automatic searches (search on add, bulk
// search, a replacement for a stalled download) call SearchMovie as it is,
// which skips a held movie.
func searchAskedFor(movieSvc *movie.Service, autoSearchSvc *autosearch.Service) func(context.Context, string) (*autosearch.Result, error) {
	return func(ctx context.Context, movieID string) (*autosearch.Result, error) {
		ctx = applog.Trigger(ctx, "manual")
		if _, err := movieSvc.EndHold(ctx, movieID); err != nil && !errors.Is(err, movie.ErrNotFound) {
			return nil, err
		}
		return autoSearchSvc.SearchMovie(ctx, movieID)
	}
}

// grabDeps is what grabbing a chosen release needs.
type grabDeps struct {
	indexerSvc    *indexer.Service
	movieSvc      *movie.Service
	downloaderSvc *downloader.Service
	blocklistSvc  *blocklist.Service
	qualitySvc    *quality.Service
	queueSvc      *queue.Service
	logger        *slog.Logger
}

// grabRelease sends a chosen release to a download client and records
// the grab. It is the one path for grabbing a release a person picked:
// from a search, or again after its file was removed. Errors are huma
// errors, ready to return.
func grabRelease(ctx context.Context, d grabDeps, movieID string, body grabReleaseBody) (*grabHistoryBody, error) {
	indexerSvc, movieSvc, downloaderSvc, blocklistSvc, qualitySvc, queueSvc, logger :=
		d.indexerSvc, d.movieSvc, d.downloaderSvc, d.blocklistSvc, d.qualitySvc, d.queueSvc, d.logger
	mov, err := movieSvc.Get(ctx, movieID)
	if err != nil {
		if errors.Is(err, movie.ErrNotFound) {
			return nil, huma.Error404NotFound("movie not found")
		}
		return nil, huma.NewError(http.StatusInternalServerError, "failed to get movie", err)
	}
	ctx = beaconlog.With(applog.Trigger(ctx, "manual"), "movie_id", movieID, "title", mov.Title)

	var qual plugin.Quality
	if len(body.Quality) > 0 {
		_ = json.Unmarshal(body.Quality, &qual)
	}

	release := plugin.Release{
		GUID:        body.GUID,
		Title:       body.Title,
		Protocol:    plugin.Protocol(body.Protocol),
		DownloadURL: body.DownloadURL,
		Size:        body.Size,
		Quality:     qual,
		// Tell Haul which movie this is, so its history can answer
		// "have I downloaded anything for this movie?".
		MediaTitle: mov.Title,
		MediaYear:  mov.Year,
		TMDBID:     mov.TMDBID,
		MovieID:    mov.ID,
	}

	// Reject releases that are on the blocklist.
	if blocklistSvc != nil {
		blocked, blErr := blocklistSvc.IsBlocklisted(ctx, body.GUID)
		if blErr != nil {
			logger.WarnContext(ctx, "grab: blocklist check failed", "release", body.Title, "error", blErr)
		} else if blocked {
			return nil, huma.NewError(http.StatusConflict, "release is blocklisted")
		}
	}

	// Precheck: refuse to grab if there's already an active download for
	// this movie. Without this, we would submit the new release to the
	// download client and THEN fail at the grab_history insert because of
	// the unique partial index idx_grab_history_active_movie — leaving an
	// orphan download in the client with no Prism record. Returning 409
	// here gives the user a clear error and keeps the download client in
	// a known state.
	var replacing *dbgen.GrabHistory
	if existing, ageErr := indexerSvc.ActiveGrabForMovie(ctx, movieID); ageErr != nil {
		logger.WarnContext(ctx, "grab: active-grab precheck failed", "movie_id", movieID, "error", ageErr)
	} else if existing != nil && queueSvc != nil && body.ReplaceGrabID == existing.ID {
		replacing = existing
	} else if existing != nil {
		return nil, huma.NewError(http.StatusConflict,
			"already downloading another release for this movie ("+existing.ReleaseTitle+
				"). Remove it from the queue first if you want to grab a different one.")
	}

	// Submit to download client when one is configured.
	var dcID, itemID string
	if downloaderSvc != nil {
		id, item, err := downloaderSvc.Add(ctx, release, nil)
		if err != nil {
			if errors.Is(err, downloader.ErrNoCompatibleClient) {
				return nil, huma.NewError(http.StatusServiceUnavailable,
					"no download client configured for this protocol — add one at /api/v1/download-clients", err)
			}
			// Auto-blocklist releases that the download client rejects.
			if blocklistSvc != nil {
				blErr := blocklistSvc.Add(ctx, movieID, body.GUID, body.Title,
					body.IndexerID, body.Protocol, body.Size, "grab failed")
				if blErr != nil && !errors.Is(blErr, blocklist.ErrAlreadyBlocklisted) {
					logger.WarnContext(ctx, "grab: failed to auto-blocklist rejected release",
						"release", body.Title, "error", blErr)
				}
			}
			logger.WarnContext(ctx, "grab: the download client did not take the release",
				"release", body.Title, "protocol", body.Protocol, "error", err)
			return nil, huma.NewError(http.StatusBadGateway, "download client: "+err.Error())
		}
		dcID = id
		itemID = item
	}

	// A swap removes the old download only now, when the new one is
	// safely in the download client. If the old one won't go, the
	// new one is taken back out so the movie isn't downloading twice.
	if replacing != nil {
		if rmErr := queueSvc.RemoveFromQueue(ctx, replacing.ID, true); rmErr != nil {
			logger.WarnContext(ctx, "grab: could not remove the download being replaced",
				"movie_id", movieID, "grab_id", replacing.ID, "error", rmErr)
			if dcID != "" && itemID != "" {
				if c, cErr := downloaderSvc.ClientFor(ctx, dcID); cErr == nil {
					_ = c.Remove(ctx, itemID, true)
				}
			}
			return nil, huma.NewError(http.StatusBadGateway,
				"could not remove the current download ("+replacing.ReleaseTitle+"), so nothing was changed: "+rmErr.Error())
		}
		logger.InfoContext(ctx, "grab: replaced a download",
			"movie_id", movieID, "removed", replacing.ReleaseTitle, "grabbed", body.Title)
	}

	// Compute score breakdown against the movie's quality profile.
	var breakdownJSON string
	if qualitySvc != nil {
		if p, pErr := qualitySvc.Get(ctx, mov.QualityProfileID); pErr == nil {
			_, bd := p.ScoreWithBreakdown(release.Quality)
			if b, bErr := json.Marshal(bd); bErr == nil {
				breakdownJSON = string(b)
			}
		}
	}

	history, err := indexerSvc.Grab(ctx, movieID, body.IndexerID, release, dcID, itemID, breakdownJSON)
	if err != nil {
		// Race-window safety net: another grab for this movie raced ahead
		// of us between the precheck above and this insert, hitting the
		// idx_grab_history_active_movie unique index. We've already
		// submitted to the download client at this point, so a successful
		// grab is now ALSO orphaned in the client — log loudly so the
		// operator can clean up. (Prevention is the precheck; this is the
		// belt-and-braces.)
		if dbutil.IsUniqueViolation(err) {
			logger.ErrorContext(ctx, "grab: race lost on active-grab unique index — download client may have an orphan",
				"release", body.Title,
				"download_client_id", dcID,
				"item_id", itemID,
			)
			return nil, huma.NewError(http.StatusConflict,
				"another grab for this movie was recorded just now. The new release was sent to the download client but has no Prism record — remove it manually if you don't want it.")
		}
		logger.ErrorContext(ctx, "grab: failed to record grab history",
			"release", body.Title,
			"indexer_id", body.IndexerID,
			"download_client_id", dcID,
			"item_id", itemID,
			"error", err,
		)
		return nil, huma.NewError(http.StatusInternalServerError, "failed to record grab: "+err.Error())
	}

	indexerSvc.NoteAdvertisedSeeds(ctx, body.IndexerID, body.GUID, body.UncheckedSeeds)

	// A person picked this release: if the movie was held after its file
	// was removed, it no longer is.
	if _, err := movieSvc.EndHold(ctx, movieID); err != nil {
		logger.WarnContext(ctx, "grab: could not end the movie's hold", "movie_id", movieID, "error", err)
	}

	grabbedAt, _ := time.Parse(time.RFC3339, history.GrabbedAt)
	out := &grabHistoryBody{
		ID:               history.ID,
		MovieID:          history.MovieID,
		IndexerID:        dbutil.NullStringPtr(history.IndexerID),
		ReleaseGUID:      history.ReleaseGuid,
		ReleaseTitle:     history.ReleaseTitle,
		Protocol:         history.Protocol,
		Size:             history.Size,
		DownloadClientID: dbutil.NullStringPtr(history.DownloadClientID),
		ClientItemID:     dbutil.NullStringPtr(history.ClientItemID),
		DownloadStatus:   history.DownloadStatus,
		GrabbedAt:        grabbedAt,
	}
	if history.ScoreBreakdown != "" {
		out.ScoreBreakdown = json.RawMessage(history.ScoreBreakdown)
	}
	return out, nil
}

// autoSearchError turns an automatic search's error into a huma error.
func autoSearchError(err error) error {
	if errors.Is(err, movie.ErrNotFound) {
		return huma.Error404NotFound("movie not found")
	}
	errMsg := err.Error()
	switch {
	case strings.Contains(errMsg, "no download client configured"):
		return huma.NewError(http.StatusServiceUnavailable, errMsg)
	case strings.Contains(errMsg, "all indexers failed"):
		return huma.NewError(http.StatusBadGateway, errMsg)
	default:
		return huma.NewError(http.StatusInternalServerError, errMsg)
	}
}
