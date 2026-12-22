package movie_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/beacon-stack/prism/internal/core/movie"
	"github.com/beacon-stack/prism/internal/core/recyclebin"
	"github.com/beacon-stack/prism/internal/testutil"
)

// fakeBin moves files into a folder, as the recycle bin does, or says
// there is no bin.
type fakeBin struct {
	dir   string
	fail  map[string]bool
	moved []string
}

func (b *fakeBin) Recycle(_ context.Context, path, root string) (string, error) {
	if b.dir == "" {
		return "", recyclebin.ErrNoBin
	}
	if b.fail[path] {
		return "", errors.New("disk full")
	}
	rel, _ := filepath.Rel(root, path)
	dest := filepath.Join(b.dir, rel)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}
	b.moved = append(b.moved, path)
	return dest, os.Rename(path, dest)
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

const release = "Inception.2010.1080p.BluRay-GRP"

// The named clutter goes to the bin; the movie, its subtitle and files
// not named stay. Folders left empty go too, the movie's folder never.
func TestCleanup_MovesTheNamedClutterToTheBin(t *testing.T) {
	e := newFolderEnv(t, "")
	video := e.track(e.movieID, release+"/inception.mkv")
	sub := e.write(release + "/inception.en.srt")
	kept := e.write(release + "/poster.jpg")
	junk := []string{
		e.write(release + "/RARBG.txt"),
		e.write(release + "/Sample/sample.mkv"),
		e.write(release + "/inception-sample.mkv"),
		e.write(release + "/Proof/shots/a.jpg"),
		e.write(release + "/inception.rar"),
	}
	bin := &fakeBin{dir: t.TempDir()}

	res, err := e.svc.Cleanup(context.Background(), e.movieID, junk, bin)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Removed) != len(junk) || len(res.Failed) != 0 {
		t.Fatalf("removed %v, failed %v; want all %d removed", res.Removed, res.Failed, len(junk))
	}
	for _, p := range junk {
		if exists(p) {
			t.Errorf("%s is still there", p)
		}
	}
	for _, p := range []string{video, sub, kept} {
		if !exists(p) {
			t.Errorf("%s is gone; it was not named", p)
		}
	}
	for _, dir := range []string{"Sample", "Proof/shots", "Proof"} {
		if exists(filepath.Join(e.root, release, dir)) {
			t.Errorf("the empty folder %s was left", dir)
		}
	}
	if !exists(filepath.Join(bin.dir, release, "RARBG.txt")) {
		t.Error("RARBG.txt is not in the bin under its folder")
	}
}

// One file that fails a check refuses the whole request, and nothing
// is moved: not the bad file, and not the good one named with it.
func TestCleanup_OneBadPathRefusesEverything(t *testing.T) {
	cases := map[string]struct {
		make func(e *folderEnv) string
		want string
	}{
		"the movie's own file":              {func(e *folderEnv) string { return filepath.Join(e.root, release, "inception.mkv") }, "a movie's file"},
		"a subtitle":                        {func(e *folderEnv) string { return e.write(release + "/inception.en.srt") }, "subtitles"},
		"a video that is not a sample":      {func(e *folderEnv) string { return e.write(release + "/extras/making-of.mkv") }, "sample"},
		"a title with sample inside a word": {func(e *folderEnv) string { return e.write(release + "/resampled.mkv") }, "sample"},
		"a file in another folder":          {func(e *folderEnv) string { return e.write("Other (2001)/notes.txt") }, "not inside"},
		"a file in the library folder":      {func(e *folderEnv) string { return e.write("notes.txt") }, "not inside"},
		"a path that climbs out": {func(e *folderEnv) string {
			e.write("Other (2001)/notes.txt")
			return filepath.Join(e.root, release) + "/../Other (2001)/notes.txt"
		}, "plain absolute"},
		"a folder": {func(e *folderEnv) string {
			e.write(release + "/Proof/a.jpg")
			return filepath.Join(e.root, release, "Proof")
		}, "regular file"},
		"a file that is gone": {func(e *folderEnv) string { return filepath.Join(e.root, release, "gone.txt") }, "not there"},
		"a symlink": {func(e *folderEnv) string {
			target := e.write("Other (2001)/notes.txt")
			link := filepath.Join(e.root, release, "notes.txt")
			if err := os.Symlink(target, link); err != nil {
				e.t.Fatal(err)
			}
			return link
		}, "regular file"},
		"a file behind a linked folder": {func(e *folderEnv) string {
			e.write("Other (2001)/notes.txt")
			if err := os.Symlink(filepath.Join(e.root, "Other (2001)"), filepath.Join(e.root, release, "linked")); err != nil {
				e.t.Fatal(err)
			}
			return filepath.Join(e.root, release, "linked", "notes.txt")
		}, "link"},
	}
	for name, c := range cases {
		e := newFolderEnv(t, "")
		e.track(e.movieID, release+"/inception.mkv")
		good := e.write(release + "/RARBG.txt")
		bad := c.make(e)
		bin := &fakeBin{dir: t.TempDir()}

		_, err := e.svc.Cleanup(context.Background(), e.movieID, []string{good, bad}, bin)
		var refused *movie.CleanupRefusedError
		if !errors.As(err, &refused) || !strings.Contains(refused.Reason, c.want) {
			t.Errorf("%s: err = %v; want a refusal saying %q", name, err, c.want)
		}
		if len(bin.moved) != 0 || !exists(good) {
			t.Errorf("%s: %v was moved; want nothing", name, bin.moved)
		}
	}
}

// A movie without a folder of its own gets nothing removed.
func TestCleanup_NeedsAFolderOfTheMoviesOwn(t *testing.T) {
	cases := map[string]func(e *folderEnv) string{
		"loose in the library": func(e *folderEnv) string {
			e.track(e.movieID, "inception.mkv")
			return e.write("RARBG.txt")
		},
		"nested deeper": func(e *folderEnv) string {
			e.track(e.movieID, "Nolan/"+release+"/inception.mkv")
			return e.write("Nolan/" + release + "/RARBG.txt")
		},
		"shared with another movie": func(e *folderEnv) string {
			e.track(e.movieID, "Pack/inception.mkv")
			other := testutil.SeedMovieInLibrary(e.t, e.q, e.lib.ID, e.lib.DefaultQualityProfileID, testutil.WithTMDBID(2))
			e.track(other.ID, "Pack/other/tenet.mkv")
			return e.write("Pack/RARBG.txt")
		},
	}
	for name, makeJunk := range cases {
		e := newFolderEnv(t, "")
		junk := makeJunk(e)
		bin := &fakeBin{dir: t.TempDir()}
		_, err := e.svc.Cleanup(context.Background(), e.movieID, []string{junk}, bin)
		var refused *movie.CleanupRefusedError
		if !errors.As(err, &refused) || !exists(junk) || len(bin.moved) != 0 {
			t.Errorf("%s: err = %v, moved %v; want a refusal and nothing moved", name, err, bin.moved)
		}
	}
}

func TestCleanup_NoBinOrNoMovieOrNoFiles(t *testing.T) {
	e := newFolderEnv(t, "")
	e.track(e.movieID, release+"/inception.mkv")
	junk := e.write(release + "/RARBG.txt")
	ctx := context.Background()

	if _, err := e.svc.Cleanup(ctx, e.movieID, []string{junk}, &fakeBin{}); !errors.Is(err, recyclebin.ErrNoBin) || !exists(junk) {
		t.Errorf("no bin: err = %v; want ErrNoBin and the file left", err)
	}
	if _, err := e.svc.Cleanup(ctx, "no-such-movie", []string{junk}, &fakeBin{dir: t.TempDir()}); !errors.Is(err, movie.ErrNotFound) {
		t.Errorf("unknown movie: err = %v; want ErrNotFound", err)
	}
	var refused *movie.CleanupRefusedError
	if _, err := e.svc.Cleanup(ctx, e.movieID, nil, &fakeBin{dir: t.TempDir()}); !errors.As(err, &refused) {
		t.Errorf("no paths: err = %v; want a refusal", err)
	}
}

// A file that cannot be moved is reported; the others still go.
func TestCleanup_SaysWhichFilesCouldNotBeMoved(t *testing.T) {
	e := newFolderEnv(t, "")
	e.track(e.movieID, release+"/inception.mkv")
	a, b := e.write(release+"/a.txt"), e.write(release+"/b.txt")
	bin := &fakeBin{dir: t.TempDir(), fail: map[string]bool{a: true}}
	res, err := e.svc.Cleanup(context.Background(), e.movieID, []string{a, b}, bin)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Failed) != 1 || res.Failed[0].Path != a || len(res.Removed) != 1 || res.Removed[0] != b || !exists(a) {
		t.Errorf("removed %v, failed %v; want b removed and a reported", res.Removed, res.Failed)
	}
}
