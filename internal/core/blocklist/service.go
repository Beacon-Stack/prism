// Package blocklist manages the release blocklist used to skip known-bad releases.
package blocklist

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/beacon-stack/prism/internal/applog"
	"github.com/beacon-stack/prism/internal/core/dbutil"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
)

// ErrAlreadyBlocklisted is returned when adding a GUID that is already on the blocklist.
var ErrAlreadyBlocklisted = errors.New("release already blocklisted")

// Entry is the domain representation of a blocklist record.
type Entry struct {
	ID           string
	MovieID      string
	MovieTitle   string
	ReleaseGUID  string
	ReleaseTitle string
	IndexerID    string
	Protocol     string
	Size         int64
	AddedAt      time.Time
	Notes        string
}

// Service manages the release blocklist.
type Service struct {
	q      dbgen.Querier
	logger *slog.Logger
}

// SetLogger gives the service a logger. Without one it logs nothing.
func (s *Service) SetLogger(logger *slog.Logger) { s.logger = logger }

// NewService creates a new Service.
func NewService(q dbgen.Querier) *Service {
	return &Service{q: q, logger: applog.Discard()}
}

// Add inserts a new blocklist entry. Returns ErrAlreadyBlocklisted if the GUID
// is already present (the unique index on release_guid enforces this).
func (s *Service) Add(ctx context.Context, movieID, releaseGUID, releaseTitle, indexerID, protocol string, size int64, notes string) error {
	_, err := s.q.CreateBlocklistEntry(ctx, dbgen.CreateBlocklistEntryParams{
		ID:           uuid.New().String(),
		MovieID:      movieID,
		ReleaseGuid:  releaseGUID,
		ReleaseTitle: releaseTitle,
		IndexerID:    dbutil.NullStringFromString(indexerID),
		Protocol:     protocol,
		Size:         size,
		AddedAt:      time.Now().UTC().Format(time.RFC3339Nano),
		Notes:        notes,
	})
	if err != nil {
		if dbutil.IsUniqueViolation(err) {
			return ErrAlreadyBlocklisted
		}
		return fmt.Errorf("inserting blocklist entry: %w", err)
	}
	s.logger.InfoContext(ctx, "release blocklisted", "release", releaseTitle, "movie_id", movieID, "why", notes)
	return nil
}

// IsBlocklisted reports whether a release GUID is on the blocklist.
func (s *Service) IsBlocklisted(ctx context.Context, releaseGUID string) (bool, error) {
	count, err := s.q.IsBlocklisted(ctx, releaseGUID)
	if err != nil {
		return false, fmt.Errorf("checking blocklist: %w", err)
	}
	return count > 0, nil
}

// IsBlocked reports whether a release found for a movie is one that was
// blocklisted: by its GUID, or by its title among the movie's entries.
// Indexers list the same torrent under their own GUIDs, so a GUID alone
// lets a blocked torrent come back from the next indexer.
func (s *Service) IsBlocked(ctx context.Context, movieID, releaseGUID, releaseTitle string) (bool, error) {
	byGUID, err := s.IsBlocklisted(ctx, releaseGUID)
	if err != nil || byGUID {
		return byGUID, err
	}
	want := titleKey(releaseTitle)
	if want == "" {
		return false, nil
	}
	titles, err := s.q.ListBlocklistTitlesByMovie(ctx, movieID)
	if err != nil {
		return false, fmt.Errorf("listing blocklisted titles: %w", err)
	}
	for _, title := range titles {
		if titleKey(title) == want {
			return true, nil
		}
	}
	return false, nil
}

// SameTitle reports whether two release titles name the same release,
// whatever separators their indexers write them with.
func SameTitle(a, b string) bool {
	key := titleKey(a)
	return key != "" && key == titleKey(b)
}

// titleKey reduces a release title to its letters and digits, lowercased.
// Indexers write one release as "A.Film.2020-GRP" and "A Film 2020 GRP".
func titleKey(title string) string {
	var b strings.Builder
	for _, r := range title {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// List returns a paginated list of blocklist entries, newest first.
func (s *Service) List(ctx context.Context, page, perPage int) ([]Entry, int64, error) {
	if page < 1 {
		page = 1
	}
	if perPage < 1 {
		perPage = 50
	}
	offset := int64((page - 1) * perPage)

	total, err := s.q.CountBlocklist(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("counting blocklist: %w", err)
	}

	rows, err := s.q.ListBlocklist(ctx, dbgen.ListBlocklistParams{
		Limit:  int64(perPage),
		Offset: offset,
	})
	if err != nil {
		return nil, 0, fmt.Errorf("listing blocklist: %w", err)
	}

	entries := make([]Entry, len(rows))
	for i, r := range rows {
		entries[i] = Entry{
			ID:           r.ID,
			MovieID:      r.MovieID,
			MovieTitle:   r.MovieTitle,
			ReleaseGUID:  r.ReleaseGuid,
			ReleaseTitle: r.ReleaseTitle,
			IndexerID:    dbutil.NullStringValue(r.IndexerID),
			Protocol:     r.Protocol,
			Size:         r.Size,
			AddedAt:      parseRFC3339(r.AddedAt),
			Notes:        r.Notes,
		}
	}
	return entries, total, nil
}

// Delete removes a single blocklist entry by ID.
func (s *Service) Delete(ctx context.Context, id string) error {
	if err := s.q.DeleteBlocklistEntry(ctx, id); err != nil {
		return fmt.Errorf("deleting blocklist entry %q: %w", id, err)
	}
	s.logger.InfoContext(ctx, "release taken off the blocklist", "blocklist_id", id)
	return nil
}

// parseRFC3339 parses an RFC3339(Nano) timestamp string, returning the zero
// time on any error. AddedAt is stored as TEXT in SQLite; the writer uses
// RFC3339Nano so reads round-trip.
func parseRFC3339(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

// Clear removes all blocklist entries.
func (s *Service) Clear(ctx context.Context) error {
	if err := s.q.ClearBlocklist(ctx); err != nil {
		return fmt.Errorf("clearing blocklist: %w", err)
	}
	s.logger.InfoContext(ctx, "blocklist cleared")
	return nil
}
