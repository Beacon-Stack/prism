package v1

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"time"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"
	"github.com/danielgtaylor/huma/v2"

	"github.com/beacon-stack/prism/internal/availability"
	"github.com/beacon-stack/prism/internal/core/edition"
	"github.com/beacon-stack/prism/internal/core/mediainfo"
	"github.com/beacon-stack/prism/internal/core/mediamanagement"
	"github.com/beacon-stack/prism/internal/core/movie"
	"github.com/beacon-stack/prism/internal/core/recyclebin"
	"github.com/beacon-stack/prism/internal/core/renamer"
	"github.com/beacon-stack/prism/internal/core/tag"
	"github.com/beacon-stack/prism/internal/core/watchsync"
	"github.com/beacon-stack/prism/internal/metadata/tmdb"
)

// Movie file shapes

type renamePreviewItemBody struct {
	FileID  string `json:"file_id"`
	OldPath string `json:"old_path"`
	NewPath string `json:"new_path"`
}

type renameFolderBody struct {
	OldPath string `json:"old_path"`
	NewPath string `json:"new_path"`
}

type renameMovieInput struct {
	ID     string `path:"id"`
	DryRun bool   `query:"dry_run"`
	Scope  string `query:"scope" enum:"file,folder,both" default:"file" doc:"What may change. file: the file's name, in the folder it is in. folder: the movie's folder, file names untouched. both: both"`
}

type renameMovieOutput struct {
	Body struct {
		DryRun  bool                    `json:"dry_run"`
		Scope   string                  `json:"scope" doc:"The scope that was applied"`
		Renamed []renamePreviewItemBody `json:"renamed" doc:"Tracked files and where each is (or would be) now"`
		Folders []renameFolderBody      `json:"folders" doc:"Folders renamed as a whole. Everything in one moved with it, files Prism does not track included"`
	}
}

type movieFileBody struct {
	ID            string          `json:"id"`
	MovieID       string          `json:"movie_id"`
	Path          string          `json:"path"`
	SizeBytes     int64           `json:"size_bytes"`
	Quality       any             `json:"quality"`
	Edition       string          `json:"edition,omitempty"`
	ImportedAt    time.Time       `json:"imported_at"`
	MediainfoJSON json.RawMessage `json:"mediainfo,omitempty"`
	Missing       bool            `json:"missing,omitempty" doc:"The file is not at its recorded path"`
}

type movieFilesListOutput struct {
	Body []*movieFileBody
}

type movieFileDeleteInput struct {
	ID     string `path:"id"`
	FileID string `path:"fileId"`
	// DeleteFromDisk instructs the server to also remove the file on disk.
	DeleteFromDisk bool `query:"delete_from_disk"`
}

// Request / response shapes

type movieBody struct {
	ID                  string           `json:"id"                             doc:"Movie UUID"`
	TMDBID              int              `json:"tmdb_id"                        doc:"TMDB movie ID"`
	IMDBID              string           `json:"imdb_id,omitempty"              doc:"IMDB movie ID"`
	Title               string           `json:"title"                          doc:"Movie title"`
	OriginalTitle       string           `json:"original_title"                 doc:"Original-language title"`
	Year                int              `json:"year"                           doc:"Release year"`
	Overview            string           `json:"overview"                       doc:"Plot summary"`
	RuntimeMinutes      int              `json:"runtime_minutes"                doc:"Runtime in minutes"`
	Genres              []string         `json:"genres"                         doc:"Genre list"`
	PosterURL           string           `json:"poster_url,omitempty"           doc:"TMDB poster path"`
	FanartURL           string           `json:"fanart_url,omitempty"           doc:"TMDB backdrop/fanart path"`
	Status              string           `json:"status"                         doc:"Release status: released or announced"`
	Monitored           bool             `json:"monitored"                      doc:"Whether the movie is monitored for downloads"`
	LibraryID           string           `json:"library_id"                     doc:"Parent library UUID"`
	QualityProfileID    string           `json:"quality_profile_id"             doc:"Quality profile UUID"`
	MinimumAvailability string           `json:"minimum_availability"           doc:"Minimum availability before grabbing: tba, announced, in_cinemas, released"`
	PreferredEdition    string           `json:"preferred_edition,omitempty"    doc:"Preferred edition (e.g. Director's Cut, Extended); empty = no preference"`
	ReleaseDate         string           `json:"release_date,omitempty"         doc:"TMDB release date (YYYY-MM-DD)"`
	Path                string           `json:"path,omitempty"                 doc:"Absolute path on disk"`
	Availability        string           `json:"availability,omitempty"         doc:"Where the movie stands: available (on the media server), downloaded, downloading, wanted, upcoming, missing or unmonitored"`
	DownloadProgress    float64          `json:"download_progress,omitempty"    doc:"0..1 while availability is downloading"`
	TagIDs              []string         `json:"tag_ids"                        doc:"Assigned tag UUIDs"`
	WatchStatus         *watchStatusBody `json:"watch_status,omitempty"     doc:"Watch history status"`
	AddedAt             time.Time        `json:"added_at"                       doc:"When the movie was added"`
	UpdatedAt           time.Time        `json:"updated_at"                     doc:"When the record was last changed"`
	MetadataRefreshedAt *time.Time       `json:"metadata_refreshed_at,omitempty" doc:"When metadata was last refreshed"`
	HeldSince           *time.Time       `json:"held_since,omitempty"           doc:"Set while the movie is held: its last file was removed through a removal request, and nothing automatic (RSS sync, search on add, bulk search) fetches it again. Ends when a person searches or grabs it, a file for it is imported, its removed file is restored or grabbed again, or DELETE /api/v1/movies/{id}/hold"`
}

type watchStatusBody struct {
	Watched       bool    `json:"watched"                    doc:"At least one watch event exists"`
	PlayCount     int64   `json:"play_count"                 doc:"Total times watched"`
	LastWatchedAt *string `json:"last_watched_at,omitempty"  doc:"Most recent watch (ISO 8601)"`
}

type searchResultBody struct {
	TMDBID        int     `json:"tmdb_id"        doc:"TMDB movie ID"`
	Title         string  `json:"title"          doc:"Movie title"`
	OriginalTitle string  `json:"original_title" doc:"Original-language title"`
	Overview      string  `json:"overview"       doc:"Plot summary"`
	ReleaseDate   string  `json:"release_date"   doc:"Release date (YYYY-MM-DD)"`
	Year          int     `json:"year"           doc:"Release year"`
	PosterPath    string  `json:"poster_path"    doc:"TMDB poster path"`
	BackdropPath  string  `json:"backdrop_path"  doc:"TMDB backdrop path"`
	Popularity    float64 `json:"popularity"     doc:"TMDB popularity score"`
}

// Single-movie output.
type movieOutput struct {
	Body *movieBody
}

// Movie list output.
type movieListOutput struct {
	Body *movieListBody
}

type movieListBody struct {
	Movies  []*movieBody `json:"movies"`
	Total   int64        `json:"total"`
	Page    int          `json:"page"`
	PerPage int          `json:"per_page"`
}

// Lookup output — returns a list of search results.
type movieLookupOutput struct {
	Body []*searchResultBody
}

// Suggestions output — parsed filename + ranked TMDB candidates.
type movieSuggestionsOutput struct {
	Body *movieSuggestionsBody
}

type movieSuggestionsBody struct {
	ParsedTitle string              `json:"parsed_title" doc:"Title extracted from the filename"`
	ParsedYear  int                 `json:"parsed_year"  doc:"Year extracted from the filename; 0 if not found"`
	Results     []*searchResultBody `json:"results"      doc:"TMDB search results, ranked by relevance"`
}

// 204 No Content.
type movieDeleteOutput struct{}

// 202 Accepted — used for async operations.
type movieRefreshOutput struct {
	Body *movieRefreshBody
}

type movieRefreshBody struct {
	Message string `json:"message"`
}

// Input wrappers

type listMoviesInput struct {
	LibraryID string `query:"library_id"`
	Page      int    `query:"page"     default:"1"`
	PerPage   int    `query:"per_page" default:"50"`
}

type addMovieInput struct {
	Body struct {
		TMDBID              int      `json:"tmdb_id"                        doc:"TMDB movie ID to add"`
		LibraryID           string   `json:"library_id"                     doc:"Library UUID to place the movie in"`
		QualityProfileID    string   `json:"quality_profile_id"             doc:"Quality profile UUID"`
		Monitored           *bool    `json:"monitored,omitempty"            doc:"Whether to monitor the movie for downloads (default: true)"`
		MinimumAvailability string   `json:"minimum_availability,omitempty" doc:"Minimum availability before grabbing: tba, announced, in_cinemas, released (default: released)"`
		PreferredEdition    string   `json:"preferred_edition,omitempty"    doc:"Preferred edition (e.g. Director's Cut, Extended); empty = no preference"`
		TagIDs              []string `json:"tag_ids,omitempty"              doc:"Tag UUIDs to assign"`
	}
}

type lookupMovieInput struct {
	Body struct {
		Query  string `json:"query,omitempty"   doc:"Search string (used when tmdb_id is 0)"`
		TMDBID int    `json:"tmdb_id,omitempty" doc:"Fetch a specific movie by TMDB ID"`
		Year   int    `json:"year,omitempty"    doc:"Optional year filter for query search"`
	}
}

type getMovieInput struct {
	ID string `path:"id"`
}

type updateMovieInput struct {
	ID   string `path:"id"`
	Body struct {
		Title               string   `json:"title"                          doc:"Updated title"`
		Monitored           bool     `json:"monitored"                      doc:"Whether to monitor the movie for downloads"`
		LibraryID           string   `json:"library_id"                     doc:"Library UUID"`
		QualityProfileID    string   `json:"quality_profile_id"             doc:"Quality profile UUID"`
		MinimumAvailability string   `json:"minimum_availability,omitempty" doc:"Minimum availability before grabbing: tba, announced, in_cinemas, released"`
		PreferredEdition    *string  `json:"preferred_edition,omitempty"    doc:"Preferred edition (e.g. Director's Cut, Extended); null = don't change, empty string = clear"`
		TagIDs              []string `json:"tag_ids,omitempty"              doc:"Tag UUIDs to assign"`
	}
}

type deleteMovieInput struct {
	ID string `path:"id"`
}

type refreshMovieInput struct {
	ID string `path:"id"`
}

type matchMovieInput struct {
	ID   string `path:"id"`
	Body struct {
		TMDBID int `json:"tmdb_id" doc:"TMDB movie ID to associate with this record"`
	}
}

// Helpers

func movieToBody(m movie.Movie) *movieBody {
	return &movieBody{
		ID:                  m.ID,
		TMDBID:              m.TMDBID,
		IMDBID:              m.IMDBID,
		Title:               m.Title,
		OriginalTitle:       m.OriginalTitle,
		Year:                m.Year,
		Overview:            m.Overview,
		RuntimeMinutes:      m.RuntimeMinutes,
		Genres:              m.Genres,
		PosterURL:           m.PosterURL,
		FanartURL:           m.FanartURL,
		Status:              m.Status,
		Monitored:           m.Monitored,
		LibraryID:           m.LibraryID,
		QualityProfileID:    m.QualityProfileID,
		MinimumAvailability: m.MinimumAvailability,
		PreferredEdition:    m.PreferredEdition,
		ReleaseDate:         m.ReleaseDate,
		Path:                m.Path,
		AddedAt:             m.AddedAt,
		UpdatedAt:           m.UpdatedAt,
		MetadataRefreshedAt: m.MetadataRefreshedAt,
		HeldSince:           m.HeldSince,
	}
}

func searchResultToBody(r tmdb.SearchResult) *searchResultBody {
	return &searchResultBody{
		TMDBID:        r.ID,
		Title:         r.Title,
		OriginalTitle: r.OriginalTitle,
		Overview:      r.Overview,
		ReleaseDate:   r.ReleaseDate,
		Year:          r.Year,
		PosterPath:    r.PosterPath,
		BackdropPath:  r.BackdropPath,
		Popularity:    r.Popularity,
	}
}

// Route registration

// RegisterMovieRoutes registers all /api/v1/movies endpoints.
// movieAvailability says where movies stand: on the media server,
// downloading, on disk and so on.
type movieAvailability interface {
	For(ctx context.Context, movies []movie.Movie) map[string]availability.Info
}

// setAvailability fills in the availability fields of bodies, which are
// the bodies of movies in the same order. A nil source leaves them empty.
func setAvailability(ctx context.Context, src movieAvailability, movies []movie.Movie, bodies []*movieBody) {
	if src == nil || len(movies) == 0 {
		return
	}
	info := src.For(ctx, movies)
	if info == nil {
		return
	}
	for i, m := range movies {
		bodies[i].Availability = string(info[m.ID].State)
		bodies[i].DownloadProgress = info[m.ID].Progress
	}
}

func RegisterMovieRoutes(api huma.API, svc *movie.Service, tagSvc *tag.Service, avail movieAvailability, watchSvc ...*watchsync.Service) {
	var wSvc *watchsync.Service
	if len(watchSvc) > 0 {
		wSvc = watchSvc[0]
	}
	// GET /api/v1/movies
	huma.Register(api, huma.Operation{
		OperationID: "list-movies",
		Method:      http.MethodGet,
		Path:        "/api/v1/movies",
		Summary:     "List movies",
		Tags:        []string{"Movies"},
	}, func(ctx context.Context, input *listMoviesInput) (*movieListOutput, error) {
		result, err := svc.List(ctx, movie.ListRequest{
			LibraryID: input.LibraryID,
			Page:      input.Page,
			PerPage:   input.PerPage,
		})
		if err != nil {
			return nil, huma.NewError(http.StatusInternalServerError, "failed to list movies", err)
		}

		var tagsByMovie map[string][]string
		if tagSvc != nil && len(result.Movies) > 0 {
			ids := make([]string, len(result.Movies))
			for i, m := range result.Movies {
				ids[i] = m.ID
			}
			tagsByMovie, _ = tagSvc.MovieTagIDsForMovies(ctx, ids)
		}

		bodies := make([]*movieBody, len(result.Movies))
		for i, m := range result.Movies {
			b := movieToBody(m)
			setAvailability(ctx, avail, []movie.Movie{m}, []*movieBody{b})
			if ids := tagsByMovie[m.ID]; ids != nil {
				b.TagIDs = ids
			} else {
				b.TagIDs = []string{}
			}
			bodies[i] = b
		}

		setAvailability(ctx, avail, result.Movies, bodies)

		return &movieListOutput{Body: &movieListBody{
			Movies:  bodies,
			Total:   result.Total,
			Page:    result.Page,
			PerPage: result.PerPage,
		}}, nil
	})

	// POST /api/v1/movies
	huma.Register(api, huma.Operation{
		OperationID:   "add-movie",
		Method:        http.MethodPost,
		Path:          "/api/v1/movies",
		Summary:       "Add a movie to the library",
		Tags:          []string{"Movies"},
		DefaultStatus: http.StatusCreated,
	}, func(ctx context.Context, input *addMovieInput) (*movieOutput, error) {
		monitored := true
		if input.Body.Monitored != nil {
			monitored = *input.Body.Monitored
		}
		m, err := svc.Add(ctx, movie.AddRequest{
			TMDBID:              input.Body.TMDBID,
			LibraryID:           input.Body.LibraryID,
			QualityProfileID:    input.Body.QualityProfileID,
			Monitored:           monitored,
			MinimumAvailability: input.Body.MinimumAvailability,
			PreferredEdition:    input.Body.PreferredEdition,
		})
		if err != nil {
			if errors.Is(err, movie.ErrAlreadyExists) {
				return nil, huma.Error409Conflict("movie is already in the library")
			}
			return nil, huma.NewError(http.StatusInternalServerError, "failed to add movie", err)
		}
		b := movieToBody(m)
		setAvailability(ctx, avail, []movie.Movie{m}, []*movieBody{b})
		if tagSvc != nil && len(input.Body.TagIDs) > 0 {
			_ = tagSvc.SetMovieTags(ctx, m.ID, input.Body.TagIDs)
			b.TagIDs = input.Body.TagIDs
		}
		if b.TagIDs == nil {
			b.TagIDs = []string{}
		}
		return &movieOutput{Body: b}, nil
	})

	// POST /api/v1/movies/lookup
	huma.Register(api, huma.Operation{
		OperationID: "lookup-movie",
		Method:      http.MethodPost,
		Path:        "/api/v1/movies/lookup",
		Summary:     "Search TMDB without adding to the library",
		Tags:        []string{"Movies"},
	}, func(ctx context.Context, input *lookupMovieInput) (*movieLookupOutput, error) {
		results, err := svc.Lookup(ctx, movie.LookupRequest{
			Query:  input.Body.Query,
			TMDBID: input.Body.TMDBID,
			Year:   input.Body.Year,
		})
		if err != nil {
			if errors.Is(err, movie.ErrTMDBNotConfigured) {
				return nil, huma.NewError(http.StatusServiceUnavailable, "TMDB API key not configured")
			}
			return nil, huma.NewError(http.StatusInternalServerError, "failed to search TMDB", err)
		}

		bodies := make([]*searchResultBody, len(results))
		for i, r := range results {
			bodies[i] = searchResultToBody(r)
		}
		return &movieLookupOutput{Body: bodies}, nil
	})

	// GET /api/v1/movies/{id}
	huma.Register(api, huma.Operation{
		OperationID: "get-movie",
		Method:      http.MethodGet,
		Path:        "/api/v1/movies/{id}",
		Summary:     "Get a movie by ID",
		Tags:        []string{"Movies"},
	}, func(ctx context.Context, input *getMovieInput) (*movieOutput, error) {
		m, err := svc.Get(ctx, input.ID)
		if err != nil {
			if errors.Is(err, movie.ErrNotFound) {
				return nil, huma.Error404NotFound("movie not found")
			}
			return nil, huma.NewError(http.StatusInternalServerError, "failed to get movie", err)
		}
		b := movieToBody(m)
		setAvailability(ctx, avail, []movie.Movie{m}, []*movieBody{b})
		if tagSvc != nil {
			b.TagIDs, _ = tagSvc.MovieTagIDs(ctx, m.ID)
		}
		if wSvc != nil {
			if ws, err := wSvc.WatchStatusForMovie(ctx, m.ID); err == nil {
				b.WatchStatus = &watchStatusBody{
					Watched:       ws.Watched,
					PlayCount:     ws.PlayCount,
					LastWatchedAt: ws.LastWatchedAt,
				}
			}
		}
		return &movieOutput{Body: b}, nil
	})

	// PUT /api/v1/movies/{id}
	huma.Register(api, huma.Operation{
		OperationID: "update-movie",
		Method:      http.MethodPut,
		Path:        "/api/v1/movies/{id}",
		Summary:     "Update a movie",
		Tags:        []string{"Movies"},
	}, func(ctx context.Context, input *updateMovieInput) (*movieOutput, error) {
		m, err := svc.Update(ctx, input.ID, movie.UpdateRequest{
			Title:               input.Body.Title,
			Monitored:           input.Body.Monitored,
			LibraryID:           input.Body.LibraryID,
			QualityProfileID:    input.Body.QualityProfileID,
			MinimumAvailability: input.Body.MinimumAvailability,
			PreferredEdition:    input.Body.PreferredEdition,
		})
		if err != nil {
			if errors.Is(err, movie.ErrNotFound) {
				return nil, huma.Error404NotFound("movie not found")
			}
			return nil, huma.NewError(http.StatusInternalServerError, "failed to update movie", err)
		}
		b := movieToBody(m)
		setAvailability(ctx, avail, []movie.Movie{m}, []*movieBody{b})
		if tagSvc != nil {
			if input.Body.TagIDs != nil {
				_ = tagSvc.SetMovieTags(ctx, m.ID, input.Body.TagIDs)
				b.TagIDs = input.Body.TagIDs
			} else {
				b.TagIDs, _ = tagSvc.MovieTagIDs(ctx, m.ID)
			}
		}
		return &movieOutput{Body: b}, nil
	})

	// DELETE /api/v1/movies/{id}
	huma.Register(api, huma.Operation{
		OperationID:   "delete-movie",
		Method:        http.MethodDelete,
		Path:          "/api/v1/movies/{id}",
		Summary:       "Delete a movie",
		Tags:          []string{"Movies"},
		DefaultStatus: http.StatusNoContent,
	}, func(ctx context.Context, input *deleteMovieInput) (*movieDeleteOutput, error) {
		if err := svc.Delete(ctx, input.ID); err != nil {
			if errors.Is(err, movie.ErrNotFound) {
				return nil, huma.Error404NotFound("movie not found")
			}
			return nil, huma.NewError(http.StatusInternalServerError, "failed to delete movie", err)
		}
		return &movieDeleteOutput{}, nil
	})

	// DELETE /api/v1/movies/{id}/hold
	huma.Register(api, huma.Operation{
		OperationID: "end-movie-hold",
		Method:      http.MethodDelete,
		Path:        "/api/v1/movies/{id}/hold",
		Summary:     "Let Prism fetch a held movie again",
		Description: "Ends the hold set when the movie's last file was removed through a removal request, so RSS sync and other automatic searches fetch it again. Returns the movie. A movie that is not held is returned as it is.",
		Tags:        []string{"Movies"},
	}, func(ctx context.Context, input *deleteMovieInput) (*movieOutput, error) {
		m, err := svc.EndHold(ctx, input.ID)
		if err != nil {
			if errors.Is(err, movie.ErrNotFound) {
				return nil, huma.Error404NotFound("movie not found")
			}
			return nil, huma.NewError(http.StatusInternalServerError, "failed to end the hold", err)
		}
		return &movieOutput{Body: movieToBody(m)}, nil
	})

	// POST /api/v1/movies/{id}/refresh
	huma.Register(api, huma.Operation{
		OperationID:   "refresh-movie-metadata",
		Method:        http.MethodPost,
		Path:          "/api/v1/movies/{id}/refresh",
		Summary:       "Refresh movie metadata from TMDB",
		Tags:          []string{"Movies"},
		DefaultStatus: http.StatusAccepted,
	}, func(ctx context.Context, input *refreshMovieInput) (*movieRefreshOutput, error) {
		if _, err := svc.RefreshMetadata(ctx, input.ID); err != nil {
			if errors.Is(err, movie.ErrNotFound) {
				return nil, huma.Error404NotFound("movie not found")
			}
			if errors.Is(err, movie.ErrTMDBNotConfigured) {
				return nil, huma.NewError(http.StatusServiceUnavailable, "TMDB API key not configured")
			}
			return nil, huma.NewError(http.StatusInternalServerError, "failed to refresh metadata", err)
		}
		return &movieRefreshOutput{Body: &movieRefreshBody{Message: "metadata refresh queued"}}, nil
	})

	// GET /api/v1/movies/{id}/suggestions
	huma.Register(api, huma.Operation{
		OperationID: "suggest-movie-matches",
		Method:      http.MethodGet,
		Path:        "/api/v1/movies/{id}/suggestions",
		Summary:     "Auto-suggest TMDB matches for an unmatched movie",
		Description: "Parses the stored filename, searches TMDB, and returns ranked candidates.",
		Tags:        []string{"Movies"},
	}, func(ctx context.Context, input *getMovieInput) (*movieSuggestionsOutput, error) {
		results, parsed, err := svc.SuggestMatches(ctx, input.ID)
		if err != nil {
			if errors.Is(err, movie.ErrNotFound) {
				return nil, huma.Error404NotFound("movie not found")
			}
			if errors.Is(err, movie.ErrTMDBNotConfigured) {
				return nil, huma.NewError(http.StatusServiceUnavailable, "TMDB API key not configured")
			}
			return nil, huma.NewError(http.StatusInternalServerError, "failed to suggest matches", err)
		}
		bodies := make([]*searchResultBody, len(results))
		for i, r := range results {
			bodies[i] = searchResultToBody(r)
		}
		return &movieSuggestionsOutput{Body: &movieSuggestionsBody{
			ParsedTitle: parsed.Title,
			ParsedYear:  parsed.Year,
			Results:     bodies,
		}}, nil
	})

	// POST /api/v1/movies/{id}/match
	huma.Register(api, huma.Operation{
		OperationID: "match-movie-tmdb",
		Method:      http.MethodPost,
		Path:        "/api/v1/movies/{id}/match",
		Summary:     "Associate an unmatched movie with a TMDB entry",
		Description: "Sets the movie's TMDB ID and immediately fetches full metadata from TMDB.",
		Tags:        []string{"Movies"},
	}, func(ctx context.Context, input *matchMovieInput) (*movieOutput, error) {
		m, err := svc.MatchToTMDB(ctx, input.ID, input.Body.TMDBID)
		if err != nil {
			if errors.Is(err, movie.ErrNotFound) {
				return nil, huma.Error404NotFound("movie not found")
			}
			if errors.Is(err, movie.ErrAlreadyExists) {
				return nil, huma.Error409Conflict("another movie already has that TMDB ID")
			}
			if errors.Is(err, movie.ErrTMDBNotConfigured) {
				return nil, huma.NewError(http.StatusServiceUnavailable, "TMDB API key not configured")
			}
			return nil, huma.NewError(http.StatusInternalServerError, "failed to match movie", err)
		}
		b := movieToBody(m)
		setAvailability(ctx, avail, []movie.Movie{m}, []*movieBody{b})
		return &movieOutput{Body: b}, nil
	})

	// GET /api/v1/editions — list canonical edition names for UI dropdowns.
	type editionsOutput struct {
		Body []string
	}
	huma.Register(api, huma.Operation{
		OperationID: "list-editions",
		Method:      http.MethodGet,
		Path:        "/api/v1/editions",
		Summary:     "List canonical edition names",
		Tags:        []string{"Movies"},
	}, func(_ context.Context, _ *struct{}) (*editionsOutput, error) {
		return &editionsOutput{Body: edition.Canonical()}, nil
	})
}

// RegisterMovieFileRoutes registers file management endpoints for a movie.
// mediaSvc may be nil when ffprobe is not configured; in that case scanning
// endpoints return 503 and the mediainfo field is omitted from file responses.
func RegisterMovieFileRoutes(api huma.API, svc *movie.Service, mmSvc *mediamanagement.Service, mediaSvc *mediainfo.Service) {
	// GET /api/v1/movies/{id}/files
	huma.Register(api, huma.Operation{
		OperationID: "list-movie-files",
		Method:      http.MethodGet,
		Path:        "/api/v1/movies/{id}/files",
		Summary:     "List files associated with a movie",
		Tags:        []string{"Movies"},
	}, func(ctx context.Context, input *getMovieInput) (*movieFilesListOutput, error) {
		if _, err := svc.Get(ctx, input.ID); err != nil {
			if errors.Is(err, movie.ErrNotFound) {
				return nil, huma.Error404NotFound("movie not found")
			}
			return nil, huma.NewError(http.StatusInternalServerError, "failed to get movie", err)
		}
		files, err := svc.ListFiles(ctx, input.ID)
		if err != nil {
			return nil, huma.NewError(http.StatusInternalServerError, "failed to list files", err)
		}
		bodies := make([]*movieFileBody, len(files))
		for i, f := range files {
			body := &movieFileBody{
				ID:         f.ID,
				MovieID:    f.MovieID,
				Path:       f.Path,
				SizeBytes:  f.SizeBytes,
				Quality:    f.Quality,
				Edition:    f.Edition,
				ImportedAt: f.ImportedAt,
			}
			if f.MediainfoJSON != "" {
				body.MediainfoJSON = json.RawMessage(f.MediainfoJSON)
			}
			// The record alone doesn't mean the file is there.
			if _, statErr := os.Stat(f.Path); os.IsNotExist(statErr) {
				body.Missing = true
			}
			bodies[i] = body
		}
		return &movieFilesListOutput{Body: bodies}, nil
	})

	// POST /api/v1/movies/{id}/files/{fileId}/scan — trigger on-demand re-scan
	type fileScanInput struct {
		ID     string `path:"id"`
		FileID string `path:"fileId"`
	}
	huma.Register(api, huma.Operation{
		OperationID:   "scan-movie-file",
		Method:        http.MethodPost,
		Path:          "/api/v1/movies/{id}/files/{fileId}/scan",
		Summary:       "Trigger a mediainfo re-scan for a specific file",
		Tags:          []string{"Movies"},
		DefaultStatus: http.StatusAccepted,
	}, func(ctx context.Context, input *fileScanInput) (*struct{}, error) {
		if mediaSvc == nil || !mediaSvc.Available() {
			return nil, huma.NewError(http.StatusServiceUnavailable, "mediainfo scanning not available — install ffprobe")
		}
		f, err := svc.GetFile(ctx, input.FileID)
		if err != nil {
			if errors.Is(err, movie.ErrFileNotFound) {
				return nil, huma.Error404NotFound("file not found")
			}
			return nil, huma.NewError(http.StatusInternalServerError, "failed to get file", err)
		}
		go func() {
			if scanErr := mediaSvc.ScanFile(beaconlog.Detach(ctx), f.ID, f.Path); scanErr != nil {
				// Non-fatal; caller can retry.
				_ = scanErr
			}
		}()
		return nil, nil
	})

	// DELETE /api/v1/movies/{id}/files/{fileId}
	huma.Register(api, huma.Operation{
		OperationID:   "delete-movie-file",
		Method:        http.MethodDelete,
		Path:          "/api/v1/movies/{id}/files/{fileId}",
		Summary:       "Delete a movie file record, optionally removing it from disk",
		Tags:          []string{"Movies"},
		DefaultStatus: http.StatusNoContent,
	}, func(ctx context.Context, input *movieFileDeleteInput) (*struct{}, error) {
		if err := svc.DeleteFile(ctx, input.FileID, input.DeleteFromDisk); err != nil {
			if errors.Is(err, movie.ErrFileNotFound) {
				return nil, huma.Error404NotFound("movie file not found")
			}
			return nil, huma.NewError(http.StatusInternalServerError, "failed to delete movie file", err)
		}
		return nil, nil
	})

	// POST /api/v1/movies/{id}/rename
	huma.Register(api, huma.Operation{
		OperationID: "rename-movie-files",
		Method:      http.MethodPost,
		Path:        "/api/v1/movies/{id}/rename",
		Summary:     "Rename movie files, the movie's folder, or both to the configured formats",
		Description: "With scope=folder or both, a movie's folder directly in the library is renamed as a whole when it holds no other movie, and a file lying loose in the library folder is moved into the movie's folder. A file in a folder shared with another movie keeps its folder. Nothing is overwritten.",
		Tags:        []string{"Movies"},
	}, func(ctx context.Context, input *renameMovieInput) (*renameMovieOutput, error) {
		mm, err := mmSvc.Get(ctx)
		if err != nil {
			return nil, huma.NewError(http.StatusInternalServerError, "failed to load media management settings", err)
		}

		settings := movie.RenameSettings{
			Format:           mm.StandardMovieFormat,
			ColonReplacement: renamer.ColonReplacement(mm.ColonReplacement),
			FolderFormat:     mm.MovieFolderFormat,
			Scope:            movie.RenameScope(input.Scope),
		}

		// A rename that stopped part-way still answers 422; what it did
		// is in the server log.
		res, err := svc.Rename(ctx, input.ID, settings, input.DryRun)
		if err != nil {
			if errors.Is(err, movie.ErrNotFound) {
				return nil, huma.Error404NotFound("movie not found")
			}
			return nil, huma.NewError(http.StatusUnprocessableEntity, "rename failed", err)
		}

		out := &renameMovieOutput{}
		out.Body.DryRun = input.DryRun
		out.Body.Scope = string(settings.Scope)
		out.Body.Renamed = make([]renamePreviewItemBody, len(res.Items))
		for i, item := range res.Items {
			out.Body.Renamed[i] = renamePreviewItemBody{
				FileID:  item.FileID,
				OldPath: item.OldPath,
				NewPath: item.NewPath,
			}
		}
		out.Body.Folders = make([]renameFolderBody, len(res.Folders))
		for i, f := range res.Folders {
			out.Body.Folders[i] = renameFolderBody{OldPath: f.OldPath, NewPath: f.NewPath}
		}
		return out, nil
	})
}

type cleanupMovieInput struct {
	ID   string `path:"id"`
	Body struct {
		Paths []string `json:"paths" minItems:"1" maxItems:"5000" doc:"Absolute paths of the files to remove, all inside the movie's own folder"`
	}
}

type cleanupFailureBody struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type cleanupMovieOutput struct {
	Body struct {
		Removed []string             `json:"removed" doc:"Files moved to the recycle bin"`
		Failed  []cleanupFailureBody `json:"failed" doc:"Files that passed every check and still could not be moved"`
	}
}

// RegisterMovieCleanupRoutes registers the clean-up of a movie's folder.
func RegisterMovieCleanupRoutes(api huma.API, svc *movie.Service, bin movie.Recycler) {
	huma.Register(api, huma.Operation{
		OperationID: "cleanup-movie-folder",
		Method:      http.MethodPost,
		Path:        "/api/v1/movies/{id}/cleanup",
		Summary:     "Move named clutter in a movie's own folder to the recycle bin",
		Description: "For release notes, sample clips, packed archives and screenshots left beside a movie. The caller names the files. Every one is checked first, and one that fails refuses the whole request before anything is moved: it must be a regular file inside a folder directly in the library that holds no other movie's file, not a file of any movie, not a subtitle, and a video only when its name or folder says it is a sample. Files go to the recycle bin; without one the request is refused. Folders left empty inside the movie's folder are removed.",
		Tags:        []string{"Movies"},
	}, func(ctx context.Context, input *cleanupMovieInput) (*cleanupMovieOutput, error) {
		res, err := svc.Cleanup(ctx, input.ID, input.Body.Paths, bin)
		var refused *movie.CleanupRefusedError
		switch {
		case errors.Is(err, movie.ErrNotFound):
			return nil, huma.Error404NotFound("movie not found")
		case errors.Is(err, recyclebin.ErrNoBin):
			return nil, huma.Error422UnprocessableEntity("no recycle bin folder is set. Set one in Settings > Media Management first: Prism moves removed files there and never deletes them outright")
		case errors.As(err, &refused):
			return nil, huma.Error422UnprocessableEntity("nothing was removed: " + refused.Error())
		case err != nil:
			return nil, huma.NewError(http.StatusInternalServerError, "clean-up failed", err)
		}
		out := &cleanupMovieOutput{}
		out.Body.Removed = append([]string{}, res.Removed...)
		out.Body.Failed = make([]cleanupFailureBody, len(res.Failed))
		for i, f := range res.Failed {
			out.Body.Failed[i] = cleanupFailureBody{Path: f.Path, Reason: f.Reason}
		}
		return out, nil
	})
}
