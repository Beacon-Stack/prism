package haul

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// SwarmTarget is one torrent to ask Haul's trackers about.
type SwarmTarget struct {
	InfoHash string   `json:"info_hash"`
	Trackers []string `json:"trackers,omitempty"`
}

// SwarmReport is what trackers reported for one torrent. Known is false
// when no tracker answered: the counts then mean nothing, not zero.
type SwarmReport struct {
	InfoHash      string    `json:"info_hash"`
	Seeders       int       `json:"seeders"`
	Leechers      int       `json:"leechers"`
	TrackersOK    int       `json:"trackers_ok"`
	TrackersTried int       `json:"trackers_tried"`
	Known         bool      `json:"known"`
	CheckedAt     time.Time `json:"checked_at"`
}

// ErrSwarmCheckUnsupported means this Haul is too old to check swarms.
var ErrSwarmCheckUnsupported = errors.New("haul: this version cannot check seed counts")

// CheckSwarms asks Haul to scrape trackers for torrents that need not be
// in Haul. Haul runs behind the VPN, so the trackers see its address and
// never Prism's. Nothing is added or announced.
func (c *Client) CheckSwarms(ctx context.Context, targets []SwarmTarget) ([]SwarmReport, error) {
	body, err := json.Marshal(map[string]any{"items": targets})
	if err != nil {
		return nil, err
	}
	resp, err := c.postJSON(ctx, "/api/v1/swarm/check", body)
	if err != nil {
		return nil, fmt.Errorf("haul: swarm check: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return nil, ErrSwarmCheckUnsupported
	default:
		return nil, fmt.Errorf("haul: swarm check returned status %d", resp.StatusCode)
	}
	var out struct {
		Results []SwarmReport `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("haul: swarm check: decoding response: %w", err)
	}
	return out.Results, nil
}
