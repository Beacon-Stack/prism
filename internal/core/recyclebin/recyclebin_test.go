package recyclebin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/beacon-stack/prism/internal/core/mediamanagement"
)

type fakeSettings struct {
	st  mediamanagement.Settings
	err error
}

func (f *fakeSettings) Get(context.Context) (mediamanagement.Settings, error) { return f.st, f.err }

type fixture struct {
	svc   *Service
	mm    *fakeSettings
	root  string // library root
	bin   string
	clock time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	f := &fixture{
		mm:    &fakeSettings{},
		root:  filepath.Join(dir, "movies"),
		bin:   filepath.Join(dir, "recycle"),
		clock: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC),
	}
	f.mm.st.RecycleBinPath = f.bin
	f.mm.st.RecycleBinCleanupDays = 7
	f.svc = New(f.mm, nil)
	f.svc.now = func() time.Time { return f.clock }
	return f
}

func write(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil { //nolint:gosec // a stand-in for a media file
		t.Fatal(err)
	}
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func TestRecycle_MovesIntoBinKeepingFolders(t *testing.T) {
	f := newFixture(t)
	file := filepath.Join(f.root, "Heat (1995)", "Heat.mkv")
	write(t, file, "old")

	dest, err := f.svc.Recycle(context.Background(), file, f.root)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(f.bin, "Heat (1995)", "Heat.mkv")
	if dest != want {
		t.Fatalf("recycled to %s, want %s", dest, want)
	}
	if exists(file) {
		t.Fatal("original still in the library")
	}
	if got, _ := os.ReadFile(want); string(got) != "old" { //nolint:gosec // test file
		t.Fatalf("recycled content = %q", got)
	}
	if info, _ := os.Stat(want); !info.ModTime().Equal(f.clock) {
		t.Errorf("mtime = %v, want the recycle time", info.ModTime())
	}

	// The same name again keeps both.
	write(t, file, "older")
	dest2, err := f.svc.Recycle(context.Background(), file, f.root)
	if err != nil || dest2 != filepath.Join(f.bin, "Heat (1995)", "Heat (2).mkv") {
		t.Fatalf("second recycle = %s, %v", dest2, err)
	}
	if got, _ := os.ReadFile(want); string(got) != "old" { //nolint:gosec // test file
		t.Fatal("the first recycled file was overwritten")
	}
}

// With no bin set, nothing is deleted: the file stays and the caller is
// told why.
func TestRecycle_NoBinLeavesTheFile(t *testing.T) {
	f := newFixture(t)
	f.mm.st.RecycleBinPath = "  "
	file := filepath.Join(f.root, "a.mkv")
	write(t, file, "x")
	if _, err := f.svc.Recycle(context.Background(), file, f.root); !errors.Is(err, ErrNoBin) {
		t.Fatalf("err = %v; want ErrNoBin", err)
	}
	if !exists(file) {
		t.Fatal("the file was removed with no recycle bin set")
	}
}

func TestRecycle_SettingsErrorKeepsFile(t *testing.T) {
	f := newFixture(t)
	f.mm.err = errors.New("db down")
	file := filepath.Join(f.root, "a.mkv")
	write(t, file, "x")
	if _, err := f.svc.Recycle(context.Background(), file, f.root); err == nil {
		t.Fatal("no error")
	}
	if !exists(file) {
		t.Fatal("file removed although the recycle bin setting was unknown")
	}
}

func TestRestore_PutsBackAndNeverOverwrites(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	file := filepath.Join(f.root, "Heat (1995)", "Heat.mkv")
	write(t, file, "movie")
	dest, err := f.svc.Recycle(ctx, file, f.root)
	if err != nil {
		t.Fatal(err)
	}
	// The movie's folder may be gone by now.
	if err := os.RemoveAll(filepath.Dir(file)); err != nil {
		t.Fatal(err)
	}

	write(t, file, "something new")
	if err := f.svc.Restore(context.Background(), dest, file); !errors.Is(err, ErrTaken) {
		t.Fatalf("restore over a file = %v; want ErrTaken", err)
	}
	if got, _ := os.ReadFile(file); string(got) != "something new" { //nolint:gosec // test file
		t.Fatal("the file in the way was overwritten")
	}
	if !exists(dest) {
		t.Fatal("the recycled file went missing after a refused restore")
	}

	if err := os.RemoveAll(filepath.Dir(file)); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Restore(context.Background(), dest, file); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(file); string(got) != "movie" || exists(dest) { //nolint:gosec // test file
		t.Fatalf("after restore: content %q, still in bin %v", got, exists(dest))
	}
}

func TestCleanup_DeletesOldFilesAndEmptyFolders(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	oldFile := filepath.Join(f.root, "Old (1990)", "old.mkv")
	newFile := filepath.Join(f.root, "New (2020)", "new.mkv")
	write(t, oldFile, "o")
	write(t, newFile, "n")
	oldDest, _ := f.svc.Recycle(ctx, oldFile, f.root)
	f.clock = f.clock.Add(5 * 24 * time.Hour)
	newDest, _ := f.svc.Recycle(ctx, newFile, f.root)
	f.clock = f.clock.Add(3 * 24 * time.Hour) // old: 8 days, new: 3 days

	n, err := f.svc.Cleanup(ctx)
	if err != nil || n != 1 {
		t.Fatalf("cleanup deleted %d, %v; want 1", n, err)
	}
	if exists(oldDest) || !exists(newDest) {
		t.Fatalf("old exists=%v new exists=%v", exists(oldDest), exists(newDest))
	}
	if exists(filepath.Dir(oldDest)) {
		t.Error("empty folder left behind")
	}

	// 0 days: never cleaned.
	f.mm.st.RecycleBinCleanupDays = 0
	f.clock = f.clock.Add(365 * 24 * time.Hour)
	if n, _ := f.svc.Cleanup(ctx); n != 0 || !exists(newDest) {
		t.Fatal("cleanup ran with a period of 0")
	}

	if n, err := f.svc.Empty(ctx); err != nil || n != 1 || exists(newDest) {
		t.Fatalf("empty: %d, %v", n, err)
	}
}

func TestWithin(t *testing.T) {
	for _, c := range []struct {
		dir, p string
		want   bool
	}{
		{"/movies", "/movies/a.mkv", true},
		{"/movies", "/movies", true},
		{"/movies", "/movies2/a.mkv", false},
		{"/movies", "/a.mkv", false},
	} {
		if got := within(filepath.FromSlash(c.dir), filepath.FromSlash(c.p)); got != c.want {
			t.Errorf("within(%q, %q) = %v", c.dir, c.p, got)
		}
	}
}

// Across filesystems a rename fails with EXDEV and the file is copied.
// The copy must be whole and in the bin before the original name goes,
// and another name of the file (a hard link) keeps the original bytes.
func TestRecycle_AcrossFilesystemsCopiesThenRemoves(t *testing.T) {
	f := newFixture(t)
	f.svc.rename = func(oldpath, newpath string) error {
		return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: syscall.EXDEV}
	}
	file := filepath.Join(f.root, "Heat (1995)", "Heat.mkv")
	other := filepath.Join(f.root, "Heat (1995)", "Heat other.mkv")
	write(t, file, "the movie")
	if err := os.Link(file, other); err != nil {
		t.Fatal(err)
	}

	dest, err := f.svc.Recycle(context.Background(), file, f.root)
	if err != nil {
		t.Fatal(err)
	}
	if exists(file) {
		t.Error("original name still in the library after the copy")
	}
	if got, _ := os.ReadFile(dest); string(got) != "the movie" { //nolint:gosec // test file
		t.Errorf("copy in the bin = %q", got)
	}
	if exists(dest + ".prism-tmp") {
		t.Error("temporary copy left behind")
	}
	if got, _ := os.ReadFile(other); string(got) != "the movie" { //nolint:gosec // test file
		t.Errorf("other name = %q; the copy must not touch it", got)
	}

	// A copy that cannot be made leaves the original where it is.
	write(t, file, "again")
	if err := os.Chmod(filepath.Join(f.bin, "Heat (1995)"), 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(filepath.Join(f.bin, "Heat (1995)"), 0o755) }() //nolint:gosec // test folder
	if _, err := f.svc.Recycle(context.Background(), file, f.root); err == nil && os.Geteuid() != 0 {
		t.Fatal("a failed copy reported success")
	}
	if os.Geteuid() != 0 && !exists(file) {
		t.Error("original removed although the copy failed")
	}
}
