// Package removal holds requests to remove a file from a library, made
// by another Beacon app (Atlas) and decided by a person in Prism.
//
// A request never removes anything by itself. It waits until someone
// approves it, and even then the file goes only if it still lies inside
// a library folder and is still the file the request described.
package removal

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/beacon-stack/prism/internal/core/dbutil"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
)

// Statuses of a request.
const (
	StatusPending   = "pending"
	StatusRemoved   = "removed"
	StatusDismissed = "dismissed"
)

// Reasons a file was marked.
const (
	ReasonDuplicateTitle     = "duplicate_title"     // another file is the same movie
	ReasonDuplicateIdentical = "duplicate_identical" // another file has the same bytes
	ReasonOther              = "other"
)

var (
	// ErrNotFound is returned for an unknown request id.
	ErrNotFound = errors.New("removal request not found")
	// ErrNotPending is returned when a request was already decided.
	ErrNotPending = errors.New("this request was already decided")
)

// RefusedError says why a request was not accepted, or why an approved
// one was not carried out. Its text is meant for a person.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return e.Reason }

func refuse(format string, args ...any) error {
	return &RefusedError{Reason: fmt.Sprintf(format, args...)}
}

// Request is one file marked for removal.
type Request struct {
	ID           string
	Path         string
	SizeBytes    int64
	ModifiedAtNs int64
	Reason       string
	Note         string
	KeepPath     string
	RequestedBy  string
	Status       string
	LastError    string
	CreatedAt    time.Time
	ResolvedAt   *time.Time

	// What Prism knows of the file now. MovieFileID is empty for a file
	// Prism does not track. OnlyFile is true when it is the movie's one
	// file: removing it leaves the movie without any.
	MovieFileID string
	MovieID     string
	MovieTitle  string
	OnlyFile    bool
}

// NewRequest is what a requester sends.
type NewRequest struct {
	Path         string
	SizeBytes    int64
	ModifiedAtNs int64 // 0 when not known
	Reason       string
	Note         string
	KeepPath     string
	RequestedBy  string
}

// Service stores requests and carries out the approved ones.
type Service struct {
	q dbgen.Querier
	// roots returns the library folders; a file outside all of them is
	// never accepted or removed.
	roots func(ctx context.Context) ([]string, error)
	// forget drops Prism's record of a tracked file once it is gone from
	// disk, and updates the movie.
	forget func(ctx context.Context, movieFileID string) error
	logger *slog.Logger
	now    func() time.Time
}

// NewService builds the service.
func NewService(q dbgen.Querier, roots func(context.Context) ([]string, error), forget func(context.Context, string) error, logger *slog.Logger) *Service {
	return &Service{q: q, roots: roots, forget: forget, logger: logger, now: time.Now}
}

// Create accepts a request after checking it. Asking again for a file
// that already waits returns the waiting request.
func (s *Service) Create(ctx context.Context, in NewRequest) (Request, error) {
	switch in.Reason {
	case "":
		in.Reason = ReasonOther
	case ReasonDuplicateTitle, ReasonDuplicateIdentical, ReasonOther:
	default:
		return Request{}, refuse("unknown reason %q", in.Reason)
	}
	if in.Reason == ReasonDuplicateIdentical && in.KeepPath == "" {
		return Request{}, refuse("an identical copy needs the path of the copy that is kept")
	}
	if err := s.check(ctx, in.Path, in.SizeBytes, in.ModifiedAtNs); err != nil {
		return Request{}, err
	}
	if in.KeepPath != "" {
		if filepath.Clean(in.KeepPath) == filepath.Clean(in.Path) {
			return Request{}, refuse("the copy to keep is the file itself")
		}
		if _, err := s.inLibrary(ctx, in.KeepPath); err != nil {
			return Request{}, refuse("the copy to keep: %s", err)
		}
	}

	if row, err := s.q.GetPendingRemovalRequestByPath(ctx, in.Path); err == nil {
		return s.describe(ctx, row), nil
	}
	row, err := s.q.CreateRemovalRequest(ctx, dbgen.CreateRemovalRequestParams{
		ID: uuid.NewString(), Path: in.Path, SizeBytes: in.SizeBytes, ModifiedAtNs: in.ModifiedAtNs,
		Reason: in.Reason, Note: in.Note, KeepPath: in.KeepPath, RequestedBy: in.RequestedBy,
		CreatedAt: s.now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		if dbutil.IsUniqueViolation(err) {
			if row, err := s.q.GetPendingRemovalRequestByPath(ctx, in.Path); err == nil {
				return s.describe(ctx, row), nil
			}
		}
		return Request{}, fmt.Errorf("storing removal request: %w", err)
	}
	return s.describe(ctx, row), nil
}

// Get returns one request.
func (s *Service) Get(ctx context.Context, id string) (Request, error) {
	row, err := s.q.GetRemovalRequest(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Request{}, ErrNotFound
	}
	if err != nil {
		return Request{}, fmt.Errorf("reading removal request: %w", err)
	}
	return s.describe(ctx, row), nil
}

// List returns the requests with one status, newest first.
func (s *Service) List(ctx context.Context, status string, limit int) ([]Request, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := s.q.ListRemovalRequestsByStatus(ctx, dbgen.ListRemovalRequestsByStatusParams{Status: status, Limit: int64(limit)})
	if err != nil {
		return nil, fmt.Errorf("listing removal requests: %w", err)
	}
	out := make([]Request, 0, len(rows))
	for _, row := range rows {
		out = append(out, s.describe(ctx, row))
	}
	return out, nil
}

// CountPending returns how many requests wait for a decision.
func (s *Service) CountPending(ctx context.Context) (int64, error) {
	return s.q.CountPendingRemovalRequests(ctx)
}

// Dismiss closes a request without touching the file.
func (s *Service) Dismiss(ctx context.Context, id string) error {
	if _, err := s.pending(ctx, id); err != nil {
		return err
	}
	return s.resolve(ctx, id, StatusDismissed)
}

// Remove carries out a request: it removes the file from disk and, when
// Prism tracks it, Prism's record of it. A *RefusedError means the file
// was left alone, and why; the request stays pending with that reason.
func (s *Service) Remove(ctx context.Context, id string) error {
	row, err := s.pending(ctx, id)
	if err != nil {
		return err
	}
	if err := s.remove(ctx, row); err != nil {
		var refused *RefusedError
		if errors.As(err, &refused) {
			_ = s.q.SetRemovalRequestError(ctx, dbgen.SetRemovalRequestErrorParams{LastError: refused.Reason, ID: id})
		}
		return err
	}
	return s.resolve(ctx, id, StatusRemoved)
}

func (s *Service) remove(ctx context.Context, row dbgen.RemovalRequest) error {
	// Everything is checked again now: the request may be days old.
	if err := s.check(ctx, row.Path, row.SizeBytes, row.ModifiedAtNs); err != nil {
		return err
	}
	if row.KeepPath != "" {
		keep, err := s.inLibrary(ctx, row.KeepPath)
		if err != nil {
			return refuse("the copy to keep is not there any more (%s), so this one was not removed", err)
		}
		if row.Reason == ReasonDuplicateIdentical {
			same, err := sameContent(ctx, row.Path, keep)
			if err != nil {
				return refuse("the two files could not be compared: %s", err)
			}
			if !same {
				return refuse("the two files are not identical after all, so nothing was removed")
			}
		}
	}

	tracked, trackErr := s.q.GetMovieFileByPath(ctx, row.Path)
	if trackErr != nil && !errors.Is(trackErr, sql.ErrNoRows) {
		return fmt.Errorf("looking up the file: %w", trackErr)
	}
	if err := os.Remove(row.Path); err != nil {
		return refuse("the file could not be removed: %s", reasonOf(err))
	}
	s.logger.InfoContext(ctx, "file removed on request", "path", row.Path, "requested_by", row.RequestedBy, "reason", row.Reason)
	if trackErr == nil && s.forget != nil {
		if err := s.forget(ctx, tracked.ID); err != nil {
			// The file is gone; the next library scan drops the record.
			s.logger.WarnContext(ctx, "file removed, but its record could not be dropped", "path", row.Path, "error", err)
		}
	}
	return nil
}

func (s *Service) pending(ctx context.Context, id string) (dbgen.RemovalRequest, error) {
	row, err := s.q.GetRemovalRequest(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return row, ErrNotFound
	}
	if err != nil {
		return row, fmt.Errorf("reading removal request: %w", err)
	}
	if row.Status != StatusPending {
		return row, ErrNotPending
	}
	return row, nil
}

func (s *Service) resolve(ctx context.Context, id, status string) error {
	at := s.now().UTC().Format(time.RFC3339)
	if err := s.q.ResolveRemovalRequest(ctx, dbgen.ResolveRemovalRequestParams{Status: status, ResolvedAt: &at, ID: id}); err != nil {
		return fmt.Errorf("closing removal request: %w", err)
	}
	return nil
}

// check refuses a path that is not a plain file inside a library folder,
// or that is no longer the file a request described.
func (s *Service) check(ctx context.Context, path string, size, mtimeNs int64) error {
	real, err := s.inLibrary(ctx, path)
	if err != nil {
		return refuse("%s", err)
	}
	info, err := os.Lstat(real)
	if err != nil {
		return refuse("the file could not be examined: %s", reasonOf(err))
	}
	if info.Size() != size || (mtimeNs != 0 && info.ModTime().UnixNano() != mtimeNs) {
		return refuse("the file has changed since it was marked")
	}
	return nil
}

// inLibrary returns the real path of a plain file that lies inside a
// library folder, or an error saying why path is not one. The comparison
// is made on real paths, so a symlink cannot lead out of the library.
func (s *Service) inLibrary(ctx context.Context, path string) (string, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", errors.New("the path is not a plain absolute path")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("the file is not there: %s", reasonOf(err))
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("the path is not an ordinary file")
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("the path could not be followed: %s", reasonOf(err))
	}
	roots, err := s.roots(ctx)
	if err != nil {
		return "", fmt.Errorf("the library folders could not be read: %w", err)
	}
	for _, root := range roots {
		realRoot, err := filepath.EvalSymlinks(root)
		if err != nil || realRoot == string(filepath.Separator) {
			continue
		}
		if strings.HasPrefix(real, realRoot+string(filepath.Separator)) {
			return real, nil
		}
	}
	return "", errors.New("the file is not inside one of Prism's library folders")
}

// describe adds what Prism knows of the file now.
func (s *Service) describe(ctx context.Context, row dbgen.RemovalRequest) Request {
	r := Request{
		ID: row.ID, Path: row.Path, SizeBytes: row.SizeBytes, ModifiedAtNs: row.ModifiedAtNs, Reason: row.Reason,
		Note: row.Note, KeepPath: row.KeepPath, RequestedBy: row.RequestedBy, Status: row.Status, LastError: row.LastError,
	}
	r.CreatedAt, _ = time.Parse(time.RFC3339, row.CreatedAt)
	if row.ResolvedAt != nil {
		if t, err := time.Parse(time.RFC3339, *row.ResolvedAt); err == nil {
			r.ResolvedAt = &t
		}
	}
	mf, err := s.q.GetMovieFileByPath(ctx, row.Path)
	if err != nil {
		return r
	}
	r.MovieFileID, r.MovieID = mf.ID, mf.MovieID
	if m, err := s.q.GetMovie(ctx, mf.MovieID); err == nil {
		r.MovieTitle = m.Title
	}
	if files, err := s.q.ListMovieFiles(ctx, mf.MovieID); err == nil {
		r.OnlyFile = len(files) == 1
	}
	return r
}

// reasonOf returns a file-system error without the path.
func reasonOf(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

// sameContent reports whether two files hold the same bytes, reading
// both in full.
func sameContent(ctx context.Context, a, b string) (bool, error) {
	fa, err := os.Open(a) //nolint:gosec // both paths were checked to lie inside a library folder
	if err != nil {
		return false, errors.New(reasonOf(err))
	}
	defer fa.Close()
	fb, err := os.Open(b) //nolint:gosec // as above
	if err != nil {
		return false, errors.New(reasonOf(err))
	}
	defer fb.Close()
	ia, errA := fa.Stat()
	ib, errB := fb.Stat()
	if errA != nil || errB != nil {
		return false, errors.New("could not be examined")
	}
	if os.SameFile(ia, ib) {
		// Two names of one file: removing one frees nothing and loses nothing.
		return true, nil
	}
	if ia.Size() != ib.Size() {
		return false, nil
	}
	const chunk = 1 << 20
	ba, bb := make([]byte, chunk), make([]byte, chunk)
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		na, errA := io.ReadFull(fa, ba)
		nb, errB := io.ReadFull(fb, bb)
		if na != nb || !bytes.Equal(ba[:na], bb[:nb]) {
			return false, nil
		}
		endA := errors.Is(errA, io.EOF) || errors.Is(errA, io.ErrUnexpectedEOF)
		endB := errors.Is(errB, io.EOF) || errors.Is(errB, io.ErrUnexpectedEOF)
		if endA && endB {
			return true, nil
		}
		if errA != nil && !endA {
			return false, errors.New(reasonOf(errA))
		}
		if errB != nil && !endB {
			return false, errors.New(reasonOf(errB))
		}
	}
}
