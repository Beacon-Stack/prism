package removal

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/internal/testutil"
)

type env struct {
	t       *testing.T
	q       *dbgen.Queries
	svc     *Service
	lib     string   // the library folder
	forgot  []string // movie file ids dropped
	outside string   // a folder that is not a library
}

func newEnv(t *testing.T) *env {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, q: testutil.NewTestDB(t), lib: filepath.Join(base, "movies"), outside: filepath.Join(base, "elsewhere")}
	for _, d := range []string{e.lib, e.outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	e.svc = NewService(e.q,
		func(context.Context) ([]string, error) { return []string{e.lib}, nil },
		func(_ context.Context, id string) error { e.forgot = append(e.forgot, id); return nil },
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	return e
}

func (e *env) write(path, content string) string {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil { //nolint:gosec // a stand-in for a media file
		e.t.Fatal(err)
	}
	return path
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func refused(err error) string {
	var r *RefusedError
	if errors.As(err, &r) {
		return r.Reason
	}
	return ""
}

func TestCreate_AcceptsOnlyAFileInsideALibraryThatMatches(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	good := e.write(filepath.Join(e.lib, "Heat (1995)", "Heat.mkv"), "12345")
	stray := e.write(filepath.Join(e.outside, "secret.txt"), "12345")
	link := filepath.Join(e.lib, "link.mkv")
	if err := os.Symlink(stray, link); err != nil {
		t.Fatal(err)
	}
	sneaky := filepath.Join(e.lib, "sneaky")
	if err := os.Symlink(e.outside, sneaky); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		in   NewRequest
		want string // part of the refusal
	}{
		"outside every library":        {NewRequest{Path: stray, SizeBytes: 5}, "not inside"},
		"a symlink":                    {NewRequest{Path: link, SizeBytes: 5}, "not an ordinary file"},
		"through a symlinked folder":   {NewRequest{Path: filepath.Join(sneaky, "secret.txt"), SizeBytes: 5}, "not inside"},
		"dot-dot out of the library":   {NewRequest{Path: e.lib + "/../elsewhere/secret.txt", SizeBytes: 5}, "plain absolute path"},
		"a relative path":              {NewRequest{Path: "Heat.mkv", SizeBytes: 5}, "plain absolute path"},
		"a folder":                     {NewRequest{Path: filepath.Dir(good), SizeBytes: 5}, "not an ordinary file"},
		"a file that is not there":     {NewRequest{Path: filepath.Join(e.lib, "nope.mkv"), SizeBytes: 5}, "not there"},
		"another size":                 {NewRequest{Path: good, SizeBytes: 6}, "changed"},
		"another modification time":    {NewRequest{Path: good, SizeBytes: 5, ModifiedAtNs: 1}, "changed"},
		"an unknown reason":            {NewRequest{Path: good, SizeBytes: 5, Reason: "because"}, "unknown reason"},
		"identical without the keeper": {NewRequest{Path: good, SizeBytes: 5, Reason: ReasonDuplicateIdentical}, "needs the path"},
		"keeping the file itself":      {NewRequest{Path: good, SizeBytes: 5, KeepPath: good}, "the file itself"},
		"a keeper outside the library": {NewRequest{Path: good, SizeBytes: 5, KeepPath: stray}, "copy to keep"},
	} {
		_, err := e.svc.Create(ctx, tc.in)
		if got := refused(err); !strings.Contains(got, tc.want) {
			t.Errorf("%s: refusal = %q (%v); want it to say %q", name, got, err, tc.want)
		}
	}
	if n, _ := e.svc.CountPending(ctx); n != 0 {
		t.Fatalf("%d requests stored by refused calls", n)
	}

	r, err := e.svc.Create(ctx, NewRequest{Path: good, SizeBytes: 5, Reason: ReasonDuplicateTitle, RequestedBy: "atlas"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != StatusPending || r.MovieFileID != "" {
		t.Errorf("request = %+v; want pending, untracked", r)
	}
	// Marking it again gives the same request back.
	again, err := e.svc.Create(ctx, NewRequest{Path: good, SizeBytes: 5})
	if err != nil || again.ID != r.ID {
		t.Errorf("second mark = %q, %v; want the first request %q", again.ID, err, r.ID)
	}
	// Marking removes nothing.
	if !exists(good) {
		t.Fatal("marking a file removed it")
	}
}

func TestRemove_UntrackedFile(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	path := e.write(filepath.Join(e.lib, "Heat.1995.720p", "Heat.mkv"), "12345")
	r, err := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Remove(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	if exists(path) {
		t.Fatal("the file is still there")
	}
	got, _ := e.svc.Get(ctx, r.ID)
	if got.Status != StatusRemoved || got.ResolvedAt == nil {
		t.Errorf("request = %+v; want removed", got)
	}
	if len(e.forgot) != 0 {
		t.Errorf("forgot %v; an untracked file has no record to drop", e.forgot)
	}
	if err := e.svc.Remove(ctx, r.ID); !errors.Is(err, ErrNotPending) {
		t.Errorf("removing twice: %v; want ErrNotPending", err)
	}
}

func TestRemove_TrackedFileAlsoDropsItsRecord(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	movie := testutil.SeedMovie(t, e.q)
	path := e.write(filepath.Join(e.lib, "Heat (1995)", "Heat.mkv"), "12345")
	mf, err := e.q.CreateMovieFile(ctx, dbgen.CreateMovieFileParams{
		ID: "mf1", MovieID: movie.ID, Path: path, SizeBytes: 5, QualityJson: "{}", ImportedAt: "2026-01-01T00:00:00Z", IndexedAt: "2026-01-01T00:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	r, err := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5})
	if err != nil {
		t.Fatal(err)
	}
	if r.MovieFileID != mf.ID || r.MovieTitle != movie.Title || !r.OnlyFile {
		t.Errorf("request = %+v; want it tied to the movie, as its only file", r)
	}
	if err := e.svc.Remove(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	if exists(path) || len(e.forgot) != 1 || e.forgot[0] != mf.ID {
		t.Errorf("file there = %v, forgot = %v; want the file gone and its record dropped", exists(path), e.forgot)
	}
}

// The request may be days old. What it says is checked again before
// anything is removed, and a refusal leaves the request open.
func TestRemove_ChecksAgain(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	changed := e.write(filepath.Join(e.lib, "a.mkv"), "12345")
	r1, _ := e.svc.Create(ctx, NewRequest{Path: changed, SizeBytes: 5})
	e.write(changed, "a longer file")

	copyPath := e.write(filepath.Join(e.lib, "copy.mkv"), "same bytes")
	keep := e.write(filepath.Join(e.lib, "keep.mkv"), "same bytes")
	r2, _ := e.svc.Create(ctx, NewRequest{Path: copyPath, SizeBytes: 10, Reason: ReasonDuplicateIdentical, KeepPath: keep})
	e.write(keep, "SAME bytes") // same size, other content

	orphan := e.write(filepath.Join(e.lib, "orphan.mkv"), "12345")
	kept := e.write(filepath.Join(e.lib, "kept.mkv"), "abc")
	r3, _ := e.svc.Create(ctx, NewRequest{Path: orphan, SizeBytes: 5, Reason: ReasonDuplicateTitle, KeepPath: kept})
	if err := os.Remove(kept); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		id, path, want string
	}{
		"the file changed":            {r1.ID, changed, "changed"},
		"the copies are not the same": {r2.ID, copyPath, "not identical"},
		"the copy to keep is gone":    {r3.ID, orphan, "copy to keep is not there"},
	} {
		err := e.svc.Remove(ctx, tc.id)
		if got := refused(err); !strings.Contains(got, tc.want) {
			t.Errorf("%s: refusal = %q (%v); want it to say %q", name, got, err, tc.want)
		}
		if !exists(tc.path) {
			t.Errorf("%s: the file was removed", name)
		}
		if got, _ := e.svc.Get(ctx, tc.id); got.Status != StatusPending || got.LastError == "" {
			t.Errorf("%s: request = %+v; want still pending, with the reason", name, got)
		}
	}
}

func TestRemove_IdenticalCopyIsComparedInFullThenRemoved(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	big := strings.Repeat("x", 3<<20)
	copyPath := e.write(filepath.Join(e.lib, "copy.mkv"), big)
	keep := e.write(filepath.Join(e.lib, "keep.mkv"), big)
	r, err := e.svc.Create(ctx, NewRequest{Path: copyPath, SizeBytes: int64(len(big)), Reason: ReasonDuplicateIdentical, KeepPath: keep})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Remove(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	if exists(copyPath) || !exists(keep) {
		t.Fatalf("copy there = %v, keeper there = %v; want only the keeper", exists(copyPath), exists(keep))
	}
}

func TestDismiss_KeepsTheFile(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	path := e.write(filepath.Join(e.lib, "a.mkv"), "12345")
	r, _ := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5})
	if err := e.svc.Dismiss(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.svc.Get(ctx, r.ID); got.Status != StatusDismissed || !exists(path) {
		t.Errorf("request = %+v, file there = %v", got, exists(path))
	}
	if n, _ := e.svc.CountPending(ctx); n != 0 {
		t.Errorf("pending = %d; want 0", n)
	}
	// It can be marked afresh later.
	if again, err := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5}); err != nil || again.ID == r.ID {
		t.Errorf("marking again: %q, %v; want a new request", again.ID, err)
	}
	if err := e.svc.Remove(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown id: %v", err)
	}
}
