package removal

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/beacon-stack/prism/pkg/plugin"
)

func (e *env) held() bool {
	e.t.Helper()
	m, err := e.movies.Get(context.Background(), e.movie.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	return m.HeldSince != nil
}

// Removing the movie's last file holds it, keeping its status and
// monitoring; removing one of several files holds nothing.
func TestApprove_HoldsTheMovieOnlyWhenItsLastFileGoes(t *testing.T) {
	e := newEnv(t)
	a := e.writeTracked(filepath.Join(e.lib, "Heat (1995)", "a.mkv"), "12345")
	b := e.writeTracked(filepath.Join(e.lib, "Heat (1995)", "b.mkv"), "12345")

	e.removeOne(a)
	if e.held() {
		t.Fatal("movie held after one of its two files was removed")
	}
	rf := e.removeOne(b)
	if !e.held() {
		t.Fatal("movie not held after its last file was removed")
	}
	m, _ := e.movies.Get(context.Background(), e.movie.ID)
	if m.Status != "downloaded" || !m.Monitored {
		t.Errorf("status %q monitored %v; a hold must not change either", m.Status, m.Monitored)
	}

	// Restoring the file is a person asking for the movie: the hold ends.
	if _, err := e.restore(rf.ID); err != nil {
		t.Fatal(err)
	}
	if e.held() {
		t.Error("movie still held after its file was restored")
	}
}

// A file attached by a library scan ends the hold, as an import does.
func TestHold_EndsWhenAFileArrives(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.removeOne(e.writeTracked(filepath.Join(e.lib, "a.mkv"), "12345"))
	if !e.held() {
		t.Fatal("not held")
	}
	p := e.write(filepath.Join(e.lib, "new.mkv"), "123")
	if err := e.movies.AttachFile(ctx, e.movie.ID, p, 3, plugin.Quality{}); err != nil {
		t.Fatal(err)
	}
	if e.held() {
		t.Error("movie still held after a file for it was attached")
	}
}

// EndHold, the movie page's way to end it.
func TestHold_EndHold(t *testing.T) {
	e := newEnv(t)
	e.removeOne(e.writeTracked(filepath.Join(e.lib, "a.mkv"), "12345"))
	m, err := e.movies.EndHold(context.Background(), e.movie.ID)
	if err != nil || m.HeldSince != nil || e.held() {
		t.Fatalf("EndHold = %+v, %v; held after = %v", m.HeldSince, err, e.held())
	}
	if _, err := e.movies.EndHold(context.Background(), "no-such-movie"); err == nil {
		t.Error("EndHold of an unknown movie: no error")
	}
}
