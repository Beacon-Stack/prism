package quality

import (
	"context"
	"fmt"
	"log/slog"

	dbgen "github.com/beacon-stack/prism/internal/db/generated"

	"github.com/beacon-stack/prism/internal/applog"
)

// Definition describes a known quality level and the acceptable file-size
// range for releases of that quality, expressed in MB per minute of runtime.
// This mirrors Radarr's Quality Definitions concept.
type Definition struct {
	ID            string // stable slug, e.g. "1080p-bluray-x265-none"
	Name          string // human-readable label, e.g. "1080p Bluray"
	Resolution    string
	Source        string
	Codec         string
	HDR           string
	MinSize       float64 // MB per minute (0 = no minimum)
	MaxSize       float64 // MB per minute (0 = no limit)
	PreferredSize float64 // MB per minute target within [min, max] (0 = same as max)
	SortOrder     int
}

// DefinitionSizeUpdate carries the new size values for a single definition.
type DefinitionSizeUpdate struct {
	ID            string
	MinSize       float64
	MaxSize       float64
	PreferredSize float64
}

// DefinitionService manages quality definitions.
type DefinitionService struct {
	q      dbgen.Querier
	logger *slog.Logger
}

// SetLogger gives the service a logger. Without one it logs nothing.
func (s *DefinitionService) SetLogger(logger *slog.Logger) { s.logger = logger }

// NewDefinitionService returns a new DefinitionService backed by the querier.
func NewDefinitionService(q dbgen.Querier) *DefinitionService {
	return &DefinitionService{q: q, logger: applog.Discard()}
}

// List returns all quality definitions ordered by sort_order.
func (s *DefinitionService) List(ctx context.Context) ([]Definition, error) {
	rows, err := s.q.ListQualityDefinitions(ctx)
	if err != nil {
		return nil, fmt.Errorf("list quality definitions: %w", err)
	}
	out := make([]Definition, len(rows))
	for i, r := range rows {
		out[i] = rowToDefinition(r)
	}
	return out, nil
}

// BulkUpdate applies size updates for all provided definitions.
// Unknown IDs are silently ignored (exec does nothing for missing rows).
func (s *DefinitionService) BulkUpdate(ctx context.Context, updates []DefinitionSizeUpdate) error {
	for _, u := range updates {
		if err := s.q.UpdateQualityDefinitionSizes(ctx, dbgen.UpdateQualityDefinitionSizesParams{
			MinSize:       float64(u.MinSize),
			MaxSize:       float64(u.MaxSize),
			PreferredSize: float64(u.PreferredSize),
			ID:            u.ID,
		}); err != nil {
			return fmt.Errorf("update quality definition %q: %w", u.ID, err)
		}
	}
	s.logger.InfoContext(ctx, "quality size limits changed", "definitions", len(updates))
	return nil
}

func rowToDefinition(r dbgen.QualityDefinition) Definition {
	return Definition{
		ID:            r.ID,
		Name:          r.Name,
		Resolution:    r.Resolution,
		Source:        r.Source,
		Codec:         r.Codec,
		HDR:           r.Hdr,
		MinSize:       float64(r.MinSize),
		MaxSize:       float64(r.MaxSize),
		PreferredSize: float64(r.PreferredSize),
		SortOrder:     int(r.SortOrder),
	}
}
