package v1

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/beacon-stack/prism/internal/core/indexer"
	"github.com/beacon-stack/prism/internal/core/tag"
	"github.com/beacon-stack/prism/internal/registry"
)

// Request / response shapes

type indexerBody struct {
	ID         string          `json:"id"          doc:"Indexer UUID"`
	Name       string          `json:"name"        doc:"Display name"`
	Kind       string          `json:"kind"        doc:"Plugin kind: torznab, newznab"`
	Enabled    bool            `json:"enabled"     doc:"Whether this indexer is active"`
	Priority   int             `json:"priority"    doc:"Search priority; lower = searched first"`
	Settings   json.RawMessage `json:"settings"    doc:"Plugin-specific settings (URL, API key, etc.)"`
	MinSeeders int             `json:"min_seeders" doc:"Releases below this seeder count are flagged in the search dialog and skipped by auto-search. Default 5."`
	TagIDs     []string        `json:"tag_ids"     doc:"Assigned tag UUIDs"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
	// SeedAccuracy is set on the list when the indexer's seed counts
	// have been compared with trackers.
	SeedAccuracy *seedAccuracyBody `json:"seed_accuracy,omitempty"`
}

type seedAccuracyBody struct {
	Samples    int     `json:"samples"    doc:"Releases whose listed seed count was compared with trackers in the last 60 days"`
	Ratio      float64 `json:"ratio"      doc:"Tracker-reported seeds per listed seed; 0.4 means it lists two and a half times what is there"`
	Discounted bool    `json:"discounted" doc:"True when unchecked seed counts from this indexer are scaled down by ratio"`
}

type indexerInput struct {
	Name       string          `json:"name"                  doc:"Display name"`
	Kind       string          `json:"kind"                  doc:"Plugin kind: torznab, newznab"`
	Enabled    *bool           `json:"enabled,omitempty"     doc:"Whether this indexer is active (default: true)"`
	Priority   *int            `json:"priority,omitempty"    doc:"Search priority; lower = searched first (default: 1)"`
	Settings   json.RawMessage `json:"settings"              doc:"Plugin-specific settings (URL, API key, etc.)"`
	MinSeeders *int            `json:"min_seeders,omitempty" doc:"Releases below this seeder count are flagged in the search dialog and skipped by auto-search. Default 5."`
	TagIDs     []string        `json:"tag_ids,omitempty"     doc:"Tag UUIDs to assign"`
}

type indexerOutput struct {
	Body *indexerBody
}

type indexerListOutput struct {
	Body []*indexerBody
}

type indexerCreateInput struct {
	Body indexerInput
}

type indexerGetInput struct {
	ID string `path:"id"`
}

type indexerUpdateInput struct {
	ID   string `path:"id"`
	Body indexerInput
}

type indexerDeleteInput struct {
	ID string `path:"id"`
}

type indexerDeleteOutput struct{}

type indexerTestInput struct {
	ID string `path:"id"`
}

type indexerTestOutput struct {
	Body struct {
		OK      bool   `json:"ok"`
		Message string `json:"message,omitempty"`
	}
}

// Helpers

func indexerToBody(c indexer.Config) *indexerBody {
	return &indexerBody{
		ID:         c.ID,
		Name:       c.Name,
		Kind:       c.Kind,
		Enabled:    c.Enabled,
		Priority:   c.Priority,
		Settings:   registry.Default.SanitizeIndexerSettings(c.Kind, c.Settings),
		MinSeeders: c.MinSeeders,
		CreatedAt:  c.CreatedAt,
		UpdatedAt:  c.UpdatedAt,
	}
}

func indexerInputToRequest(in indexerInput) indexer.CreateRequest {
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	priority := 1
	if in.Priority != nil {
		priority = *in.Priority
	}
	minSeeders := 0 // 0 → service applies default (5)
	if in.MinSeeders != nil {
		minSeeders = *in.MinSeeders
	}
	return indexer.CreateRequest{
		Name:       in.Name,
		Kind:       in.Kind,
		Enabled:    enabled,
		Priority:   priority,
		Settings:   in.Settings,
		MinSeeders: minSeeders,
	}
}

// Route registration

// RegisterIndexerRoutes registers all /api/v1/indexers endpoints.
func RegisterIndexerRoutes(api huma.API, svc *indexer.Service, tagSvc *tag.Service) {
	// GET /api/v1/indexers
	huma.Register(api, huma.Operation{
		OperationID: "list-indexers",
		Method:      http.MethodGet,
		Path:        "/api/v1/indexers",
		Summary:     "List indexers",
		Tags:        []string{"Indexers"},
	}, func(ctx context.Context, _ *struct{}) (*indexerListOutput, error) {
		configs, err := svc.List(ctx)
		if err != nil {
			return nil, huma.NewError(http.StatusInternalServerError, "failed to list indexers", err)
		}
		accuracy := svc.SeedAccuracy(ctx)
		bodies := make([]*indexerBody, len(configs))
		for i, c := range configs {
			b := indexerToBody(c)
			if a, ok := accuracy[c.ID]; ok {
				b.SeedAccuracy = &seedAccuracyBody{Samples: a.Samples, Ratio: a.Ratio(), Discounted: a.Inflates()}
			}
			if tagSvc != nil {
				b.TagIDs, _ = tagSvc.IndexerTagIDs(ctx, c.ID)
			}
			bodies[i] = b
		}
		return &indexerListOutput{Body: bodies}, nil
	})

	// POST /api/v1/indexers
	huma.Register(api, huma.Operation{
		OperationID:   "create-indexer",
		Method:        http.MethodPost,
		Path:          "/api/v1/indexers",
		Summary:       "Create an indexer",
		Tags:          []string{"Indexers"},
		DefaultStatus: http.StatusCreated,
	}, func(ctx context.Context, input *indexerCreateInput) (*indexerOutput, error) {
		cfg, err := svc.Create(ctx, indexerInputToRequest(input.Body))
		if err != nil {
			return nil, huma.NewError(http.StatusBadRequest, "failed to create indexer", err)
		}
		b := indexerToBody(cfg)
		if tagSvc != nil && len(input.Body.TagIDs) > 0 {
			_ = tagSvc.SetIndexerTags(ctx, cfg.ID, input.Body.TagIDs)
			b.TagIDs = input.Body.TagIDs
		}
		if b.TagIDs == nil {
			b.TagIDs = []string{}
		}
		return &indexerOutput{Body: b}, nil
	})

	// GET /api/v1/indexers/{id}
	huma.Register(api, huma.Operation{
		OperationID: "get-indexer",
		Method:      http.MethodGet,
		Path:        "/api/v1/indexers/{id}",
		Summary:     "Get an indexer",
		Tags:        []string{"Indexers"},
	}, func(ctx context.Context, input *indexerGetInput) (*indexerOutput, error) {
		cfg, err := svc.Get(ctx, input.ID)
		if err != nil {
			if errors.Is(err, indexer.ErrNotFound) {
				return nil, huma.Error404NotFound("indexer not found")
			}
			return nil, huma.NewError(http.StatusInternalServerError, "failed to get indexer", err)
		}
		b := indexerToBody(cfg)
		if tagSvc != nil {
			b.TagIDs, _ = tagSvc.IndexerTagIDs(ctx, cfg.ID)
		}
		return &indexerOutput{Body: b}, nil
	})

	// PUT /api/v1/indexers/{id}
	huma.Register(api, huma.Operation{
		OperationID: "update-indexer",
		Method:      http.MethodPut,
		Path:        "/api/v1/indexers/{id}",
		Summary:     "Update an indexer",
		Tags:        []string{"Indexers"},
	}, func(ctx context.Context, input *indexerUpdateInput) (*indexerOutput, error) {
		cfg, err := svc.Update(ctx, input.ID, indexerInputToRequest(input.Body))
		if err != nil {
			if errors.Is(err, indexer.ErrNotFound) {
				return nil, huma.Error404NotFound("indexer not found")
			}
			return nil, huma.NewError(http.StatusInternalServerError, "failed to update indexer", err)
		}
		b := indexerToBody(cfg)
		if tagSvc != nil {
			if input.Body.TagIDs != nil {
				_ = tagSvc.SetIndexerTags(ctx, cfg.ID, input.Body.TagIDs)
				b.TagIDs = input.Body.TagIDs
			} else {
				b.TagIDs, _ = tagSvc.IndexerTagIDs(ctx, cfg.ID)
			}
		}
		return &indexerOutput{Body: b}, nil
	})

	// DELETE /api/v1/indexers/{id}
	huma.Register(api, huma.Operation{
		OperationID:   "delete-indexer",
		Method:        http.MethodDelete,
		Path:          "/api/v1/indexers/{id}",
		Summary:       "Delete an indexer",
		Tags:          []string{"Indexers"},
		DefaultStatus: http.StatusNoContent,
	}, func(ctx context.Context, input *indexerDeleteInput) (*indexerDeleteOutput, error) {
		err := svc.Delete(ctx, input.ID)
		if err != nil {
			if errors.Is(err, indexer.ErrNotFound) {
				return nil, huma.Error404NotFound("indexer not found")
			}
			return nil, huma.NewError(http.StatusInternalServerError, "failed to delete indexer", err)
		}
		return &indexerDeleteOutput{}, nil
	})

	// POST /api/v1/indexers/{id}/test
	huma.Register(api, huma.Operation{
		OperationID: "test-indexer",
		Method:      http.MethodPost,
		Path:        "/api/v1/indexers/{id}/test",
		Summary:     "Test indexer connectivity",
		Tags:        []string{"Indexers"},
	}, func(ctx context.Context, input *indexerTestInput) (*indexerTestOutput, error) {
		err := svc.Test(ctx, input.ID)
		if err != nil {
			if errors.Is(err, indexer.ErrNotFound) {
				return nil, huma.Error404NotFound("indexer not found")
			}
			out := &indexerTestOutput{}
			out.Body.OK = false
			out.Body.Message = err.Error()
			return out, nil
		}
		out := &indexerTestOutput{}
		out.Body.OK = true
		return out, nil
	})
}
