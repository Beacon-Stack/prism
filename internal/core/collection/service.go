// Package collection manages director/actor filmography collections.
package collection

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"time"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"
	"github.com/google/uuid"

	"github.com/beacon-stack/prism/internal/applog"
	"github.com/beacon-stack/prism/internal/core/dbutil"
	"github.com/beacon-stack/prism/internal/core/movie"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/internal/metadata/tmdb"
)

// MetadataProvider is the subset of the TMDB client needed by this package.
type MetadataProvider interface {
	GetPerson(ctx context.Context, personID int) (*tmdb.Person, error)
	GetPersonFilmography(ctx context.Context, personID int, personType string) ([]tmdb.FilmographyItem, error)
	SearchPeople(ctx context.Context, query string) ([]tmdb.PersonSearchResult, error)
	SearchFranchises(ctx context.Context, query string) ([]tmdb.FranchiseSearchResult, error)
	GetFranchise(ctx context.Context, collectionID int) (*tmdb.FranchiseDetail, error)
}

// EntitySearchResult is a unified result from searching both people and franchises.
type EntitySearchResult struct {
	ID         int // TMDB ID
	Name       string
	ImagePath  string // profile_path for persons, poster_path for franchises
	Subtitle   string // known_for_department for persons, "Movie franchise" for franchises
	ResultType string // "person" | "franchise"
}

// Sentinel errors.
var (
	ErrNotFound      = errors.New("collection not found")
	ErrAlreadyExists = errors.New("collection already exists for this person")
)

// Item is one film in a person's filmography.
type Item struct {
	TMDBID     int
	Title      string
	Year       int
	PosterPath string
	InLibrary  bool
	HasFile    bool   // set when InLibrary=true and a movie file exists on disk
	MovieID    string // set when InLibrary=true
	Monitored  bool   // set when InLibrary=true
}

// Collection is the full view of a collection record.
type Collection struct {
	ID         string
	Name       string
	PersonID   int
	PersonType string
	CreatedAt  time.Time
	Items      []Item // nil on List; populated on Get
	Total      int
	InLibrary  int
	Missing    int
}

// AddMissingRequest carries settings for adding all missing films at once.
type AddMissingRequest struct {
	LibraryID           string
	QualityProfileID    string
	MinimumAvailability string
}

// AddSelectedRequest carries settings for adding a specific set of films.
type AddSelectedRequest struct {
	TMDBIDs             []int
	LibraryID           string
	QualityProfileID    string
	MinimumAvailability string
}

// AddMissingResult summarises what happened.
type AddMissingResult struct {
	Added             int
	SkippedDuplicates int
}

// Service manages collection records.
type Service struct {
	q        dbgen.Querier
	provider MetadataProvider // nil when TMDB not configured
	movieSvc *movie.Service
	logger   *slog.Logger
}

// NewService creates a new Service. provider may be nil when TMDB is not configured;
// Create and SearchPeople will return an error in that case.
func NewService(q dbgen.Querier, provider MetadataProvider, movieSvc *movie.Service, logger *slog.Logger) *Service {
	return &Service{q: q, provider: provider, movieSvc: movieSvc, logger: logger}
}

// SearchPeople searches TMDB for people by name.
func (s *Service) SearchPeople(ctx context.Context, query string) ([]tmdb.PersonSearchResult, error) {
	if s.provider == nil {
		return nil, errors.New("TMDB not configured")
	}
	return s.provider.SearchPeople(ctx, query)
}

// SearchAll searches TMDB for both people and movie franchises, returning a
// unified list (people first, then franchises).
func (s *Service) SearchAll(ctx context.Context, query string) ([]EntitySearchResult, error) {
	if s.provider == nil {
		return nil, errors.New("TMDB not configured")
	}

	// Run both searches. Failures are non-fatal so partial results are still useful.
	people, peopleErr := s.provider.SearchPeople(ctx, query)
	franchises, franchiseErr := s.provider.SearchFranchises(ctx, query)

	if peopleErr != nil {
		s.logger.WarnContext(ctx, "collection search: people search failed", "error", peopleErr)
	}
	if franchiseErr != nil {
		s.logger.WarnContext(ctx, "collection search: franchise search failed", "error", franchiseErr)
	}
	if peopleErr != nil && franchiseErr != nil {
		return nil, fmt.Errorf("search failed: %w", peopleErr)
	}

	const maxPerType = 5

	results := make([]EntitySearchResult, 0, maxPerType*2)
	// Franchises first — users searching here are usually looking for a franchise.
	for i, f := range franchises {
		if i >= maxPerType {
			break
		}
		results = append(results, EntitySearchResult{
			ID:         f.ID,
			Name:       f.Name,
			ImagePath:  f.PosterPath,
			Subtitle:   "Movie franchise",
			ResultType: "franchise",
		})
	}
	for i, p := range people {
		if i >= maxPerType {
			break
		}
		results = append(results, EntitySearchResult{
			ID:         p.ID,
			Name:       p.Name,
			ImagePath:  p.ProfilePath,
			Subtitle:   p.KnownForDepartment,
			ResultType: "person",
		})
	}
	return results, nil
}

// Create fetches the person's name from TMDB and inserts a collection record.
// Returns ErrAlreadyExists if a collection for that person+type already exists.
// After inserting, a background goroutine scans the current library for matches
// and stores the initial counts.
func (s *Service) Create(ctx context.Context, personID int, personType string) (*Collection, error) {
	if s.provider == nil {
		return nil, errors.New("TMDB not configured")
	}

	// Duplicate check before hitting TMDB.
	if _, err := s.q.GetCollectionByPerson(ctx, dbgen.GetCollectionByPersonParams{
		PersonID:   int64(personID),
		PersonType: personType,
	}); err == nil {
		return nil, ErrAlreadyExists
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("checking for existing collection: %w", err)
	}

	var entityName string
	if personType == "franchise" {
		detail, err := s.provider.GetFranchise(ctx, personID)
		if err != nil {
			return nil, fmt.Errorf("fetching franchise from TMDB: %w", err)
		}
		entityName = detail.Name
	} else {
		person, err := s.provider.GetPerson(ctx, personID)
		if err != nil {
			return nil, fmt.Errorf("fetching person from TMDB: %w", err)
		}
		entityName = person.Name
	}

	row, err := s.q.CreateCollection(ctx, dbgen.CreateCollectionParams{
		ID:         uuid.New().String(),
		Name:       entityName,
		PersonID:   int64(personID),
		PersonType: personType,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		if dbutil.IsUniqueViolation(err) {
			return nil, ErrAlreadyExists
		}
		return nil, fmt.Errorf("creating collection: %w", err)
	}

	s.logger.InfoContext(ctx, "collection created", "collection", row.Name, "collection_id", row.ID, "kind", personType)

	// Kick off a background scan to populate in_library counts.
	go s.scanAndStoreCounts(beaconlog.Detach(ctx), row.ID, int(row.PersonID), row.PersonType)

	return rowToCollection(row), nil
}

// scanAndStoreCounts fetches the filmography and cross-references the library,
// then persists the totals on the collection row. Runs in a goroutine.
func (s *Service) scanAndStoreCounts(ctx context.Context, collID string, personID int, personType string) {
	if s.provider == nil {
		return
	}
	var items []tmdb.FilmographyItem
	if personType == "franchise" {
		detail, err := s.provider.GetFranchise(ctx, personID)
		if err != nil {
			s.logger.WarnContext(ctx, "collection background scan: franchise fetch failed",
				"collection_id", collID, "error", err)
			return
		}
		items = detail.Parts
	} else {
		var err error
		items, err = s.provider.GetPersonFilmography(ctx, personID, personType)
		if err != nil {
			s.logger.WarnContext(ctx, "collection background scan: filmography fetch failed",
				"collection_id", collID, "error", err)
			return
		}
	}
	total := int64(len(items))
	var inLibrary int64
	for _, item := range items {
		if _, lookupErr := s.q.GetMovieByTMDBID(ctx, int64(item.TMDBID)); lookupErr == nil {
			inLibrary++
		}
	}
	if err := s.q.UpdateCollectionCounts(ctx, dbgen.UpdateCollectionCountsParams{
		TotalItems:     total,
		InLibraryItems: inLibrary,
		ID:             collID,
	}); err != nil {
		s.logger.WarnContext(ctx, "collection background scan: count update failed",
			"collection_id", collID, "error", err)
	}
}

// List returns all collections without item lists. Counts are read from stored
// values populated by the background scan on Create (or refreshed by Get).
func (s *Service) List(ctx context.Context) ([]Collection, error) {
	rows, err := s.q.ListCollections(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing collections: %w", err)
	}
	result := make([]Collection, 0, len(rows))
	for _, r := range rows {
		result = append(result, *rowToCollection(r))
	}
	return result, nil
}

// Get returns a collection with its full item list fetched live from TMDB.
// As a side effect it refreshes the stored counts on the collection row.
func (s *Service) Get(ctx context.Context, id string) (*Collection, error) {
	row, err := s.q.GetCollection(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("getting collection: %w", err)
	}
	coll := rowToCollection(row)

	if s.provider == nil {
		return coll, nil
	}

	var items []tmdb.FilmographyItem
	if row.PersonType == "franchise" {
		detail, err := s.provider.GetFranchise(ctx, int(row.PersonID))
		if err != nil {
			return nil, fmt.Errorf("fetching franchise: %w", err)
		}
		items = detail.Parts
	} else {
		var err error
		items, err = s.provider.GetPersonFilmography(ctx, int(row.PersonID), row.PersonType)
		if err != nil {
			return nil, fmt.Errorf("fetching filmography: %w", err)
		}
	}

	collItems := make([]Item, 0, len(items))
	for _, item := range items {
		ci := Item{
			TMDBID:     item.TMDBID,
			Title:      item.Title,
			Year:       item.Year,
			PosterPath: item.PosterPath,
		}
		// Cross-reference with the movie library.
		m, lookupErr := s.q.GetMovieByTMDBID(ctx, int64(item.TMDBID))
		if lookupErr == nil {
			ci.InLibrary = true
			ci.MovieID = m.ID
			ci.Monitored = m.Monitored
			// Check whether a physical file exists for this movie.
			files, filesErr := s.q.ListMovieFiles(ctx, m.ID)
			if filesErr == nil {
				ci.HasFile = len(files) > 0
			}
		}
		collItems = append(collItems, ci)
	}

	// Sort: in-library first, then by year descending.
	sort.SliceStable(collItems, func(i, j int) bool {
		if collItems[i].InLibrary != collItems[j].InLibrary {
			return collItems[i].InLibrary
		}
		return collItems[i].Year > collItems[j].Year
	})

	coll.Items = collItems
	coll.Total = len(collItems)
	coll.InLibrary = 0
	coll.Missing = 0
	for _, ci := range collItems {
		if ci.InLibrary {
			coll.InLibrary++
		} else {
			coll.Missing++
		}
	}

	// Refresh stored counts so List() stays accurate.
	_ = s.q.UpdateCollectionCounts(ctx, dbgen.UpdateCollectionCountsParams{
		TotalItems:     int64(coll.Total),
		InLibraryItems: int64(coll.InLibrary),
		ID:             id,
	})

	return coll, nil
}

// Delete removes a collection record. Returns ErrNotFound if it does not exist.
func (s *Service) Delete(ctx context.Context, id string) error {
	coll, err := s.q.GetCollection(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("checking collection: %w", err)
	}
	if err := s.q.DeleteCollection(ctx, id); err != nil {
		return err
	}
	s.logger.InfoContext(ctx, "collection deleted", "collection", coll.Name, "collection_id", id)
	return nil
}

// AddMissing adds all films in the collection that are not yet in the library.
func (s *Service) AddMissing(ctx context.Context, id string, req AddMissingRequest) (AddMissingResult, error) {
	coll, err := s.Get(ctx, id)
	if err != nil {
		return AddMissingResult{}, err
	}

	ctx = applog.Bulk(applog.Trigger(ctx, "collection"))
	var result AddMissingResult
	for _, item := range coll.Items {
		if item.InLibrary {
			continue
		}
		_, addErr := s.movieSvc.Add(ctx, movie.AddRequest{
			TMDBID:              item.TMDBID,
			LibraryID:           req.LibraryID,
			QualityProfileID:    req.QualityProfileID,
			Monitored:           true,
			MinimumAvailability: req.MinimumAvailability,
		})
		if errors.Is(addErr, movie.ErrAlreadyExists) {
			result.SkippedDuplicates++
			continue
		}
		if addErr != nil {
			return result, fmt.Errorf("adding %q (tmdb_id=%d): %w", item.Title, item.TMDBID, addErr)
		}
		result.Added++
	}
	s.logger.InfoContext(ctx, "movies added from a collection", "collection_id", id, "added", result.Added, "already_here", result.SkippedDuplicates)
	return result, nil
}

// AddSelected adds a specific set of films (by TMDB ID) to the library.
func (s *Service) AddSelected(ctx context.Context, id string, req AddSelectedRequest) (AddMissingResult, error) {
	if _, err := s.q.GetCollection(ctx, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return AddMissingResult{}, ErrNotFound
		}
		return AddMissingResult{}, fmt.Errorf("checking collection: %w", err)
	}

	ctx = applog.Bulk(applog.Trigger(ctx, "collection"))
	var result AddMissingResult
	for _, tmdbID := range req.TMDBIDs {
		_, addErr := s.movieSvc.Add(ctx, movie.AddRequest{
			TMDBID:              tmdbID,
			LibraryID:           req.LibraryID,
			QualityProfileID:    req.QualityProfileID,
			Monitored:           true,
			MinimumAvailability: req.MinimumAvailability,
		})
		if errors.Is(addErr, movie.ErrAlreadyExists) {
			result.SkippedDuplicates++
			continue
		}
		if addErr != nil {
			return result, fmt.Errorf("adding tmdb_id=%d: %w", tmdbID, addErr)
		}
		result.Added++
	}
	s.logger.InfoContext(ctx, "movies added from a collection", "collection_id", id, "added", result.Added, "already_here", result.SkippedDuplicates)
	return result, nil
}

func rowToCollection(r dbgen.Collection) *Collection {
	total := int(r.TotalItems)
	inLibrary := int(r.InLibraryItems)
	missing := total - inLibrary
	if missing < 0 {
		missing = 0
	}
	createdAt, _ := time.Parse(time.RFC3339Nano, r.CreatedAt)
	if createdAt.IsZero() {
		createdAt, _ = time.Parse(time.RFC3339, r.CreatedAt)
	}
	return &Collection{
		ID:         r.ID,
		Name:       r.Name,
		PersonID:   int(r.PersonID),
		PersonType: r.PersonType,
		CreatedAt:  createdAt,
		Total:      total,
		InLibrary:  inLibrary,
		Missing:    missing,
	}
}
