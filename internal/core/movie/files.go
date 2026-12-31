package movie

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/beacon-stack/prism/internal/applog"
	"github.com/beacon-stack/prism/internal/core/dbutil"
	"github.com/beacon-stack/prism/internal/core/edition"
	"github.com/beacon-stack/prism/internal/core/renamer"
	"github.com/beacon-stack/prism/internal/db"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/pkg/plugin"
)

// RenamePreviewItem describes a single proposed or completed file rename.
type RenamePreviewItem struct {
	FileID  string
	OldPath string
	NewPath string
}

// RenameSettings carries the naming format options used by RenameFiles.
type RenameSettings struct {
	Format           string
	ColonReplacement renamer.ColonReplacement
	// FolderFormat names a movie's folder; the library's own format,
	// when it has one, is used in its place.
	FolderFormat string
	// Scope is what may change. Empty means the file name only.
	Scope RenameScope
}

// SetRenameFunc replaces the function used to rename files on disk. Intended
// for use in tests to inject a mock without touching the real filesystem.
func (s *Service) SetRenameFunc(fn func(oldPath, newPath string) error) {
	s.renameFile = fn
}

// FileInfo is the domain representation of a movie_files record.
type FileInfo struct {
	ID            string
	MovieID       string
	Path          string
	SizeBytes     int64
	Quality       plugin.Quality
	Edition       string
	ImportedAt    time.Time
	IndexedAt     time.Time
	MediainfoJSON string // raw JSON from ffprobe scan; empty if not yet scanned
}

// ListFiles returns all file records for a movie, newest import first.
func (s *Service) ListFiles(ctx context.Context, movieID string) ([]FileInfo, error) {
	rows, err := s.q.ListMovieFiles(ctx, movieID)
	if err != nil {
		return nil, fmt.Errorf("listing files for movie %q: %w", movieID, err)
	}
	files := make([]FileInfo, 0, len(rows))
	for _, row := range rows {
		fi, err := rowToFileInfo(row)
		if err != nil {
			return nil, err
		}
		files = append(files, fi)
	}
	return files, nil
}

// GetFile returns the FileInfo for a single movie_file record.
func (s *Service) GetFile(ctx context.Context, fileID string) (FileInfo, error) {
	row, err := s.q.GetMovieFile(ctx, fileID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return FileInfo{}, ErrFileNotFound
		}
		return FileInfo{}, fmt.Errorf("fetching movie file %q: %w", fileID, err)
	}
	return rowToFileInfo(row)
}

// DeleteFile removes the movie_files record identified by fileID.
// If deleteFromDisk is true, the file at the stored path is removed from
// disk first; if that fails, the record is kept and the error returned.
// After the record is removed, if no files remain for the movie, the
// movie's path is cleared and its status is reset to "wanted".
func (s *Service) DeleteFile(ctx context.Context, fileID string, deleteFromDisk bool) error {
	return s.DeleteFileWith(ctx, fileID, DeleteFileOptions{FromDisk: deleteFromDisk})
}

// DeleteFileOptions says what DeleteFileWith does besides removing the
// file's record.
type DeleteFileOptions struct {
	// FromDisk removes the file from disk first. A file that is already
	// gone is fine; any other failure keeps the record and is returned.
	FromDisk bool
	// KeepStatus leaves the movie's status as it is when its last file
	// goes. Without it the movie is set back to "wanted", which makes
	// Prism look for it again.
	KeepStatus bool
	// Hold holds the movie when its last file goes: nothing automatic
	// fetches it again until a person asks (see EndHold).
	Hold bool
}

// DeleteFileWith removes the movie_files record identified by fileID, as
// opts says. When no files remain for the movie, its path is cleared.
func (s *Service) DeleteFileWith(ctx context.Context, fileID string, opts DeleteFileOptions) error {
	row, err := s.q.GetMovieFile(ctx, fileID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrFileNotFound
		}
		return fmt.Errorf("fetching movie file %q: %w", fileID, err)
	}

	if opts.FromDisk {
		if removeErr := os.Remove(row.Path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return fmt.Errorf("removing %s from disk: %w", row.Path, removeErr)
		}
	}

	do := func(q dbgen.Querier) error {
		if err := q.DeleteMovieFile(ctx, fileID); err != nil {
			return fmt.Errorf("deleting movie file record %q: %w", fileID, err)
		}

		remaining, err := q.ListMovieFiles(ctx, row.MovieID)
		if err != nil {
			return fmt.Errorf("listing remaining files for movie %q: %w", row.MovieID, err)
		}
		if len(remaining) == 0 {
			now := time.Now().UTC().Format(time.RFC3339)
			if _, err := q.UpdateMoviePath(ctx, dbgen.UpdateMoviePathParams{
				Path:      nil,
				UpdatedAt: now,
				ID:        row.MovieID,
			}); err != nil {
				return fmt.Errorf("clearing path for movie %q: %w", row.MovieID, err)
			}
			if opts.Hold {
				if err := q.HoldMovie(ctx, dbgen.HoldMovieParams{HeldSince: &now, ID: row.MovieID}); err != nil {
					return fmt.Errorf("holding movie %q: %w", row.MovieID, err)
				}
			}
			if !opts.KeepStatus {
				if _, err := q.UpdateMovieStatus(ctx, dbgen.UpdateMovieStatusParams{
					Status:    "wanted",
					UpdatedAt: now,
					ID:        row.MovieID,
				}); err != nil {
					return fmt.Errorf("resetting status for movie %q: %w", row.MovieID, err)
				}
			}
		}
		return nil
	}

	if s.sqlDB != nil {
		err = db.RunInTx(ctx, s.sqlDB, do)
	} else {
		err = do(s.q)
	}
	if err == nil {
		s.subs.Removed(ctx, fileID, opts.FromDisk)
		s.logger.Log(ctx, applog.ChangeLevel(ctx), "movie file removed", "movie_id", row.MovieID, "path", row.Path,
			"deleted_from_disk", opts.FromDisk, "held", opts.Hold)
	}
	return err
}

// EndHold ends a movie's hold, so Prism fetches it again as usual, and
// returns the movie. Call it when a person asks for the movie. A movie
// that is not held is fine; one that does not exist is ErrNotFound.
func (s *Service) EndHold(ctx context.Context, movieID string) (Movie, error) {
	row, err := s.q.EndMovieHoldReturning(ctx, movieID)
	if errors.Is(err, sql.ErrNoRows) {
		return Movie{}, ErrNotFound
	}
	if err != nil {
		return Movie{}, fmt.Errorf("ending hold on movie %q: %w", movieID, err)
	}
	s.logger.DebugContext(ctx, "movie is not held", "movie_id", movieID, "title", row.Title)
	return rowToMovie(row)
}

// RestoredFile is a file put back on disk whose record is made again.
type RestoredFile struct {
	MovieID       string
	Path          string
	SizeBytes     int64
	QualityJSON   string
	Edition       *string
	MediainfoJSON string
	ImportedAt    string // RFC 3339; now when empty
	GrabID        *string
}

// RestoreFile makes the record of a file that was removed and is back on
// disk, with what was known of it before, marks the movie downloaded and
// ends its hold. It returns the new record's id.
func (s *Service) RestoreFile(ctx context.Context, f RestoredFile) (string, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	importedAt := f.ImportedAt
	if importedAt == "" {
		importedAt = now
	}
	qualityJSON := f.QualityJSON
	if qualityJSON == "" {
		qualityJSON = "{}"
	}
	id := uuid.New().String()
	do := func(q dbgen.Querier) error {
		if _, err := q.CreateMovieFile(ctx, dbgen.CreateMovieFileParams{
			ID: id, MovieID: f.MovieID, Path: f.Path, SizeBytes: f.SizeBytes, QualityJson: qualityJSON,
			Edition: f.Edition, ImportedAt: importedAt, IndexedAt: now, GrabID: f.GrabID,
		}); err != nil {
			return fmt.Errorf("creating movie file for %q: %w", f.MovieID, err)
		}
		if f.MediainfoJSON != "" {
			if err := q.UpdateMovieFileMediainfo(ctx, dbgen.UpdateMovieFileMediainfoParams{
				MediainfoJson: f.MediainfoJSON, MediainfoScannedAt: &now, ID: id,
			}); err != nil {
				return fmt.Errorf("restoring media info: %w", err)
			}
		}
		if _, err := q.UpdateMoviePath(ctx, dbgen.UpdateMoviePathParams{Path: ptrString(f.Path), UpdatedAt: now, ID: f.MovieID}); err != nil {
			return fmt.Errorf("updating movie path for %q: %w", f.MovieID, err)
		}
		if _, err := q.UpdateMovieStatus(ctx, dbgen.UpdateMovieStatusParams{Status: "downloaded", UpdatedAt: now, ID: f.MovieID}); err != nil {
			return fmt.Errorf("updating movie status for %q: %w", f.MovieID, err)
		}
		if err := q.EndMovieHold(ctx, f.MovieID); err != nil {
			return fmt.Errorf("ending hold on movie %q: %w", f.MovieID, err)
		}
		return nil
	}
	var err error
	if s.sqlDB != nil {
		err = db.RunInTx(ctx, s.sqlDB, do)
	} else {
		err = do(s.q)
	}
	if err != nil {
		return "", err
	}
	s.logger.InfoContext(ctx, "movie file restored", "movie_id", f.MovieID, "path", f.Path)
	return id, nil
}

// AttachFile links a file on disk to an existing movie record. It sets
// movies.path to the full file path, creates a movie_file record,
// and marks the movie status as "downloaded".
//
// Callers are responsible for ensuring the file actually exists on disk before
// calling this method.
func (s *Service) AttachFile(ctx context.Context, movieID, filePath string, sizeBytes int64, quality plugin.Quality) error {
	qualityJSON, err := json.Marshal(quality)
	if err != nil {
		return fmt.Errorf("marshaling quality: %w", err)
	}

	// Auto-detect edition from the filename.
	var editionNS *string
	if ed := edition.Parse(filepath.Base(filePath)); ed != nil {
		editionNS = ptrString(ed.Name)
	}

	now := time.Now().UTC().Format(time.RFC3339)

	do := func(q dbgen.Querier) error {
		if _, err := q.UpdateMoviePath(ctx, dbgen.UpdateMoviePathParams{
			Path:      ptrString(filePath),
			UpdatedAt: now,
			ID:        movieID,
		}); err != nil {
			return fmt.Errorf("updating movie path for %q: %w", movieID, err)
		}

		if _, err := q.CreateMovieFile(ctx, dbgen.CreateMovieFileParams{
			ID:          uuid.New().String(),
			MovieID:     movieID,
			Path:        filePath,
			SizeBytes:   sizeBytes,
			QualityJson: string(qualityJSON),
			Edition:     editionNS,
			ImportedAt:  now,
			IndexedAt:   now,
		}); err != nil {
			return fmt.Errorf("creating movie file for %q: %w", movieID, err)
		}

		if _, err := q.UpdateMovieStatus(ctx, dbgen.UpdateMovieStatusParams{
			Status:    "downloaded",
			UpdatedAt: now,
			ID:        movieID,
		}); err != nil {
			return fmt.Errorf("updating movie status for %q: %w", movieID, err)
		}
		// A file for it is here: whatever held the movie is over.
		if err := q.EndMovieHold(ctx, movieID); err != nil {
			return fmt.Errorf("ending hold on movie %q: %w", movieID, err)
		}
		return nil
	}

	if s.sqlDB != nil {
		err = db.RunInTx(ctx, s.sqlDB, do)
	} else {
		err = do(s.q)
	}
	if err == nil {
		s.logger.Log(ctx, applog.ChangeLevel(ctx), "file attached to movie", "movie_id", movieID, "path", filePath,
			"quality", quality.Name, "size", sizeBytes)
	}
	return err
}

// RenameScope says what a rename may change.
type RenameScope string

const (
	// RenameFile changes the file's name and leaves it in its folder.
	RenameFile RenameScope = "file"
	// RenameFolder changes the movie's folder and leaves file names alone.
	RenameFolder RenameScope = "folder"
	// RenameBoth changes both.
	RenameBoth RenameScope = "both"
)

// FolderMove is a folder renamed as a whole, with everything in it.
type FolderMove struct {
	OldPath string
	NewPath string
}

// RenameResult is what a rename did, or on a dry run would do.
type RenameResult struct {
	Items []RenamePreviewItem
	// Folders renamed as a whole. Every file below one moved with it,
	// tracked or not (subtitles, artwork).
	Folders []FolderMove
}

// videoExtensions are the files that make a folder "hold a video".
var videoExtensions = map[string]bool{
	".mkv": true, ".mp4": true, ".avi": true, ".mov": true,
	".wmv": true, ".m4v": true, ".ts": true, ".webm": true,
	".m2ts": true, ".mpg": true, ".mpeg": true, ".flv": true,
}

// RenameFiles renames the files of a movie to the standard file name,
// leaving each in its folder. See Rename.
func (s *Service) RenameFiles(ctx context.Context, movieID string, settings RenameSettings, dryRun bool) ([]RenamePreviewItem, error) {
	settings.Scope = RenameFile
	res, err := s.Rename(ctx, movieID, settings, dryRun)
	return res.Items, err
}

// Rename brings the files of movieID to the configured names. What may
// change is settings.Scope: the file name, the movie's folder, or both.
//
// The folder a movie belongs in is <library>/<folder format>. A file is
// brought there in one of two ways:
//
//   - Its folder sits directly in the library and holds no other movie:
//     the folder itself is renamed, and everything in it (subtitles,
//     artwork, extras) goes along.
//   - It lies loose in the library folder: it is moved into the movie's
//     folder, which is made when missing.
//
// Any other file keeps its folder: one in a folder shared with another
// movie, or nested more deeply. Nothing is ever overwritten.
//
// If dryRun is true nothing on disk or in the database changes and the
// result says what would happen. Otherwise each step that fails is
// logged and skipped, the result holds what was done (a file's NewPath
// is where it is now), and a combined error is returned.
//
// Returns ErrNotFound if the movie does not exist.
func (s *Service) Rename(ctx context.Context, movieID string, settings RenameSettings, dryRun bool) (RenameResult, error) {
	var res RenameResult
	movie, err := s.q.GetMovie(ctx, movieID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return res, ErrNotFound
		}
		return res, fmt.Errorf("fetching movie %q: %w", movieID, err)
	}

	files, err := s.q.ListMovieFiles(ctx, movieID)
	if err != nil {
		return res, fmt.Errorf("listing files for movie %q: %w", movieID, err)
	}
	if len(files) == 0 {
		return res, nil
	}

	scope := settings.Scope
	if scope == "" {
		scope = RenameFile
	}
	format := settings.Format
	if format == "" {
		format = renamer.DefaultFileFormat
	}
	colon := settings.ColonReplacement
	if colon == "" {
		colon = renamer.ColonDelete
	}

	rm := renamer.Movie{
		Title:         movie.Title,
		OriginalTitle: movie.OriginalTitle,
		Year:          int(movie.Year),
	}

	// Which folders move as a whole, and where loose files go.
	moves := map[string]string{} // old folder -> new folder
	root, target := "", ""
	if scope != RenameFile {
		root, target, err = s.movieFolder(ctx, movie, settings, rm)
		if err != nil {
			return res, err
		}
		if target != "" {
			for _, f := range files {
				dir := filepath.Dir(f.Path)
				if _, seen := moves[dir]; seen || dir == target || filepath.Dir(dir) != root {
					continue
				}
				if s.folderIsOnlyThisMovie(ctx, dir, movie, files) {
					moves[dir] = target
				}
			}
		}
	}
	for old, to := range moves {
		res.Folders = append(res.Folders, FolderMove{OldPath: old, NewPath: to})
	}
	sort.Slice(res.Folders, func(i, j int) bool { return res.Folders[i].OldPath < res.Folders[j].OldPath })

	// afterFolder is where a file is once its folder has moved.
	afterFolder := func(path string) string {
		for old, to := range moves {
			if strings.HasPrefix(path, old+string(filepath.Separator)) {
				return to + path[len(old):]
			}
		}
		return path
	}

	for _, f := range files {
		var qual plugin.Quality
		_ = json.Unmarshal([]byte(f.QualityJson), &qual)

		// Set per-file edition so {Edition} renders correctly for each file.
		fileRM := rm
		if f.Edition != nil {
			fileRM.Edition = *f.Edition
		}

		newPath := afterFolder(f.Path)
		if target != "" && filepath.Dir(f.Path) == root {
			newPath = filepath.Join(target, filepath.Base(f.Path))
		}
		if scope != RenameFolder {
			newPath = filepath.Join(filepath.Dir(newPath), renamer.ApplyWithOptions(format, fileRM, qual, colon)+filepath.Ext(f.Path))
		}
		if newPath == f.Path {
			continue // already correctly named
		}
		res.Items = append(res.Items, RenamePreviewItem{FileID: f.ID, OldPath: f.Path, NewPath: newPath})
	}

	if dryRun || len(res.Items) == 0 {
		return res, nil
	}

	now := time.Now().UTC().Format(time.RFC3339)
	var errs []string
	fail := func(msg string, old, to string, cause error) {
		s.logger.ErrorContext(ctx, msg, "movie_id", movieID, "title", movie.Title, "from", old, "to", to, "error", cause)
		errs = append(errs, cause.Error())
	}
	// record notes in the database, and tells Morse, that a file is at
	// to. It reports whether the database took it.
	record := func(item RenamePreviewItem, from, to string) bool {
		if dbErr := s.q.UpdateMovieFilePath(ctx, dbgen.UpdateMovieFilePathParams{Path: to, ID: item.FileID}); dbErr != nil {
			fail("failed to update movie_files path after rename", from, to, dbErr)
			return false
		}
		s.subs.Moved(ctx, from, to)
		// Keep movies.path in sync if it names this file.
		if movie.Path != nil && *movie.Path == from {
			if updated, pathErr := s.q.UpdateMoviePath(ctx, dbgen.UpdateMoviePathParams{
				Path: ptrString(to), UpdatedAt: now, ID: movieID,
			}); pathErr != nil {
				s.logger.WarnContext(ctx, "failed to sync movies.path after rename",
					slog.String("movie_id", movieID), slog.Any("error", pathErr))
			} else {
				movie = updated
			}
		}
		return true
	}

	// Folders first. Where each file is now is kept in at, so a later
	// failure still leaves the database saying where things are.
	at := make(map[string]string, len(res.Items))
	for _, item := range res.Items {
		at[item.FileID] = item.OldPath
	}
	var moved []FolderMove
	stuck := map[string]bool{} // folders that could not be moved
	for _, fm := range res.Folders {
		if _, statErr := os.Lstat(fm.NewPath); statErr == nil {
			fail("rename skipped: target folder already exists", fm.OldPath, fm.NewPath,
				fmt.Errorf("target folder exists: %s", fm.NewPath))
			stuck[fm.OldPath] = true
			continue
		}
		if renameErr := s.renameFile(fm.OldPath, fm.NewPath); renameErr != nil {
			fail("folder rename failed", fm.OldPath, fm.NewPath, renameErr)
			stuck[fm.OldPath] = true
			continue
		}
		moved = append(moved, fm)
		for _, item := range res.Items {
			if strings.HasPrefix(item.OldPath, fm.OldPath+string(filepath.Separator)) {
				to := fm.NewPath + item.OldPath[len(fm.OldPath):]
				if record(item, item.OldPath, to) {
					at[item.FileID] = to
				}
			}
		}
	}
	res.Folders = moved

	var done []RenamePreviewItem
	for _, item := range res.Items {
		from := at[item.FileID]
		inStuck := false
		for old := range stuck {
			inStuck = inStuck || strings.HasPrefix(item.OldPath, old+string(filepath.Separator))
		}
		switch {
		case inStuck:
			// Its folder stayed, so the name it was promised is not on offer.
			continue
		case from == item.NewPath:
			done = append(done, item)
			continue
		}
		keep := func() {
			// What happened to it so far still counts.
			if from != item.OldPath {
				done = append(done, RenamePreviewItem{FileID: item.FileID, OldPath: item.OldPath, NewPath: from})
			}
		}
		if _, statErr := os.Lstat(item.NewPath); statErr == nil {
			// Target already exists — skip to avoid clobbering.
			fail("rename skipped: target path already exists", from, item.NewPath, fmt.Errorf("target exists: %s", item.NewPath))
			keep()
			continue
		}
		if dir := filepath.Dir(item.NewPath); dir != filepath.Dir(from) {
			if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil {
				fail("could not make the movie's folder", from, item.NewPath, mkErr)
				keep()
				continue
			}
		}
		if renameErr := s.renameFile(from, item.NewPath); renameErr != nil {
			fail("rename failed", from, item.NewPath, renameErr)
			keep()
			continue
		}
		if !record(item, from, item.NewPath) {
			keep()
			continue
		}
		done = append(done, item)
	}
	res.Items = done
	for _, fm := range res.Folders {
		s.logger.Log(ctx, applog.ChangeLevel(ctx), "movie folder renamed", "movie_id", movieID, "title", movie.Title, "from", fm.OldPath, "to", fm.NewPath)
	}
	for _, item := range res.Items {
		s.logger.Log(ctx, applog.ChangeLevel(ctx), "movie file renamed", "movie_id", movieID, "title", movie.Title, "from", item.OldPath, "to", item.NewPath)
	}

	if len(errs) > 0 {
		return res, fmt.Errorf("rename: %d step(s) failed: %s", len(errs), strings.Join(errs, "; "))
	}
	return res, nil
}

// movieFolder returns the library folder of a movie and the folder the
// movie belongs in. target is empty when the folder format gives no
// name or the name would leave the library.
func (s *Service) movieFolder(ctx context.Context, movie dbgen.Movie, settings RenameSettings, rm renamer.Movie) (root, target string, err error) {
	lib, err := s.q.GetLibrary(ctx, movie.LibraryID)
	if err != nil {
		return "", "", fmt.Errorf("loading library %q: %w", movie.LibraryID, err)
	}
	// The library's own format wins, as it does on import.
	format := settings.FolderFormat
	if lib.FolderFormat != nil && *lib.FolderFormat != "" {
		format = *lib.FolderFormat
	}
	if format == "" {
		format = renamer.DefaultFolderFormat
	}
	root = filepath.Clean(lib.RootPath)
	name := renamer.FolderName(format, rm)
	if name == "" || name == "." || name == ".." {
		return root, "", nil
	}
	return root, filepath.Join(root, name), nil
}

// folderIsOnlyThisMovie reports whether dir can be renamed for movie
// without taking another title along: no other movie has a file under
// it, and it holds no video directly that is not one of this movie's
// files. A folder that cannot be read is treated as shared.
func (s *Service) folderIsOnlyThisMovie(ctx context.Context, dir string, movie dbgen.Movie, files []dbgen.MovieFile) bool {
	prefix := dir + string(filepath.Separator)
	inLibrary, err := s.q.ListMovieFilesByLibrary(ctx, movie.LibraryID)
	if err != nil {
		return false
	}
	for _, f := range inLibrary {
		if f.MovieID != movie.ID && strings.HasPrefix(f.Path, prefix) {
			return false
		}
	}
	mine := make(map[string]bool, len(files))
	for _, f := range files {
		mine[f.Path] = true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() || !videoExtensions[strings.ToLower(filepath.Ext(e.Name()))] {
			continue
		}
		if !mine[filepath.Join(dir, e.Name())] {
			return false
		}
	}
	return true
}

// rowToFileInfo converts a DB movie_files row into the FileInfo domain type.
func rowToFileInfo(row dbgen.MovieFile) (FileInfo, error) {
	var qual plugin.Quality
	if err := json.Unmarshal([]byte(row.QualityJson), &qual); err != nil {
		// Non-fatal: return zero Quality if JSON is malformed.
		qual = plugin.Quality{}
	}

	importedAt, err := time.Parse(time.RFC3339, row.ImportedAt)
	if err != nil {
		importedAt = time.Time{}
	}
	indexedAt, err := time.Parse(time.RFC3339, row.IndexedAt)
	if err != nil {
		indexedAt = time.Time{}
	}

	edition := dbutil.NullStringValue(row.Edition)

	return FileInfo{
		ID:            row.ID,
		MovieID:       row.MovieID,
		Path:          row.Path,
		SizeBytes:     row.SizeBytes,
		Quality:       qual,
		Edition:       edition,
		ImportedAt:    importedAt,
		IndexedAt:     indexedAt,
		MediainfoJSON: row.MediainfoJson,
	}, nil
}
