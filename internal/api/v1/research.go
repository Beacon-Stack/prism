package v1

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/beacon-stack/prism/internal/core/autosearch"
	"github.com/beacon-stack/prism/internal/core/blocklist"
	"github.com/beacon-stack/prism/internal/core/dbutil"
	"github.com/beacon-stack/prism/internal/core/movie"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/pkg/plugin"
)

// researchDeps is what "find another release for this torrent" needs.
// The services are named by what is used of them so the flow can be
// tested without indexers or a download client.
type researchDeps struct {
	grabs interface {
		GrabByClientItemID(ctx context.Context, clientItemID string) (dbgen.GrabHistory, error)
	}
	blocklist interface {
		Add(ctx context.Context, movieID, releaseGUID, releaseTitle, indexerID, protocol string, size int64, notes string) error
	}
	clients interface {
		ClientFor(ctx context.Context, configID string) (plugin.DownloadClient, error)
	}
	// replace grabs another release in the stalled grab's place, or leaves
	// that grab as it was.
	replace func(ctx context.Context, old dbgen.GrabHistory) (*autosearch.Result, error)
	logger  *slog.Logger
}

// researchBody is the answer Haul reads. Pilot answers the same request
// in the same shape.
type researchBody struct {
	Result       string `json:"result" enum:"grabbed,no_match,skipped" doc:"grabbed: another release is downloading. no_match and skipped: none was started; reason says why"`
	ReleaseTitle string `json:"release_title,omitempty" doc:"The release that is downloading now"`
	Reason       string `json:"reason,omitempty"`
}

var errNoGrabForHash = errors.New("no grab found for that info hash")

// researchByHash replaces a download that is going nowhere. The movie is
// searched first. Only once another release is downloading is the stalled
// one blocklisted and its torrent removed from the download client (what
// was downloaded stays on disk). When nothing is found, nothing changes.
func researchByHash(ctx context.Context, d researchDeps, hash string) (*researchBody, error) {
	grab, err := d.grabs.GrabByClientItemID(ctx, hash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNoGrabForHash
	}
	if err != nil {
		return nil, err
	}

	res, err := d.replace(ctx, grab)
	if err != nil {
		return nil, err
	}
	out := &researchBody{Result: res.Status, Reason: res.Reason}
	if res.Status != autosearch.StatusGrabbed {
		return out, nil
	}
	if res.Grab != nil {
		out.ReleaseTitle = res.Grab.ReleaseTitle
	}

	// The new release is downloading. Finish the swap even if whoever
	// asked has stopped waiting, or both torrents would stay.
	ctx = context.WithoutCancel(ctx)
	if d.blocklist != nil {
		err := d.blocklist.Add(ctx, grab.MovieID, grab.ReleaseGuid, grab.ReleaseTitle,
			dbutil.NullStringValue(grab.IndexerID), grab.Protocol, grab.Size,
			"stalled in the download client; a person asked for another release")
		if err != nil && !errors.Is(err, blocklist.ErrAlreadyBlocklisted) {
			d.logger.WarnContext(ctx, "research: could not blocklist the stalled release", "release", grab.ReleaseTitle, "error", err)
		}
	}
	if d.clients != nil && grab.DownloadClientID != nil && grab.ClientItemID != nil {
		client, err := d.clients.ClientFor(ctx, *grab.DownloadClientID)
		if err == nil {
			err = client.Remove(ctx, *grab.ClientItemID, false)
		}
		if err != nil && !errors.Is(err, plugin.ErrItemNotFound) {
			d.logger.WarnContext(ctx, "research: the stalled download could not be removed from its client",
				"release", grab.ReleaseTitle, "error", err)
			out.Reason = "the stalled download could not be removed from its client: " + err.Error()
		}
	}
	d.logger.InfoContext(ctx, "research: swapped a stalled download",
		"removed", grab.ReleaseTitle, "grabbed", out.ReleaseTitle)
	return out, nil
}

// registerResearchRoute wires POST /api/v1/grabs/by-hash/{hash}/research,
// which Haul calls when a person asks for a better release of a stalled
// torrent. Haul knows only the info hash.
func registerResearchRoute(api huma.API, d researchDeps) {
	type input struct {
		Hash string `path:"hash" doc:"Info hash of the stalled torrent"`
	}
	type output struct {
		Body *researchBody
	}
	huma.Register(api, huma.Operation{
		OperationID: "research-by-info-hash",
		Method:      http.MethodPost,
		Path:        "/api/v1/grabs/by-hash/{hash}/research",
		Summary:     "Replace a stalled download with another release",
		Description: "Finds the grab by its torrent's info hash and searches the movie for the best other release. Once that is in the download client, the stalled release is blocklisted and its torrent removed (downloaded data stays on disk). When nothing is found, nothing changes. 404 when no grab has that hash.",
		Tags:        []string{"Releases"},
	}, func(ctx context.Context, in *input) (*output, error) {
		body, err := researchByHash(ctx, d, in.Hash)
		switch {
		case err == nil:
			return &output{Body: body}, nil
		case errors.Is(err, errNoGrabForHash):
			return nil, huma.Error404NotFound(err.Error())
		case errors.Is(err, movie.ErrNotFound):
			return nil, huma.Error404NotFound("the movie this download was for is gone")
		case strings.Contains(err.Error(), "no download client configured"):
			return nil, huma.NewError(http.StatusServiceUnavailable, err.Error())
		case strings.Contains(err.Error(), "all indexers failed"):
			return nil, huma.NewError(http.StatusBadGateway, err.Error())
		default:
			return nil, huma.NewError(http.StatusInternalServerError, "failed to look for another release", err)
		}
	})
}
