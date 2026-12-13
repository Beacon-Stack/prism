package api_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/internal/testutil"
)

// Marking a file removes nothing; removing it is a second, separate call
// that moves it to the recycle bin. All need a key, an untracked file or
// one outside every library is refused, and with no recycle bin nothing
// is removed.
func TestIntegration_RemovalRequests(t *testing.T) {
	q := testutil.NewTestDB(t)
	h := newIntegrationRouterFromDB(t, q)
	profile := testutil.SeedQualityProfile(t, q)

	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	libDir, binDir := filepath.Join(base, "movies"), filepath.Join(base, "recycle")
	if err := os.MkdirAll(libDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if rec := do(t, h, http.MethodPost, "/api/v1/libraries", map[string]any{
		"name": "Movies", "root_path": libDir, "default_quality_profile_id": profile.ID,
		"min_free_space_gb": 0, "tags": []string{},
	}); rec.Code != http.StatusCreated {
		t.Fatalf("creating the library = %d; body: %s", rec.Code, rec.Body)
	}
	inside := filepath.Join(libDir, "Heat (1995)", "Heat.1995.720p.mkv")
	untracked := filepath.Join(libDir, "Other.mkv")
	outside := filepath.Join(base, "notes.txt")
	for _, p := range []string{inside, untracked, outside} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("12345"), 0o644); err != nil { //nolint:gosec // a stand-in for a media file
			t.Fatal(err)
		}
	}
	movie := testutil.SeedMovie(t, q)
	if _, err := q.CreateMovieFile(context.Background(), dbgen.CreateMovieFileParams{
		ID: "mf1", MovieID: movie.ID, Path: inside, SizeBytes: 5, QualityJson: "{}",
		ImportedAt: "2026-01-01T00:00:00Z", IndexedAt: "2026-01-01T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{
		"/api/v1/removal-requests", "/api/v1/removal-requests/x/remove", "/api/v1/removal-requests/x/dismiss",
		"/api/v1/removed-files/x/restore", "/api/v1/recycle-bin/empty",
	} {
		if rec := doNoAuth(t, h, http.MethodPost, path, nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("POST %s without a key = %d; want 401", path, rec.Code)
		}
	}
	for _, path := range []string{"/api/v1/removal-requests", "/api/v1/removed-files"} {
		if rec := doNoAuth(t, h, http.MethodGet, path, nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s without a key = %d; want 401", path, rec.Code)
		}
	}

	for name, body := range map[string]map[string]any{
		"outside the library": {"path": outside, "size_bytes": 5},
		"not tracked":         {"path": untracked, "size_bytes": 5},
	} {
		if rec := do(t, h, http.MethodPost, "/api/v1/removal-requests", body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("marking a file %s = %d; want 422; body: %s", name, rec.Code, rec.Body)
		}
	}

	rec := do(t, h, http.MethodPost, "/api/v1/removal-requests", map[string]any{
		"path": inside, "size_bytes": 5, "reason": "duplicate_title", "requested_by": "atlas",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("marking a file = %d; body: %s", rec.Code, rec.Body)
	}
	var made map[string]any
	mustDecode(t, rec, &made)
	id, _ := made["id"].(string)
	if made["link_count"] != float64(1) {
		t.Errorf("link_count = %v; want 1", made["link_count"])
	}
	if also, ok := made["also_paths"].([]any); !ok || len(also) != 0 {
		t.Errorf("also_paths = %v; want []", made["also_paths"])
	}
	if _, ok := made["names_elsewhere"]; ok {
		t.Errorf("names_elsewhere = %v on a file with one name; want it left out", made["names_elsewhere"])
	}

	// No recycle bin yet: refused, nothing removed.
	if rec := do(t, h, http.MethodPost, "/api/v1/removal-requests/"+id+"/remove", nil); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("removing with no recycle bin = %d; want 422; body: %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(inside); err != nil {
		t.Fatalf("the file was removed with no recycle bin: %v", err)
	}

	// A bin inside a library is refused; one outside is kept.
	var mm map[string]any
	mustDecode(t, do(t, h, http.MethodGet, "/api/v1/media-management", nil), &mm)
	mm["recycle_bin_path"] = filepath.Join(libDir, "bin")
	if rec := do(t, h, http.MethodPut, "/api/v1/media-management", mm); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a recycle bin inside the library = %d; want 422", rec.Code)
	}
	mm["recycle_bin_path"] = binDir
	if rec := do(t, h, http.MethodPut, "/api/v1/media-management", mm); rec.Code != http.StatusOK {
		t.Fatalf("setting the recycle bin = %d; body: %s", rec.Code, rec.Body)
	}
	delete(mm, "recycle_bin_path") // an older client that does not know the field
	mustDecode(t, do(t, h, http.MethodPut, "/api/v1/media-management", mm), &mm)
	if mm["recycle_bin_path"] != binDir {
		t.Fatalf("recycle bin after an update without it = %v; want it kept", mm["recycle_bin_path"])
	}

	rec = do(t, h, http.MethodPost, "/api/v1/removal-requests/"+id+"/remove", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("removing = %d; body: %s", rec.Code, rec.Body)
	}
	var got map[string]any
	deadline := time.Now().Add(5 * time.Second)
	for {
		mustDecode(t, do(t, h, http.MethodGet, "/api/v1/removal-requests/"+id, nil), &got)
		if got["status"] != "checking" || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got["status"] != "removed" {
		t.Fatalf("request = %v; want removed", got)
	}
	binPath := filepath.Join(binDir, "Heat (1995)", "Heat.1995.720p.mkv")
	if _, err := os.Stat(binPath); err != nil {
		t.Fatalf("the file is not in the recycle bin: %v", err)
	}
	if rec := do(t, h, http.MethodPost, "/api/v1/removal-requests/"+id+"/remove", nil); rec.Code != http.StatusConflict {
		t.Errorf("removing twice = %d; want 409", rec.Code)
	}

	var removed struct {
		Items []map[string]any `json:"items"`
	}
	mustDecode(t, do(t, h, http.MethodGet, "/api/v1/removed-files", nil), &removed)
	if len(removed.Items) != 1 || removed.Items[0]["id"] != got["removed_file_id"] ||
		removed.Items[0]["state"] != "in_bin" || removed.Items[0]["bin_path"] != binPath {
		t.Fatalf("removed files = %v", removed.Items)
	}
	rfID, _ := removed.Items[0]["id"].(string)

	// Its last file is gone: the movie is held. Grabbing the removed file
	// again is a person asking for it, which ends the hold whatever the
	// search finds (there are no indexers here).
	heldSince := func() any {
		var mv map[string]any
		mustDecode(t, do(t, h, http.MethodGet, "/api/v1/movies/"+movie.ID, nil), &mv)
		return mv["held_since"]
	}
	if heldSince() == nil {
		t.Fatal("movie not held after its last file was removed")
	}
	do(t, h, http.MethodPost, "/api/v1/removed-files/"+rfID+"/grab", nil)
	if heldSince() != nil {
		t.Error("movie still held after its removed file was grabbed again")
	}

	if rec := do(t, h, http.MethodPost, "/api/v1/removed-files/"+rfID+"/restore", nil); rec.Code != http.StatusAccepted {
		t.Fatalf("restore = %d; body: %s", rec.Code, rec.Body)
	}
	var rf map[string]any
	deadline = time.Now().Add(5 * time.Second)
	for {
		mustDecode(t, do(t, h, http.MethodGet, "/api/v1/removed-files/"+rfID, nil), &rf)
		if rf["state"] != "restoring" || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if rf["state"] != "restored" {
		t.Fatalf("removed file = %v; want restored", rf)
	}
	if _, err := os.Stat(inside); err != nil {
		t.Fatalf("the file is not back: %v", err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("the file outside the library was touched: %v", err)
	}
}
