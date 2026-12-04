package plex

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testSectionsXML = `<?xml version="1.0" encoding="UTF-8"?>
<MediaContainer>
  <Directory key="1" title="Movies" type="movie">
    <Location path="/movies"/>
  </Directory>
  <Directory key="2" title="TV Shows" type="show">
    <Location path="/tv"/>
  </Directory>
</MediaContainer>`

func newTestServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != "test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/":
			w.WriteHeader(http.StatusOK)
		case "/library/sections":
			w.Header().Set("Content-Type", "application/xml")
			w.Write([]byte(testSectionsXML))
		case "/library/sections/1/refresh":
			w.WriteHeader(http.StatusOK)
		case "/library/sections/1/all":
			w.Header().Set("Content-Type", "application/xml")
			w.Write([]byte(`<?xml version="1.0"?>
<MediaContainer>
  <Video ratingKey="100" title="Inception" year="2010">
    <Guid id="tmdb://27205"/>
  </Video>
</MediaContainer>`))
		case "/status/sessions/history/all":
			w.Header().Set("Content-Type", "application/xml")
			w.Write([]byte(testHistoryXML))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	s := &Server{
		cfg:    Config{URL: srv.URL, Token: "test-token"},
		client: srv.Client(),
	}
	return s, srv
}

func TestTest_Success(t *testing.T) {
	s, srv := newTestServer(t)
	defer srv.Close()

	if err := s.Test(context.Background()); err != nil {
		t.Fatalf("Test() = %v", err)
	}
}

func TestTest_BadToken(t *testing.T) {
	_, srv := newTestServer(t)
	defer srv.Close()

	s := &Server{
		cfg:    Config{URL: srv.URL, Token: "bad-token"},
		client: srv.Client(),
	}
	if err := s.Test(context.Background()); err == nil {
		t.Fatal("expected error for bad token")
	}
}

func TestRefreshLibrary_MatchesPath(t *testing.T) {
	s, srv := newTestServer(t)
	defer srv.Close()

	if err := s.RefreshLibrary(context.Background(), "/movies/Inception (2010)/Inception.mkv"); err != nil {
		t.Fatalf("RefreshLibrary() = %v", err)
	}
}

func TestListSections(t *testing.T) {
	s, srv := newTestServer(t)
	defer srv.Close()

	sections, err := s.ListSections(context.Background())
	if err != nil {
		t.Fatalf("ListSections() = %v", err)
	}
	// Only movie sections should be returned.
	if len(sections) != 1 {
		t.Fatalf("len = %d, want 1", len(sections))
	}
	if sections[0].Title != "Movies" {
		t.Errorf("Title = %q, want Movies", sections[0].Title)
	}
}

func TestListMovies(t *testing.T) {
	s, srv := newTestServer(t)
	defer srv.Close()

	movies, err := s.ListMovies(context.Background(), "1")
	if err != nil {
		t.Fatalf("ListMovies() = %v", err)
	}
	if len(movies) != 1 {
		t.Fatalf("len = %d, want 1", len(movies))
	}
	if movies[0].Title != "Inception" {
		t.Errorf("Title = %q", movies[0].Title)
	}
	if movies[0].TmdbID != 27205 {
		t.Errorf("TmdbID = %d, want 27205", movies[0].TmdbID)
	}
}

func TestExtractTmdbID(t *testing.T) {
	tests := []struct {
		name  string
		video plexVideo
		want  int
	}{
		{
			"new agent format",
			plexVideo{Guids: []plexGID{{ID: "tmdb://27205"}}},
			27205,
		},
		{
			"legacy agent format",
			plexVideo{GUID: "com.plexapp.agents.themoviedb://27205?lang=en"},
			27205,
		},
		{
			"no tmdb guid",
			plexVideo{Guids: []plexGID{{ID: "imdb://tt1375666"}}},
			0,
		},
		{
			"empty",
			plexVideo{},
			0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractTmdbID(tt.video)
			if got != tt.want {
				t.Errorf("extractTmdbID() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestNew_UsesTheServerAddress(t *testing.T) {
	cases := map[string]string{
		"http://plex.local/":                             "http://plex.local",
		"http://192.168.1.6:32400":                       "http://192.168.1.6:32400",
		"http://192.168.1.6:32400/web/index.html#!/":     "http://192.168.1.6:32400",
		"http://192.168.1.6:32400/web":                   "http://192.168.1.6:32400",
		"https://plex.example.com/plex/web/index.html#!": "https://plex.example.com/plex",
		" http://192.168.1.6:32400/?x=1 ":                "http://192.168.1.6:32400",
	}
	for in, want := range cases {
		if got := New(Config{URL: in, Token: "tok"}).cfg.URL; got != want {
			t.Errorf("New(%q).URL = %q, want %q", in, got, want)
		}
	}
}

// A page that answers 200 but isn't Plex (the web app, a login page) must
// not pass the test.
func TestTest_RejectsAPageThatIsNotPlex(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("<!doctype html><html><body>Plex Web</body></html>"))
	}))
	defer srv.Close()

	s := &Server{cfg: Config{URL: srv.URL, Token: "test-token"}, client: srv.Client()}
	if err := s.Test(context.Background()); err == nil {
		t.Fatal("Test() = nil for an HTML page, want an error")
	}
}

// testHistoryXML has the shape Plex answers /status/sessions/history/all
// with: Video elements carrying a ratingKey and no TMDB id. It holds two
// plays of the movie in the test library, an episode, and a movie that is
// no longer in the library.
const testHistoryXML = `<?xml version="1.0" encoding="UTF-8"?>
<MediaContainer size="4">
<Video historyKey="/status/sessions/history/4" key="/library/metadata/100" ratingKey="100" librarySectionID="1" title="Inception" type="movie" originallyAvailableAt="2010-07-15" viewedAt="1796086505" accountID="1" deviceID="4" />
<Video historyKey="/status/sessions/history/3" key="/library/metadata/3158" ratingKey="3158" librarySectionID="2" parentKey="/library/metadata/3156" grandparentKey="/library/metadata/3140" title="Work Drinks" grandparentTitle="Slow Horses" type="episode" index="2" parentIndex="1" viewedAt="1795230025" accountID="1" deviceID="4" />
<Video historyKey="/status/sessions/history/2" key="/library/metadata/999" ratingKey="999" librarySectionID="1" title="Gone From Plex" type="movie" viewedAt="1790000000" accountID="1" deviceID="4" />
<Video historyKey="/status/sessions/history/1" key="/library/metadata/100" ratingKey="100" librarySectionID="1" title="Inception" type="movie" viewedAt="1780000000" accountID="2" deviceID="7" />
</MediaContainer>`

func TestWatchHistory_ReadsMoviePlays(t *testing.T) {
	s, srv := newTestServer(t)
	defer srv.Close()

	events, err := s.WatchHistory(context.Background(), time.Time{})
	if err != nil {
		t.Fatalf("WatchHistory() = %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("got %d plays, want the 2 of the movie in the library: %+v", len(events), events)
	}
	for _, e := range events {
		if e.TMDBID != 27205 {
			t.Errorf("TMDBID = %d, want 27205 (looked up by ratingKey)", e.TMDBID)
		}
	}
	if want := time.Unix(1796086505, 0).UTC(); !events[0].WatchedAt.Equal(want) {
		t.Errorf("WatchedAt = %v, want %v", events[0].WatchedAt, want)
	}
	if events[0].UserName != "plex-account-1" || events[1].UserName != "plex-account-2" {
		t.Errorf("users = %q, %q", events[0].UserName, events[1].UserName)
	}
}

func TestWatchHistory_SinceLimitsTheRequest(t *testing.T) {
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		w.Write([]byte(`<MediaContainer size="0"></MediaContainer>`))
	}))
	defer srv.Close()
	s := &Server{cfg: Config{URL: srv.URL, Token: "test-token"}, client: srv.Client()}

	if _, err := s.WatchHistory(context.Background(), time.Time{}); err != nil {
		t.Fatalf("WatchHistory() = %v", err)
	}
	if strings.Contains(query, "viewedAt%3E") {
		t.Errorf("a zero time must ask for everything, got query %q", query)
	}

	if _, err := s.WatchHistory(context.Background(), time.Unix(1796000000, 0)); err != nil {
		t.Fatalf("WatchHistory() = %v", err)
	}
	if !strings.Contains(query, "viewedAt%3E=1796000000") {
		t.Errorf("query %q does not limit by time", query)
	}
}
