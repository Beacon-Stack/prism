package v1

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/beacon-stack/prism/internal/core/autosearch"
	"github.com/beacon-stack/prism/internal/core/blocklist"
	"github.com/beacon-stack/prism/internal/core/downloader"
	"github.com/beacon-stack/prism/internal/core/indexer"
	"github.com/beacon-stack/prism/internal/core/movie"
	"github.com/beacon-stack/prism/internal/core/quality"
	"github.com/beacon-stack/prism/internal/core/queue"
	"github.com/beacon-stack/prism/internal/core/removal"
)

// regrabDeps is what downloading a removed file again needs. The steps
// are named by what is used of them, so the choice between the same
// release and a search can be tested without indexers.
type regrabDeps struct {
	removed  func(ctx context.Context, id string) (removal.RemovedFile, error)
	releases func(ctx context.Context, movieID string) ([]indexer.SearchResult, error)
	grab     func(ctx context.Context, movieID string, body grabReleaseBody) (*grabHistoryBody, error)
	search   func(ctx context.Context, movieID string) (*autosearch.Result, error)
}

type regrabBody struct {
	Result       string `json:"result" enum:"grabbed,no_match,skipped" doc:"grabbed: a release is downloading. no_match and skipped: none was started; reason says why"`
	SameRelease  bool   `json:"same_release" doc:"True when the release the file came from was found and grabbed; false when Prism searched for the movie instead"`
	ReleaseTitle string `json:"release_title,omitempty" doc:"The release that is downloading now"`
	Reason       string `json:"reason,omitempty"`
}

// regrab downloads a removed file again: the release it came from when
// the record names one and an indexer still lists it, otherwise the best
// release a normal search for the movie finds.
func regrab(ctx context.Context, d regrabDeps, id string) (*regrabBody, error) {
	f, err := d.removed(ctx, id)
	if err != nil {
		return nil, removalError(err, "read the removed file")
	}
	if f.MovieID == "" {
		return nil, huma.Error422UnprocessableEntity("the movie is no longer in Prism. Add it again to download it")
	}

	var why string
	switch {
	case f.Release.GUID == "" && f.Release.ClientItemID == "":
		why = "Prism does not know which release the file came from, so it searched for the movie"
	default:
		results, err := d.releases(ctx, f.MovieID)
		if r, ok := sameRelease(results, f.Release); ok {
			h, err := d.grab(ctx, f.MovieID, grabBodyFor(r))
			if err != nil {
				return nil, err
			}
			return &regrabBody{Result: autosearch.StatusGrabbed, SameRelease: true, ReleaseTitle: h.ReleaseTitle}, nil
		}
		if err != nil {
			why = "the indexers could not be asked for the same release, so Prism searched for the movie"
		} else {
			why = "no indexer lists the same release any more, so Prism searched for the movie"
		}
	}

	res, err := d.search(ctx, f.MovieID)
	if err != nil {
		return nil, autoSearchError(err)
	}
	out := &regrabBody{Result: res.Status, Reason: why}
	if res.Reason != "" {
		out.Reason += ": " + res.Reason
	}
	if res.Grab != nil {
		out.ReleaseTitle = res.Grab.ReleaseTitle
	}
	return out, nil
}

// sameRelease finds the release a removed file came from among search
// results: by its GUID, or for a torrent by its info hash (an indexer may
// list it under another GUID, and listings of one torrent are merged).
func sameRelease(results []indexer.SearchResult, rel removal.Release) (indexer.SearchResult, bool) {
	for _, r := range results {
		if rel.GUID != "" && r.GUID == rel.GUID {
			return r, true
		}
	}
	if rel.Protocol != "torrent" || rel.ClientItemID == "" {
		return indexer.SearchResult{}, false
	}
	for _, r := range results {
		if r.InfoHash != "" && strings.EqualFold(r.InfoHash, rel.ClientItemID) {
			return r, true
		}
	}
	return indexer.SearchResult{}, false
}

func grabBodyFor(r indexer.SearchResult) grabReleaseBody {
	b := grabReleaseBody{
		GUID: r.GUID, Title: r.Title, IndexerID: r.IndexerID, Protocol: string(r.Protocol),
		DownloadURL: r.DownloadURL, Size: r.Size,
	}
	if q, err := json.Marshal(r.Quality); err == nil {
		b.Quality = q
	}
	if !r.SeedsVerified {
		b.UncheckedSeeds = r.ListedSeeds()
	}
	return b
}

// RegisterRemovedFileGrabRoute registers POST
// /api/v1/removed-files/{id}/grab, which downloads a removed file again
// through Prism's usual grab and search.
func RegisterRemovedFileGrabRoute(api huma.API, svc *removal.Service, indexerSvc *indexer.Service, movieSvc *movie.Service,
	downloaderSvc *downloader.Service, blocklistSvc *blocklist.Service, qualitySvc *quality.Service,
	autoSearchSvc *autosearch.Service, queueSvc *queue.Service, logger *slog.Logger) {
	gd := grabDeps{
		indexerSvc: indexerSvc, movieSvc: movieSvc, downloaderSvc: downloaderSvc, blocklistSvc: blocklistSvc,
		qualitySvc: qualitySvc, queueSvc: queueSvc, logger: logger,
	}
	d := regrabDeps{
		removed: svc.GetRemoved,
		releases: func(ctx context.Context, movieID string) ([]indexer.SearchResult, error) {
			rs, err := newReleaseSearch(ctx, movieID, indexerSvc, movieSvc, qualitySvc)
			if err != nil {
				return nil, err
			}
			return indexerSvc.Search(ctx, rs.query, nil)
		},
		grab: func(ctx context.Context, movieID string, body grabReleaseBody) (*grabHistoryBody, error) {
			return grabRelease(ctx, gd, movieID, body)
		},
		search: searchAskedFor(movieSvc, autoSearchSvc),
	}
	type output struct {
		Body *regrabBody
	}
	huma.Register(api, huma.Operation{
		OperationID: "grab-removed-file-again",
		Method:      http.MethodPost,
		Path:        "/api/v1/removed-files/{id}/grab",
		Summary:     "Download a removed file again",
		Description: "Grabs the release the file came from when the record names one and an indexer still lists it (matched by GUID, or by info hash for a torrent). Otherwise searches for the movie and grabs the best release its quality profile wants, as the movie's Search button does. Errors are those of the grab and the search.",
		Tags:        []string{"Removal requests"},
	}, func(ctx context.Context, in *removalIDInput) (*output, error) {
		body, err := regrab(ctx, d, in.ID)
		if err != nil {
			return nil, err
		}
		return &output{Body: body}, nil
	})
}
