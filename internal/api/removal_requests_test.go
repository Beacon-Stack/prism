package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/beacon-stack/prism/internal/testutil"
)

// Marking a file removes nothing; removing it is a second, separate
// call. Both need a key, and a file outside every library is refused.
func TestIntegration_RemovalRequests(t *testing.T) {
	q := testutil.NewTestDB(t)
	h := newIntegrationRouterFromDB(t, q)
	profile := testutil.SeedQualityProfile(t, q)

	libDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if rec := do(t, h, http.MethodPost, "/api/v1/libraries", map[string]any{
		"name": "Movies", "root_path": libDir, "default_quality_profile_id": profile.ID,
		"min_free_space_gb": 0, "tags": []string{},
	}); rec.Code != http.StatusCreated {
		t.Fatalf("creating the library = %d; body: %s", rec.Code, rec.Body)
	}
	inside := filepath.Join(libDir, "Heat.1995.720p.mkv")
	outside := filepath.Join(t.TempDir(), "notes.txt")
	for _, p := range []string{inside, outside} {
		if err := os.WriteFile(p, []byte("12345"), 0o644); err != nil { //nolint:gosec // a stand-in for a media file
			t.Fatal(err)
		}
	}

	for _, path := range []string{"/api/v1/removal-requests", "/api/v1/removal-requests/x/remove", "/api/v1/removal-requests/x/dismiss"} {
		if rec := doNoAuth(t, h, http.MethodPost, path, nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("POST %s without a key = %d; want 401", path, rec.Code)
		}
	}
	if rec := doNoAuth(t, h, http.MethodGet, "/api/v1/removal-requests", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("GET without a key = %d; want 401", rec.Code)
	}

	if rec := do(t, h, http.MethodPost, "/api/v1/removal-requests", map[string]any{"path": outside, "size_bytes": 5}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("marking a file outside the library = %d; want 422; body: %s", rec.Code, rec.Body)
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
	if _, err := os.Stat(inside); err != nil {
		t.Fatalf("marking the file removed it: %v", err)
	}

	var list struct {
		Items   []map[string]any `json:"items"`
		Pending int              `json:"pending"`
	}
	mustDecode(t, do(t, h, http.MethodGet, "/api/v1/removal-requests", nil), &list)
	if list.Pending != 1 || len(list.Items) != 1 {
		t.Fatalf("list = %+v; want the one waiting request", list)
	}

	if rec := do(t, h, http.MethodPost, "/api/v1/removal-requests/"+id+"/remove", nil); rec.Code != http.StatusOK {
		t.Fatalf("removing = %d; body: %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(inside); !os.IsNotExist(err) {
		t.Fatalf("the file is still there: %v", err)
	}
	if rec := do(t, h, http.MethodPost, "/api/v1/removal-requests/"+id+"/remove", nil); rec.Code != http.StatusConflict {
		t.Errorf("removing twice = %d; want 409", rec.Code)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("the file outside the library was touched: %v", err)
	}
}
