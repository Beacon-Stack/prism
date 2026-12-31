// Package mediamanagement provides access to global media management settings
// (movie naming formats, colon replacement, extra file importing, etc.).
package mediamanagement

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	dbgen "github.com/beacon-stack/prism/internal/db/generated"

	"github.com/beacon-stack/prism/internal/applog"
)

// Settings is the application-level view of the media_management table.
type Settings struct {
	RenameMovies           bool
	StandardMovieFormat    string
	MovieFolderFormat      string
	ColonReplacement       string // "delete" | "dash" | "space-dash" | "smart"
	ImportExtraFiles       bool
	ExtraFileExtensions    []string // parsed from comma-separated DB string
	UnmonitorDeletedMovies bool
	// RecycleBinPath is where files Prism removes are moved to, instead
	// of being deleted; "" when none is set.
	RecycleBinPath string
	// RecycleBinCleanupDays: files older than this in the recycle bin are
	// deleted; 0 = never.
	RecycleBinCleanupDays int
}

// Service exposes read/write access to the single media_management row.
type Service struct {
	q      dbgen.Querier
	logger *slog.Logger
}

// SetLogger gives the service a logger. Without one it logs nothing.
func (s *Service) SetLogger(logger *slog.Logger) { s.logger = logger }

// NewService creates a new Service backed by the given Querier.
func NewService(q dbgen.Querier) *Service {
	return &Service{q: q, logger: applog.Discard()}
}

// Get returns the current media management settings.
func (s *Service) Get(ctx context.Context) (Settings, error) {
	row, err := s.q.GetMediaManagement(ctx)
	if err != nil {
		return Settings{}, fmt.Errorf("media_management: get: %w", err)
	}
	return fromRow(row), nil
}

// ValidationError explains why settings can't be saved.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

// validateRecycleBin checks the recycle bin settings. The folder must be
// absolute and outside every library: inside one, a library scan would
// find recycled files and import them again.
func (s *Service) validateRecycleBin(ctx context.Context, st *Settings) error {
	st.RecycleBinPath = strings.TrimSpace(st.RecycleBinPath)
	if st.RecycleBinCleanupDays < 0 || st.RecycleBinCleanupDays > 3650 {
		return &ValidationError{"recycle bin cleanup must be between 0 (never) and 3650 days"}
	}
	if st.RecycleBinPath == "" {
		return nil
	}
	if !filepath.IsAbs(st.RecycleBinPath) {
		return &ValidationError{"the recycle bin folder must be an absolute path"}
	}
	st.RecycleBinPath = filepath.Clean(st.RecycleBinPath)
	libs, err := s.q.ListLibraries(ctx)
	if err != nil {
		return fmt.Errorf("media_management: listing libraries: %w", err)
	}
	for _, lib := range libs {
		rel, err := filepath.Rel(filepath.Clean(lib.RootPath), st.RecycleBinPath)
		if err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))) {
			return &ValidationError{fmt.Sprintf("the recycle bin can't be inside the library %q: a library scan would import recycled files again", lib.Name)}
		}
	}
	return nil
}

// usableFolder makes the recycle bin folder when it is not there and
// checks that a file can be written in it.
func usableFolder(dir string) error {
	cannot := func(what string, err error) error {
		reason := err.Error()
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			reason = pathErr.Err.Error()
		}
		return &ValidationError{fmt.Sprintf("Prism cannot %s the recycle bin folder %s: %s. Make the folder and let the user Prism runs as write to it, or choose another folder", what, dir, reason)}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // a media folder; others in the group read it
		return cannot("make", err)
	}
	probe, err := os.CreateTemp(dir, ".prism-write-check-*")
	if err != nil {
		return cannot("write to", err)
	}
	_ = probe.Close()
	_ = os.Remove(probe.Name())
	return nil
}

// Update persists new settings and returns the saved values.
func (s *Service) Update(ctx context.Context, settings Settings) (Settings, error) {
	if err := s.validateRecycleBin(ctx, &settings); err != nil {
		return Settings{}, err
	}
	// A newly chosen folder is tried at once, so that a folder Prism
	// cannot write to is turned down here and not at the first removal.
	// One that was already saved is not tried again: a share that is
	// briefly away must not block saving another setting.
	if settings.RecycleBinPath != "" {
		if current, err := s.Get(ctx); err != nil || current.RecycleBinPath != settings.RecycleBinPath {
			if err := usableFolder(settings.RecycleBinPath); err != nil {
				return Settings{}, err
			}
		}
	}
	before, beforeErr := s.Get(ctx)
	row, err := s.q.UpdateMediaManagement(ctx, dbgen.UpdateMediaManagementParams{
		RenameMovies:           settings.RenameMovies,
		StandardMovieFormat:    settings.StandardMovieFormat,
		MovieFolderFormat:      settings.MovieFolderFormat,
		ColonReplacement:       settings.ColonReplacement,
		ImportExtraFiles:       settings.ImportExtraFiles,
		ExtraFileExtensions:    strings.Join(settings.ExtraFileExtensions, ","),
		UnmonitorDeletedMovies: settings.UnmonitorDeletedMovies,
		RecycleBinPath:         settings.RecycleBinPath,
		RecycleBinCleanupDays:  int64(settings.RecycleBinCleanupDays),
	})
	if err != nil {
		return Settings{}, fmt.Errorf("media_management: update: %w", err)
	}
	after := fromRow(row)
	if beforeErr == nil {
		s.logger.InfoContext(ctx, "media management settings changed", applog.Diff(
			"rename_movies", before.RenameMovies, after.RenameMovies,
			"standard_movie_format", before.StandardMovieFormat, after.StandardMovieFormat,
			"movie_folder_format", before.MovieFolderFormat, after.MovieFolderFormat,
			"colon_replacement", before.ColonReplacement, after.ColonReplacement,
			"import_extra_files", before.ImportExtraFiles, after.ImportExtraFiles,
			"extra_file_extensions", before.ExtraFileExtensions, after.ExtraFileExtensions,
			"unmonitor_deleted_movies", before.UnmonitorDeletedMovies, after.UnmonitorDeletedMovies,
			"recycle_bin_path", before.RecycleBinPath, after.RecycleBinPath,
			"recycle_bin_cleanup_days", before.RecycleBinCleanupDays, after.RecycleBinCleanupDays,
		)...)
	}
	return after, nil
}

// fromRow converts a DB row to a Settings value.
func fromRow(row dbgen.MediaManagement) Settings {
	return Settings{
		RenameMovies:           row.RenameMovies,
		StandardMovieFormat:    row.StandardMovieFormat,
		MovieFolderFormat:      row.MovieFolderFormat,
		ColonReplacement:       row.ColonReplacement,
		ImportExtraFiles:       row.ImportExtraFiles,
		ExtraFileExtensions:    parseExtensions(row.ExtraFileExtensions),
		UnmonitorDeletedMovies: row.UnmonitorDeletedMovies,
		RecycleBinPath:         row.RecycleBinPath,
		RecycleBinCleanupDays:  int(row.RecycleBinCleanupDays),
	}
}

// parseExtensions splits a comma-separated extension string, trims whitespace,
// and drops empty tokens.
func parseExtensions(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
