// Package plex implements a Prism media server plugin for Plex.
// On import_complete it triggers a library section refresh so the
// new movie appears immediately.
package plex

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/beacon-stack/prism/internal/applog"
	"github.com/beacon-stack/prism/internal/registry"
	"github.com/beacon-stack/prism/internal/safedialer"
	"github.com/beacon-stack/prism/internal/serveraddr"
	"github.com/beacon-stack/prism/pkg/plugin"
)

func init() {
	registry.Default.RegisterMediaServer("plex", func(settings json.RawMessage) (plugin.MediaServer, error) {
		var cfg Config
		if err := json.Unmarshal(settings, &cfg); err != nil {
			return nil, fmt.Errorf("plex: invalid settings: %w", err)
		}
		if cfg.URL == "" {
			return nil, fmt.Errorf("plex: url is required")
		}
		if cfg.Token == "" {
			return nil, fmt.Errorf("plex: token is required")
		}
		return New(cfg), nil
	})
	registry.Default.RegisterMediaServerSanitizer("plex", func(settings json.RawMessage) json.RawMessage {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(settings, &m); err != nil {
			return json.RawMessage("{}")
		}
		if _, ok := m["token"]; ok {
			m["token"] = json.RawMessage(`"***"`)
		}
		out, _ := json.Marshal(m)
		return out
	})
}

// Config holds the user-supplied settings for a Plex media server.
type Config struct {
	URL           string `json:"url"`
	Token         string `json:"token"`
	SkipTLSVerify bool   `json:"skip_tls_verify,omitempty"`
}

// Server is a Plex media server plugin instance.
type Server struct {
	cfg    Config
	client *http.Client
}

// New creates a new Server from the given config.
func New(cfg Config) *Server {
	cfg.URL = serveraddr.FromPasted(cfg.URL)
	transport := safedialer.LANTransport()
	if cfg.SkipTLSVerify {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // opt-in for self-signed certs
	}
	return &Server{
		cfg:    cfg,
		client: &http.Client{Timeout: 30 * time.Second, Transport: applog.Outbound("mediaserver", transport)},
	}
}

func (s *Server) Name() string { return "Plex" }

// plexSections represents the XML response from /library/sections.
type plexSections struct {
	XMLName     xml.Name      `xml:"MediaContainer"`
	Directories []plexSection `xml:"Directory"`
}

type plexSection struct {
	Key       string         `xml:"key,attr"`
	Title     string         `xml:"title,attr"`
	Type      string         `xml:"type,attr"`
	Locations []plexLocation `xml:"Location"`
}

type plexLocation struct {
	Path string `xml:"path,attr"`
}

// RefreshLibrary triggers a refresh of the Plex library section that contains
// moviePath. If no matching section is found, it falls back to refreshing all
// movie sections.
func (s *Server) RefreshLibrary(ctx context.Context, moviePath string) error {
	sections, err := s.getSections(ctx)
	if err != nil {
		return fmt.Errorf("plex: listing sections: %w", err)
	}

	// Find sections whose location path is a prefix of moviePath.
	var matched []string
	for _, sec := range sections.Directories {
		for _, loc := range sec.Locations {
			if strings.HasPrefix(moviePath, loc.Path) {
				matched = append(matched, sec.Key)
				break
			}
		}
	}

	// Fall back: refresh all movie sections if no path match.
	if len(matched) == 0 {
		for _, sec := range sections.Directories {
			if sec.Type == "movie" {
				matched = append(matched, sec.Key)
			}
		}
	}

	if len(matched) == 0 {
		return fmt.Errorf("plex: no movie library sections found")
	}

	for _, key := range matched {
		if err := s.refreshSection(ctx, key); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) getSections(ctx context.Context) (plexSections, error) {
	url := fmt.Sprintf("%s/library/sections", s.cfg.URL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return plexSections{}, err
	}
	req.Header.Set("X-Plex-Token", s.cfg.Token)
	req.Header.Set("Accept", "application/xml")

	resp, err := s.client.Do(req)
	if err != nil {
		return plexSections{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return plexSections{}, fmt.Errorf("plex: sections returned %d: %s", resp.StatusCode, body)
	}

	var sections plexSections
	if err := xml.NewDecoder(resp.Body).Decode(&sections); err != nil {
		return plexSections{}, fmt.Errorf("plex: decoding sections: %w", err)
	}
	return sections, nil
}

func (s *Server) refreshSection(ctx context.Context, key string) error {
	url := fmt.Sprintf("%s/library/sections/%s/refresh", s.cfg.URL, key)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("plex: building refresh request: %w", err)
	}
	req.Header.Set("X-Plex-Token", s.cfg.Token)

	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("plex: refresh request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("plex: refresh returned %d: %s", resp.StatusCode, body)
	}
	return nil
}

// Test verifies that the Plex server is reachable with the configured token.
// Test checks the address and token by asking the server for its
// libraries. Any page that answers 200 is not enough: the reply has to be
// Plex's own.
func (s *Server) Test(ctx context.Context) error {
	if _, err := s.getSections(ctx); err != nil {
		return fmt.Errorf("plex: no valid answer from %s (use the server's address, such as http://192.168.1.10:32400): %w", s.cfg.URL, err)
	}
	return nil
}

// Library sync support

// Section is a public representation of a Plex library section.
type Section struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	Type  string `json:"type"`
}

// Movie represents a movie in a Plex library section.
type Movie struct {
	RatingKey string `json:"rating_key"`
	Title     string `json:"title"`
	Year      int    `json:"year"`
	TmdbID    int    `json:"tmdb_id"` // 0 if no TMDB guid found
}

// plexMovieContainer is the XML response from /library/sections/{key}/all.
type plexMovieContainer struct {
	XMLName xml.Name    `xml:"MediaContainer"`
	Videos  []plexVideo `xml:"Video"`
}

type plexVideo struct {
	RatingKey string    `xml:"ratingKey,attr"`
	Title     string    `xml:"title,attr"`
	Year      int       `xml:"year,attr"`
	GUID      string    `xml:"guid,attr"` // legacy agent format
	Guids     []plexGID `xml:"Guid"`      // new agent format
}

type plexGID struct {
	ID string `xml:"id,attr"` // e.g. "tmdb://12345", "imdb://tt1234567"
}

// ListSections returns the movie library sections from this Plex server.
func (s *Server) ListSections(ctx context.Context) ([]Section, error) {
	raw, err := s.getSections(ctx)
	if err != nil {
		return nil, err
	}
	var sections []Section
	for _, d := range raw.Directories {
		if d.Type == "movie" {
			sections = append(sections, Section{Key: d.Key, Title: d.Title, Type: d.Type})
		}
	}
	return sections, nil
}

// ListMovies returns all movies in the given Plex library section.
func (s *Server) ListMovies(ctx context.Context, sectionKey string) ([]Movie, error) {
	reqURL := fmt.Sprintf("%s/library/sections/%s/all?includeGuids=1", s.cfg.URL, sectionKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("plex: building list-movies request: %w", err)
	}
	req.Header.Set("X-Plex-Token", s.cfg.Token)
	req.Header.Set("Accept", "application/xml")

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("plex: list-movies request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("plex: list-movies returned %d: %s", resp.StatusCode, body)
	}

	var container plexMovieContainer
	if err := xml.NewDecoder(resp.Body).Decode(&container); err != nil {
		return nil, fmt.Errorf("plex: decoding movies: %w", err)
	}

	movies := make([]Movie, 0, len(container.Videos))
	for _, v := range container.Videos {
		movies = append(movies, Movie{
			RatingKey: v.RatingKey,
			Title:     v.Title,
			Year:      v.Year,
			TmdbID:    extractTmdbID(v),
		})
	}
	return movies, nil
}

// ListMovieItems returns every movie in every movie library on the
// server. It implements plugin.MovieLister.
func (s *Server) ListMovieItems(ctx context.Context) ([]plugin.MediaItem, error) {
	sections, err := s.getSections(ctx)
	if err != nil {
		return nil, err
	}
	var items []plugin.MediaItem
	for _, sec := range sections.Directories {
		if sec.Type != "movie" {
			continue
		}
		movies, err := s.ListMovies(ctx, sec.Key)
		if err != nil {
			return nil, fmt.Errorf("plex: listing section %q: %w", sec.Title, err)
		}
		for _, m := range movies {
			items = append(items, plugin.MediaItem{TMDBID: m.TmdbID, Title: m.Title, Year: m.Year})
		}
	}
	return items, nil
}

// extractTmdbID tries to find a TMDB ID from the video's guid fields.
// New Plex agent: <Guid id="tmdb://12345"/>
// Legacy agent: guid="com.plexapp.agents.themoviedb://12345?lang=en"
func extractTmdbID(v plexVideo) int {
	// New agent format: child <Guid> elements.
	for _, g := range v.Guids {
		if strings.HasPrefix(g.ID, "tmdb://") {
			if id, err := strconv.Atoi(strings.TrimPrefix(g.ID, "tmdb://")); err == nil {
				return id
			}
		}
	}
	// Legacy agent format: top-level guid attribute.
	if strings.Contains(v.GUID, "themoviedb://") {
		// Format: com.plexapp.agents.themoviedb://12345?lang=en
		parts := strings.SplitN(v.GUID, "themoviedb://", 2)
		if len(parts) == 2 {
			idStr := strings.SplitN(parts[1], "?", 2)[0]
			if id, err := strconv.Atoi(idStr); err == nil {
				return id
			}
		}
	}
	return 0
}

// WatchProvider implementation

// plexHistoryContainer is the XML response from
// /status/sessions/history/all: one Video element per completed play.
type plexHistoryContainer struct {
	XMLName xml.Name          `xml:"MediaContainer"`
	Videos  []plexHistoryItem `xml:"Video"`
}

// plexHistoryItem is one play. It names the item by ratingKey only; the
// history carries no TMDB id.
type plexHistoryItem struct {
	RatingKey string `xml:"ratingKey,attr"`
	Title     string `xml:"title,attr"`
	Type      string `xml:"type,attr"`
	ViewedAt  int64  `xml:"viewedAt,attr"` // Unix timestamp
	AccountID int    `xml:"accountID,attr"`
}

// WatchHistory returns the movie plays since the given time; a zero time
// means all of them. A play of a movie that is no longer in a Plex
// library, or has no TMDB id there, is left out.
// Implements plugin.WatchProvider.
func (s *Server) WatchHistory(ctx context.Context, since time.Time) ([]plugin.WatchEvent, error) {
	reqURL := s.cfg.URL + "/status/sessions/history/all?sort=viewedAt:desc"
	if !since.IsZero() {
		reqURL += fmt.Sprintf("&viewedAt%%3E=%d", since.Unix())
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("plex: building watch-history request: %w", err)
	}
	req.Header.Set("X-Plex-Token", s.cfg.Token)
	req.Header.Set("Accept", "application/xml")

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("plex: watch-history request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("plex: watch-history returned %d: %s", resp.StatusCode, body)
	}

	var container plexHistoryContainer
	if err := xml.NewDecoder(resp.Body).Decode(&container); err != nil {
		return nil, fmt.Errorf("plex: decoding watch history: %w", err)
	}

	var plays []plexHistoryItem
	for _, item := range container.Videos {
		if item.Type == "movie" && item.RatingKey != "" {
			plays = append(plays, item)
		}
	}
	if len(plays) == 0 {
		return nil, nil
	}

	tmdbIDs, err := s.tmdbIDsByRatingKey(ctx)
	if err != nil {
		return nil, err
	}

	var events []plugin.WatchEvent
	for _, item := range plays {
		tmdbID := tmdbIDs[item.RatingKey]
		if tmdbID == 0 {
			continue
		}
		events = append(events, plugin.WatchEvent{
			TMDBID:    tmdbID,
			Title:     item.Title,
			WatchedAt: time.Unix(item.ViewedAt, 0).UTC(),
			UserName:  fmt.Sprintf("plex-account-%d", item.AccountID),
		})
	}

	return events, nil
}

// tmdbIDsByRatingKey maps every movie in the server's movie libraries
// from its Plex ratingKey to its TMDB id.
func (s *Server) tmdbIDsByRatingKey(ctx context.Context) (map[string]int, error) {
	sections, err := s.ListSections(ctx)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]int)
	for _, sec := range sections {
		movies, err := s.ListMovies(ctx, sec.Key)
		if err != nil {
			return nil, fmt.Errorf("plex: listing section %q: %w", sec.Title, err)
		}
		for _, m := range movies {
			if m.TmdbID != 0 {
				ids[m.RatingKey] = m.TmdbID
			}
		}
	}
	return ids, nil
}
