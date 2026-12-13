package removal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/beacon-stack/prism/internal/core/movie"
	"github.com/beacon-stack/prism/internal/core/recyclebin"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
)

// States of a removed file.
const (
	StateInBin     = "in_bin"    // in the recycle bin; it can be put back
	StateRestoring = "restoring" // being moved back
	StateRestored  = "restored"  // put back
	StateGone      = "gone"      // no longer in the recycle bin: cleaned up or emptied
)

// RemovedFile is a file removed through a request: where it was, where
// it went, and what it was.
type RemovedFile struct {
	ID               string
	RemovalRequestID string
	Path             string
	SizeBytes        int64
	MovieID          string // "" once the movie is deleted from Prism
	MovieTitle       string
	MovieYear        int64
	QualityJSON      string
	Edition          string
	BinPath          string
	RemovedAt        time.Time
	RequestedBy      string
	Reason           string
	Note             string
	State            string
	RestoredAt       *time.Time
	LastError        string
	Release          Release
}

// Release is the release a removed file was downloaded from, as far as
// Prism can tell. Link is "" when nothing is known.
type Release struct {
	Link         string // LinkRecorded, LinkGuessed or ""
	GrabID       string
	Title        string
	GUID         string
	IndexerID    string
	Protocol     string
	Size         int64
	ClientItemID string // for a torrent, its info hash
}

// ListRemoved returns the removed files, newest first.
func (s *Service) ListRemoved(ctx context.Context, limit int) ([]RemovedFile, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := s.q.ListRemovedFiles(ctx, int64(limit))
	if err != nil {
		return nil, fmt.Errorf("listing removed files: %w", err)
	}
	out := make([]RemovedFile, 0, len(rows))
	for _, row := range rows {
		out = append(out, toRemovedFile(row))
	}
	return out, nil
}

// GetRemoved returns one removed file.
func (s *Service) GetRemoved(ctx context.Context, id string) (RemovedFile, error) {
	row, err := s.q.GetRemovedFile(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return RemovedFile{}, ErrNotFound
	}
	if err != nil {
		return RemovedFile{}, fmt.Errorf("reading removed file: %w", err)
	}
	return toRemovedFile(row), nil
}

// Restore starts putting a removed file back where it was and making
// Prism's record of it again. It never replaces a file: a *RefusedError
// says why it was left in the bin. What can be checked quickly is checked
// before it returns; the move, which copies when the bin is on another
// filesystem, runs after it returns, with the record's state
// StateRestoring meanwhile, ending StateRestored, or StateInBin with
// LastError saying why not.
func (s *Service) Restore(ctx context.Context, id string) (RemovedFile, error) {
	row, err := s.q.GetRemovedFile(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return RemovedFile{}, ErrNotFound
	}
	if err != nil {
		return RemovedFile{}, fmt.Errorf("reading removed file: %w", err)
	}
	if err := s.canRestore(ctx, row); err != nil {
		var refused *RefusedError
		if errors.As(err, &refused) {
			_ = s.q.FailRestore(ctx, dbgen.FailRestoreParams{LastError: refused.Reason, ID: id})
		}
		return RemovedFile{}, err
	}
	n, err := s.q.StartRestore(ctx, dbgen.StartRestoreParams{RestoringSince: ptr(s.stamp()), ID: id})
	if err != nil {
		return RemovedFile{}, fmt.Errorf("starting the restore: %w", err)
	}
	if n == 0 {
		return RemovedFile{}, ErrBusy
	}
	s.running.Add(1)
	go func() {
		defer s.running.Done()
		s.restore(context.WithoutCancel(ctx), row)
	}()
	return s.GetRemoved(ctx, id)
}

// canRestore checks that a removed file can go back.
func (s *Service) canRestore(ctx context.Context, row dbgen.RemovedFile) error {
	switch {
	case row.RestoredAt != nil:
		return ErrRestored
	case row.RestoringSince != nil:
		return ErrBusy
	}
	if row.MovieID == nil {
		return refuse("the movie is no longer in Prism, so the file has no record to go back to")
	}
	if _, err := s.q.GetMovie(ctx, *row.MovieID); err != nil {
		return refuse("the movie is no longer in Prism, so the file has no record to go back to")
	}
	if info, err := os.Lstat(row.BinPath); err != nil || !info.Mode().IsRegular() {
		return refuse("the file is no longer in the recycle bin: it was cleaned up or the bin was emptied")
	}
	if _, err := os.Lstat(row.Path); err == nil {
		return refuse("a file is already at %s. Nothing was overwritten", row.Path)
	}
	if _, err := s.q.GetMovieFileByPath(ctx, row.Path); err == nil {
		return refuse("Prism already has a file recorded at %s", row.Path)
	}
	if err := s.placeInLibrary(ctx, row.Path); err != nil {
		return refuse("%s", err)
	}
	return nil
}

// placeInLibrary checks that path, which need not exist, lies inside a
// library folder. Its nearest existing folder is resolved, so a symlink
// cannot lead out.
func (s *Service) placeInLibrary(ctx context.Context, path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("the file's old place is not a plain absolute path")
	}
	dir, rest := filepath.Dir(path), filepath.Base(path)
	for {
		real, err := filepath.EvalSymlinks(dir)
		if err == nil {
			if _, err := s.rootOf(ctx, filepath.Join(real, rest)); err != nil {
				return errors.New("the file's old place is no longer inside one of Prism's library folders")
			}
			return nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return errors.New("the file's old place could not be found")
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
	}
}

// restore moves a removed file back and makes its record again.
func (s *Service) restore(ctx context.Context, row dbgen.RemovedFile) {
	fail := func(reason string) {
		if err := s.q.FailRestore(ctx, dbgen.FailRestoreParams{LastError: reason, ID: row.ID}); err != nil {
			s.logger.ErrorContext(ctx, "could not record why a restore failed", "id", row.ID, "error", err)
		}
	}
	if err := s.bin.Restore(row.BinPath, row.Path); err != nil {
		if errors.Is(err, recyclebin.ErrTaken) {
			fail(fmt.Sprintf("a file is already at %s. Nothing was overwritten", row.Path))
		} else {
			fail("the file could not be moved back: " + reasonOf(err))
		}
		return
	}
	_, err := s.files.RestoreFile(ctx, movie.RestoredFile{
		MovieID: *row.MovieID, Path: row.Path, SizeBytes: row.SizeBytes, QualityJSON: row.QualityJson,
		Edition: row.Edition, MediainfoJSON: row.MediainfoJson, ImportedAt: row.ImportedAt, GrabID: row.GrabID,
	})
	if err != nil {
		s.logger.ErrorContext(ctx, "file moved back, but its record could not be made; moving it to the bin again",
			"path", row.Path, "error", err)
		if berr := s.bin.Restore(row.Path, row.BinPath); berr != nil {
			s.logger.ErrorContext(ctx, "could not move the file back to the bin", "path", row.Path, "error", berr)
			fail(fmt.Sprintf("the file is back at %s, but Prism could not record it (%s). A library scan will find it", row.Path, err))
			return
		}
		fail("the file could not be recorded again: " + err.Error())
		return
	}
	if err := s.q.FinishRestore(ctx, dbgen.FinishRestoreParams{RestoredAt: ptr(s.stamp()), ID: row.ID}); err != nil {
		s.logger.ErrorContext(ctx, "file put back, but the removal record could not be updated", "id", row.ID, "error", err)
		return
	}
	s.logger.InfoContext(ctx, "removed file put back", "path", row.Path)
}

func toRemovedFile(row dbgen.RemovedFile) RemovedFile {
	f := RemovedFile{
		ID: row.ID, RemovalRequestID: row.RemovalRequestID, Path: row.Path, SizeBytes: row.SizeBytes,
		MovieTitle: row.MovieTitle, MovieYear: row.MovieYear, QualityJSON: row.QualityJson, BinPath: row.BinPath,
		RequestedBy: row.RequestedBy, Reason: row.Reason, Note: row.Note, LastError: row.LastError,
		Release: Release{
			Link: row.ReleaseLink, Title: row.ReleaseTitle, GUID: row.ReleaseGuid, Protocol: row.Protocol,
			Size: row.ReleaseSize, ClientItemID: row.ClientItemID,
		},
	}
	if row.MovieID != nil {
		f.MovieID = *row.MovieID
	}
	if row.Edition != nil {
		f.Edition = *row.Edition
	}
	if row.GrabID != nil {
		f.Release.GrabID = *row.GrabID
	}
	if row.IndexerID != nil {
		f.Release.IndexerID = *row.IndexerID
	}
	f.RemovedAt, _ = time.Parse(time.RFC3339, row.RemovedAt)
	switch {
	case row.RestoredAt != nil:
		f.State = StateRestored
		if t, err := time.Parse(time.RFC3339, *row.RestoredAt); err == nil {
			f.RestoredAt = &t
		}
	case row.RestoringSince != nil:
		f.State = StateRestoring
	default:
		f.State = StateGone
		if info, err := os.Lstat(row.BinPath); err == nil && info.Mode().IsRegular() {
			f.State = StateInBin
		}
	}
	return f
}
