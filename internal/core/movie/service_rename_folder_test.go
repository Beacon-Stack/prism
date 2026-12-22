package movie_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/beacon-stack/prism/internal/core/movie"
	"github.com/beacon-stack/prism/internal/core/renamer"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/internal/events"
	"github.com/beacon-stack/prism/internal/testutil"
	"github.com/beacon-stack/prism/pkg/plugin"
)

// folderEnv is a library in a temp folder holding the movie Inception
// (2010), with whatever files a test puts there.
type folderEnv struct {
	t       *testing.T
	q       *dbgen.Queries
	svc     *movie.Service
	root    string
	lib     dbgen.Library
	movieID string
}

func newFolderEnv(t *testing.T, folderFormat string) *folderEnv {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	q := testutil.NewTestDB(t)
	profile := testutil.SeedQualityProfile(t, q)
	params := dbgen.CreateLibraryParams{
		ID: uuid.New().String(), Name: "Movies", RootPath: root, DefaultQualityProfileID: profile.ID,
		MinFreeSpaceGb: 5, TagsJson: "[]", CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-01T00:00:00Z",
	}
	if folderFormat != "" {
		params.FolderFormat = &folderFormat
	}
	lib, err := q.CreateLibrary(context.Background(), params)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	e := &folderEnv{t: t, q: q, root: root, lib: lib, svc: movie.NewService(q, nil, events.New(logger), logger)}
	e.movieID = testutil.SeedMovieInLibrary(t, q, lib.ID, profile.ID).ID
	return e
}

// write makes a file below the library folder.
func (e *folderEnv) write(rel string) string {
	e.t.Helper()
	p := filepath.Join(e.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		e.t.Fatal(err)
	}
	return p
}

// track makes a file and attaches it to a movie.
func (e *folderEnv) track(movieID, rel string) string {
	e.t.Helper()
	p := e.write(rel)
	if err := e.svc.AttachFile(context.Background(), movieID, p, 1, plugin.Quality{Name: "Bluray-1080p"}); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *folderEnv) rename(scope movie.RenameScope, dryRun bool) (movie.RenameResult, error) {
	return e.svc.Rename(context.Background(), e.movieID, movie.RenameSettings{
		Format: renamer.DefaultFileFormat, ColonReplacement: renamer.ColonDelete,
		FolderFormat: renamer.DefaultFolderFormat, Scope: scope,
	}, dryRun)
}

func (e *folderEnv) exists(rel string) bool {
	_, err := os.Lstat(filepath.Join(e.root, rel))
	return err == nil
}

// paths returns the tracked paths of the movie, relative to the library.
func (e *folderEnv) paths() string {
	e.t.Helper()
	files, err := e.svc.ListFiles(context.Background(), e.movieID)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, f := range files {
		out = append(out, strings.TrimPrefix(f.Path, e.root+"/"))
	}
	return strings.Join(out, " | ")
}

const (
	oldFolder = "Inception.2010.1080p.BluRay.x264-GRP"
	oldFile   = oldFolder + "/inception.2010.1080p.bluray.x264-grp.mkv"
	newFolder = "Inception (2010)"
	newName   = "Inception (2010) Bluray-1080p.mkv"
)

func TestRename_ScopeDecidesWhatChanges(t *testing.T) {
	for _, c := range []struct {
		scope  movie.RenameScope
		want   string
		folder bool
	}{
		{movie.RenameFile, oldFolder + "/" + newName, false},
		{"", oldFolder + "/" + newName, false}, // no scope: the file name only, as before scopes existed
		{movie.RenameFolder, newFolder + "/inception.2010.1080p.bluray.x264-grp.mkv", true},
		{movie.RenameBoth, newFolder + "/" + newName, true},
	} {
		e := newFolderEnv(t, "")
		old := e.track(e.movieID, oldFile)
		e.write(oldFolder + "/inception.2010.1080p.bluray.x264-grp.en.srt")
		e.write(oldFolder + "/Subs/French.srt")

		// A dry run says the same and changes nothing.
		dry, err := e.rename(c.scope, true)
		if err != nil {
			t.Fatalf("%q dry run: %v", c.scope, err)
		}
		if len(dry.Items) != 1 || dry.Items[0].OldPath != old || dry.Items[0].NewPath != filepath.Join(e.root, c.want) {
			t.Errorf("%q dry run: items = %+v; want %s", c.scope, dry.Items, c.want)
		}
		if (len(dry.Folders) == 1) != c.folder {
			t.Errorf("%q dry run: folders = %+v; want a folder move: %v", c.scope, dry.Folders, c.folder)
		}
		if !e.exists(oldFile) || e.paths() != oldFile {
			t.Fatalf("%q: a dry run changed the disk or the database", c.scope)
		}

		res, err := e.rename(c.scope, false)
		if err != nil {
			t.Fatalf("%q: %v", c.scope, err)
		}
		if len(res.Items) != 1 || res.Items[0].NewPath != filepath.Join(e.root, c.want) || (len(res.Folders) == 1) != c.folder {
			t.Errorf("%q: result = %+v; want %s", c.scope, res, c.want)
		}
		if !e.exists(c.want) || e.exists(oldFile) || e.paths() != c.want {
			t.Errorf("%q: on disk %v, old still there %v, database %q; want %s", c.scope, e.exists(c.want), e.exists(oldFile), e.paths(), c.want)
		}
		if c.folder {
			// Everything in the folder goes with it, names untouched.
			if e.exists(oldFolder) || !e.exists(newFolder+"/inception.2010.1080p.bluray.x264-grp.en.srt") || !e.exists(newFolder+"/Subs/French.srt") {
				t.Errorf("%q: the folder's other files did not move with it", c.scope)
			}
			if res.Folders[0].OldPath != filepath.Join(e.root, oldFolder) || res.Folders[0].NewPath != filepath.Join(e.root, newFolder) {
				t.Errorf("%q: folders = %+v", c.scope, res.Folders)
			}
		}
		m, err := e.svc.Get(context.Background(), e.movieID)
		if err != nil {
			t.Fatal(err)
		}
		if m.Path != filepath.Join(e.root, c.want) {
			t.Errorf("%q: movie.Path = %q; want it to follow the file", c.scope, m.Path)
		}
		// Asked again, there is nothing left to do.
		if again, err := e.rename(c.scope, true); err != nil || len(again.Items) != 0 || len(again.Folders) != 0 {
			t.Errorf("%q: a second run would still change %+v (err %v)", c.scope, again, err)
		}
	}
}

// A file lying loose in the library folder is moved into the movie's
// folder; the library folder itself is never renamed.
func TestRename_LooseFileGoesIntoTheMoviesFolder(t *testing.T) {
	e := newFolderEnv(t, "")
	e.track(e.movieID, "inception.2010.mkv")
	e.write("Other.Movie.2011.mkv")
	res, err := e.rename(movie.RenameBoth, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Folders) != 0 || e.paths() != newFolder+"/"+newName || !e.exists(newFolder+"/"+newName) {
		t.Errorf("result %+v, database %q; want the file moved into %s and no folder renamed", res, e.paths(), newFolder)
	}
	if !e.exists("Other.Movie.2011.mkv") {
		t.Error("another file in the library folder was touched")
	}
}

// A folder that holds another title is not this movie's to rename. The
// file name can still change.
func TestRename_SharedOrNestedFolderIsLeft(t *testing.T) {
	cases := map[string]func(e *folderEnv) string{
		"a video Prism does not track": func(e *folderEnv) string {
			e.write("Pack/other.movie.2011.mkv")
			return "Pack/inception.mkv"
		},
		"another movie's file": func(e *folderEnv) string {
			other := testutil.SeedMovieInLibrary(e.t, e.q, e.lib.ID, e.lib.DefaultQualityProfileID, testutil.WithTMDBID(2))
			e.track(other.ID, "Pack/sub/other.movie.2011.mkv")
			return "Pack/inception.mkv"
		},
		"a folder inside a folder": func(e *folderEnv) string {
			return "Collection/" + oldFile
		},
	}
	for name, setup := range cases {
		e := newFolderEnv(t, "")
		rel := setup(e)
		e.track(e.movieID, rel)
		want := filepath.Join(filepath.Dir(rel), newName)

		if dry, err := e.rename(movie.RenameFolder, true); err != nil || len(dry.Items) != 0 || len(dry.Folders) != 0 {
			t.Errorf("%s: folder scope would change %+v (err %v); want nothing", name, dry, err)
		}
		res, err := e.rename(movie.RenameBoth, false)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(res.Folders) != 0 || e.paths() != want || !e.exists(want) {
			t.Errorf("%s: result %+v, database %q; want only the file renamed, to %s", name, res, e.paths(), want)
		}
	}
}

// Nothing is overwritten or merged: when the movie's folder is already
// there, the old folder and its file stay exactly as they were.
func TestRename_TargetFolderExists(t *testing.T) {
	e := newFolderEnv(t, "")
	e.track(e.movieID, oldFile)
	e.write(newFolder + "/poster.jpg")
	res, err := e.rename(movie.RenameBoth, false)
	if err == nil || !strings.Contains(err.Error(), "target folder exists") {
		t.Fatalf("err = %v; want it to say the target folder exists", err)
	}
	if len(res.Items) != 0 || len(res.Folders) != 0 || !e.exists(oldFile) || e.paths() != oldFile {
		t.Errorf("result %+v, database %q; want nothing done", res, e.paths())
	}
}

// When the folder moves but the file then cannot be renamed, the file
// is reported, and recorded, where it now is.
func TestRename_FolderMovedButFileNameTaken(t *testing.T) {
	e := newFolderEnv(t, "")
	e.track(e.movieID, oldFile)
	// Something takes the final name just after the folder has moved.
	e.svc.SetRenameFunc(func(from, to string) error {
		if err := os.Rename(from, to); err != nil {
			return err
		}
		if filepath.Base(to) == newFolder {
			return os.WriteFile(filepath.Join(to, newName), []byte("in the way"), 0o644)
		}
		return nil
	})
	res, err := e.rename(movie.RenameBoth, false)
	if err == nil || !strings.Contains(err.Error(), "target exists") {
		t.Fatalf("err = %v; want it to say the target exists", err)
	}
	now := newFolder + "/inception.2010.1080p.bluray.x264-grp.mkv"
	if len(res.Items) != 1 || res.Items[0].NewPath != filepath.Join(e.root, now) || len(res.Folders) != 1 || e.paths() != now {
		t.Errorf("result %+v, database %q; want the file reported and recorded at %s", res, e.paths(), now)
	}
}

// The library's own folder format wins over the general one, as on import.
func TestRename_LibraryFolderFormatWins(t *testing.T) {
	e := newFolderEnv(t, "{Movie Title} [{Release Year}]")
	e.track(e.movieID, oldFile)
	if _, err := e.rename(movie.RenameFolder, false); err != nil {
		t.Fatal(err)
	}
	if want := "Inception [2010]/inception.2010.1080p.bluray.x264-grp.mkv"; e.paths() != want {
		t.Errorf("database %q; want %s", e.paths(), want)
	}
}
