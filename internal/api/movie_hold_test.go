package api_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/internal/testutil"
)

// A held movie shows held_since, and every way a person asks for it ends
// the hold: the movie page's DELETE /hold, its Search button, and a
// manual grab.
func TestIntegration_MovieHold_EndsWhenAPersonAsks(t *testing.T) {
	q := testutil.NewTestDB(t)
	h := newIntegrationRouterFromDB(t, q)
	m := testutil.SeedMovie(t, q)
	ctx := context.Background()

	hold := func() {
		t.Helper()
		now := time.Now().UTC().Format(time.RFC3339)
		if err := q.HoldMovie(ctx, dbgen.HoldMovieParams{HeldSince: &now, ID: m.ID}); err != nil {
			t.Fatal(err)
		}
	}
	heldSince := func() any {
		t.Helper()
		rec := do(t, h, http.MethodGet, "/api/v1/movies/"+m.ID, nil)
		var body map[string]any
		mustDecode(t, rec, &body)
		return body["held_since"]
	}

	hold()
	if heldSince() == nil {
		t.Fatal("GET movie: no held_since on a held movie")
	}
	if rec := doNoAuth(t, h, http.MethodDelete, "/api/v1/movies/"+m.ID+"/hold", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("DELETE hold without a key = %d; want 401", rec.Code)
	}
	rec := do(t, h, http.MethodDelete, "/api/v1/movies/"+m.ID+"/hold", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE hold = %d; body: %s", rec.Code, rec.Body)
	}
	if heldSince() != nil {
		t.Error("still held after DELETE /hold")
	}
	if rec := do(t, h, http.MethodDelete, "/api/v1/movies/nope/hold", nil); rec.Code != http.StatusNotFound {
		t.Errorf("DELETE hold of an unknown movie = %d; want 404", rec.Code)
	}

	// The Search button: whatever the search finds, the person asked.
	hold()
	do(t, h, http.MethodPost, "/api/v1/movies/"+m.ID+"/search", nil)
	if heldSince() != nil {
		t.Error("still held after the movie's Search button")
	}

	// A manual grab.
	hold()
	if rec := do(t, h, http.MethodPost, "/api/v1/download-clients", map[string]any{
		"name": "qB", "kind": "qbittorrent", "enabled": true,
		"settings": map[string]any{"url": "http://qbittorrent:8080"},
	}); rec.Code != http.StatusCreated {
		t.Fatalf("creating download client = %d; body: %s", rec.Code, rec.Body)
	}
	rec = do(t, h, http.MethodPost, "/api/v1/movies/"+m.ID+"/releases/grab", map[string]any{
		"guid": "g", "title": "Inception.2010.1080p.BluRay", "protocol": "torrent",
		"download_url": "magnet:?xt=urn:btih:e153b91ee97f0908aee5fd6b9ac1b77340543365", "size": 1000,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("grab = %d; body: %s", rec.Code, rec.Body)
	}
	if heldSince() != nil {
		t.Error("still held after a manual grab")
	}
}
