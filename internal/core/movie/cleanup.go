package movie

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/beacon-stack/prism/internal/core/recyclebin"
)

// Recycler moves a file to the recycle bin (recyclebin.Service).
type Recycler interface {
	Recycle(ctx context.Context, path, libraryRoot string) (string, error)
}

// CleanupRefusedError says why a clean-up was refused. Nothing was
// moved.
type CleanupRefusedError struct {
	Path   string
	Reason string
}

func (e *CleanupRefusedError) Error() string {
	if e.Path == "" {
		return e.Reason
	}
	return fmt.Sprintf("%s: %s", e.Path, e.Reason)
}

// CleanupFailure is a file that passed every check and still could not
// be moved to the recycle bin.
type CleanupFailure struct {
	Path   string
	Reason string
}

// CleanupResult is what a clean-up did.
type CleanupResult struct {
	Removed []string
	Failed  []CleanupFailure
}

// subtitleExtensions are never removed by a clean-up: a subtitle beside
// a movie is part of it.
var subtitleExtensions = map[string]bool{
	".srt": true, ".ass": true, ".ssa": true, ".sub": true, ".idx": true,
	".vtt": true, ".sup": true, ".smi": true,
}

// isSample reports whether a video at rel (relative to the movie's
// folder) is a sample clip by its name or its folder.
func isSample(rel string) bool {
	parts := strings.Split(strings.ToLower(filepath.ToSlash(rel)), "/")
	for _, dir := range parts[:len(parts)-1] {
		if dir == "sample" || dir == "samples" {
			return true
		}
	}
	name := strings.TrimSuffix(parts[len(parts)-1], filepath.Ext(parts[len(parts)-1]))
	for _, word := range strings.FieldsFunc(name, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	}) {
		if word == "sample" {
			return true
		}
	}
	return false
}

// Cleanup moves the named clutter in a movie's own folder (release
// notes, sample clips, packed archives, screenshots) to the recycle
// bin. The caller names the files; every one is checked first, and one
// that fails refuses the whole request before anything is moved:
//
//   - it is a regular file in a folder directly in the library that
//     holds no other movie's file, reached through no symlink;
//   - no movie has it as its file;
//   - it is not a subtitle, and a video only when its name or folder
//     says it is a sample.
//
// Folders left empty inside the movie's folder are removed. The movie's
// folder itself is not.
func (s *Service) Cleanup(ctx context.Context, movieID string, paths []string, bin Recycler) (CleanupResult, error) {
	var res CleanupResult
	if len(paths) == 0 {
		return res, &CleanupRefusedError{Reason: "no files were named"}
	}
	movie, err := s.q.GetMovie(ctx, movieID)
	if err != nil {
		return res, ErrNotFound
	}
	lib, err := s.q.GetLibrary(ctx, movie.LibraryID)
	if err != nil {
		return res, fmt.Errorf("loading library %q: %w", movie.LibraryID, err)
	}
	root := filepath.Clean(lib.RootPath)
	files, err := s.q.ListMovieFiles(ctx, movieID)
	if err != nil {
		return res, fmt.Errorf("listing files for movie %q: %w", movieID, err)
	}
	inLibrary, err := s.q.ListMovieFilesByLibrary(ctx, movie.LibraryID)
	if err != nil {
		return res, fmt.Errorf("listing files in library %q: %w", movie.LibraryID, err)
	}
	tracked := make(map[string]bool, len(inLibrary))
	for _, f := range inLibrary {
		tracked[f.Path] = true
	}

	// The movie's own folders: directly in the library, and holding no
	// other movie's file.
	var own []string
	for _, f := range files {
		dir := filepath.Dir(f.Path)
		if filepath.Dir(dir) != root {
			continue
		}
		shared := false
		for _, o := range inLibrary {
			if o.MovieID != movieID && strings.HasPrefix(o.Path, dir+string(filepath.Separator)) {
				shared = true
				break
			}
		}
		if !shared {
			own = append(own, dir)
		}
	}
	if len(own) == 0 {
		return res, &CleanupRefusedError{Reason: "the movie has no folder of its own: its file is loose in the library folder, nested deeper, or shares its folder with another movie"}
	}

	folderOf := map[string]string{}
	for _, p := range paths {
		refuse := func(reason string) (CleanupResult, error) {
			return res, &CleanupRefusedError{Path: p, Reason: reason}
		}
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return refuse("not a plain absolute path")
		}
		folder := ""
		for _, dir := range own {
			if strings.HasPrefix(p, dir+string(filepath.Separator)) {
				folder = dir
			}
		}
		if folder == "" {
			return refuse("not inside the movie's own folder")
		}
		if tracked[p] {
			return refuse("it is a movie's file; remove it through a removal request")
		}
		ext := strings.ToLower(filepath.Ext(p))
		rel := strings.TrimPrefix(p, folder+string(filepath.Separator))
		switch {
		case subtitleExtensions[ext]:
			return refuse("subtitles are not removed by a clean-up")
		case videoExtensions[ext] && !isSample(rel):
			return refuse("a video is removed by a clean-up only when its name or folder says it is a sample")
		}
		info, err := os.Lstat(p)
		if err != nil {
			return refuse("it is not there")
		}
		if !info.Mode().IsRegular() {
			return refuse("not a regular file")
		}
		// A folder on the way that is a symlink would lead elsewhere.
		realDir, err1 := filepath.EvalSymlinks(filepath.Dir(p))
		realFolder, err2 := filepath.EvalSymlinks(folder)
		if err1 != nil || err2 != nil ||
			(realDir != realFolder && !strings.HasPrefix(realDir, realFolder+string(filepath.Separator))) {
			return refuse("it is reached through a link that leads out of the movie's folder")
		}
		folderOf[p] = folder
	}

	for _, p := range paths {
		binPath, err := bin.Recycle(ctx, p, root)
		if err != nil {
			// With no bin nothing can have been moved.
			if errors.Is(err, recyclebin.ErrNoBin) {
				return res, err
			}
			s.logger.WarnContext(ctx, "clutter could not be moved to the recycle bin", "movie_id", movieID, "title", movie.Title, "path", p, "error", err)
			res.Failed = append(res.Failed, CleanupFailure{Path: p, Reason: err.Error()})
			continue
		}
		res.Removed = append(res.Removed, p)
		s.logger.InfoContext(ctx, "clutter moved to the recycle bin on request", "movie_id", movieID, "title", movie.Title, "path", p, "recycled_to", binPath)
		// Folders this left empty, up to but not the movie's folder.
		// os.Remove takes only an empty folder.
		for dir := filepath.Dir(p); dir != folderOf[p]; dir = filepath.Dir(dir) {
			if os.Remove(dir) != nil {
				break
			}
		}
	}
	return res, nil
}
