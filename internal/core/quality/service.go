package quality

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/beacon-stack/prism/internal/applog"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/internal/events"
	"github.com/beacon-stack/prism/pkg/plugin"
)

// ErrNotFound is returned when a quality profile does not exist.
var ErrNotFound = errors.New("quality profile not found")

// ErrInUse is returned when attempting to delete a profile that is referenced
// by one or more movies or libraries.
var ErrInUse = errors.New("quality profile is in use")

// CreateRequest carries the fields needed to create a quality profile.
type CreateRequest struct {
	Name                 string
	Cutoff               plugin.Quality
	Qualities            []plugin.Quality
	UpgradeAllowed       bool
	UpgradeUntil         *plugin.Quality
	MinCustomFormatScore int
	UpgradeUntilCFScore  int
}

// UpdateRequest carries the fields needed to update a quality profile.
// It is identical in shape to CreateRequest.
type UpdateRequest = CreateRequest

// Service manages quality profiles.
type Service struct {
	q      dbgen.Querier
	bus    *events.Bus
	logger *slog.Logger
}

// SetLogger gives the service a logger. Without one it logs nothing.
func (s *Service) SetLogger(logger *slog.Logger) { s.logger = logger }

// NewService creates a new Service backed by the given querier and event bus.
func NewService(q dbgen.Querier, bus *events.Bus) *Service {
	return &Service{q: q, bus: bus, logger: applog.Discard()}
}

// Create creates a new quality profile and returns the persisted domain type.
func (s *Service) Create(ctx context.Context, req CreateRequest) (Profile, error) {
	cutoffJSON, err := json.Marshal(req.Cutoff)
	if err != nil {
		return Profile{}, fmt.Errorf("marshaling cutoff: %w", err)
	}

	qualitiesJSON, err := json.Marshal(req.Qualities)
	if err != nil {
		return Profile{}, fmt.Errorf("marshaling qualities: %w", err)
	}

	var upgradeUntilJSON *string
	if req.UpgradeUntil != nil {
		b, err := json.Marshal(req.UpgradeUntil)
		if err != nil {
			return Profile{}, fmt.Errorf("marshaling upgrade_until: %w", err)
		}
		s := string(b)
		upgradeUntilJSON = &s
	}

	now := time.Now().UTC().Format(time.RFC3339)

	row, err := s.q.CreateQualityProfile(ctx, dbgen.CreateQualityProfileParams{
		ID:                   uuid.New().String(),
		Name:                 req.Name,
		CutoffJson:           string(cutoffJSON),
		QualitiesJson:        string(qualitiesJSON),
		UpgradeAllowed:       req.UpgradeAllowed,
		UpgradeUntilJson:     upgradeUntilJSON,
		CreatedAt:            now,
		UpdatedAt:            now,
		MinCustomFormatScore: int64(req.MinCustomFormatScore),
		UpgradeUntilCfScore:  int64(req.UpgradeUntilCFScore),
		ManagedByPulse:       false,
	})
	if err != nil {
		return Profile{}, fmt.Errorf("inserting quality profile: %w", err)
	}
	s.logger.InfoContext(ctx, "quality profile created", "quality_profile", row.Name, "quality_profile_id", row.ID, "managed_by_pulse", row.ManagedByPulse)

	return rowToProfile(row)
}

// CreateManaged inserts a quality profile that is managed by Pulse. The caller
// provides the explicit ID (which is the same UUID Pulse uses). Future sync
// runs will update and delete this row to match Pulse's state.
func (s *Service) CreateManaged(ctx context.Context, id string, req CreateRequest) (Profile, error) {
	cutoffJSON, err := json.Marshal(req.Cutoff)
	if err != nil {
		return Profile{}, fmt.Errorf("marshaling cutoff: %w", err)
	}
	qualitiesJSON, err := json.Marshal(req.Qualities)
	if err != nil {
		return Profile{}, fmt.Errorf("marshaling qualities: %w", err)
	}
	var upgradeUntilJSON *string
	if req.UpgradeUntil != nil {
		b, err := json.Marshal(req.UpgradeUntil)
		if err != nil {
			return Profile{}, fmt.Errorf("marshaling upgrade_until: %w", err)
		}
		s := string(b)
		upgradeUntilJSON = &s
	}
	now := time.Now().UTC().Format(time.RFC3339)

	row, err := s.q.CreateQualityProfile(ctx, dbgen.CreateQualityProfileParams{
		ID:                   id,
		Name:                 req.Name,
		CutoffJson:           string(cutoffJSON),
		QualitiesJson:        string(qualitiesJSON),
		UpgradeAllowed:       req.UpgradeAllowed,
		UpgradeUntilJson:     upgradeUntilJSON,
		CreatedAt:            now,
		UpdatedAt:            now,
		MinCustomFormatScore: int64(req.MinCustomFormatScore),
		UpgradeUntilCfScore:  int64(req.UpgradeUntilCFScore),
		ManagedByPulse:       true,
	})
	if err != nil {
		return Profile{}, fmt.Errorf("inserting managed quality profile: %w", err)
	}
	s.logger.InfoContext(ctx, "quality profile created", "quality_profile", row.Name, "quality_profile_id", row.ID, "managed_by_pulse", row.ManagedByPulse)
	return rowToProfile(row)
}

// ListManaged returns only profiles flagged as managed_by_pulse.
// Used by the sync loop to identify which rows to reconcile with Pulse.
func (s *Service) ListManaged(ctx context.Context) ([]Profile, error) {
	rows, err := s.q.ListManagedQualityProfiles(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing managed quality profiles: %w", err)
	}
	profiles := make([]Profile, 0, len(rows))
	for _, row := range rows {
		p, err := rowToProfile(row)
		if err != nil {
			return nil, err
		}
		profiles = append(profiles, p)
	}
	return profiles, nil
}

// DetachFromPulse flips a profile from managed to local-shadow.
// After this, sync loops no longer touch the profile — subsequent edits in
// Pulse are not propagated here.
func (s *Service) DetachFromPulse(ctx context.Context, id string) error {
	if _, err := s.q.GetQualityProfile(ctx, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("fetching quality profile %q for detach: %w", id, err)
	}
	if err := s.q.DetachQualityProfileFromPulse(ctx, id); err != nil {
		return fmt.Errorf("detaching quality profile %q: %w", id, err)
	}
	s.logger.InfoContext(ctx, "quality profile no longer follows Pulse", "quality_profile_id", id)
	return nil
}

// Get returns a quality profile by ID.
// Returns ErrNotFound if no profile with that ID exists.
func (s *Service) Get(ctx context.Context, id string) (Profile, error) {
	row, err := s.q.GetQualityProfile(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Profile{}, ErrNotFound
		}
		return Profile{}, fmt.Errorf("fetching quality profile %q: %w", id, err)
	}
	return rowToProfile(row)
}

// List returns all quality profiles ordered by name.
func (s *Service) List(ctx context.Context) ([]Profile, error) {
	rows, err := s.q.ListQualityProfiles(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing quality profiles: %w", err)
	}

	profiles := make([]Profile, 0, len(rows))
	for _, row := range rows {
		p, err := rowToProfile(row)
		if err != nil {
			return nil, err
		}
		profiles = append(profiles, p)
	}
	return profiles, nil
}

// Update replaces the mutable fields of an existing quality profile.
// Returns ErrNotFound if the profile does not exist.
func (s *Service) Update(ctx context.Context, id string, req UpdateRequest) (Profile, error) {
	// Confirm the profile exists before attempting an update so we can
	// distinguish "not found" from other DB errors.
	existing, err := s.q.GetQualityProfile(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Profile{}, ErrNotFound
		}
		return Profile{}, fmt.Errorf("fetching quality profile %q for update: %w", id, err)
	}

	cutoffJSON, err := json.Marshal(req.Cutoff)
	if err != nil {
		return Profile{}, fmt.Errorf("marshaling cutoff: %w", err)
	}

	qualitiesJSON, err := json.Marshal(req.Qualities)
	if err != nil {
		return Profile{}, fmt.Errorf("marshaling qualities: %w", err)
	}

	var upgradeUntilJSON *string
	if req.UpgradeUntil != nil {
		b, err := json.Marshal(req.UpgradeUntil)
		if err != nil {
			return Profile{}, fmt.Errorf("marshaling upgrade_until: %w", err)
		}
		s := string(b)
		upgradeUntilJSON = &s
	}

	row, err := s.q.UpdateQualityProfile(ctx, dbgen.UpdateQualityProfileParams{
		ID:                   id,
		Name:                 req.Name,
		CutoffJson:           string(cutoffJSON),
		QualitiesJson:        string(qualitiesJSON),
		UpgradeAllowed:       req.UpgradeAllowed,
		UpgradeUntilJson:     upgradeUntilJSON,
		UpdatedAt:            time.Now().UTC().Format(time.RFC3339),
		MinCustomFormatScore: int64(req.MinCustomFormatScore),
		UpgradeUntilCfScore:  int64(req.UpgradeUntilCFScore),
	})
	if err != nil {
		return Profile{}, fmt.Errorf("updating quality profile %q: %w", id, err)
	}
	s.logger.InfoContext(ctx, "quality profile changed", append([]any{"quality_profile", row.Name, "quality_profile_id", id}, applog.Diff(
		"cutoff", existing.CutoffJson, row.CutoffJson,
		"qualities", existing.QualitiesJson, row.QualitiesJson,
		"upgrade_allowed", existing.UpgradeAllowed, row.UpgradeAllowed,
		"min_custom_format_score", existing.MinCustomFormatScore, row.MinCustomFormatScore,
		"upgrade_until_custom_format_score", existing.UpgradeUntilCfScore, row.UpgradeUntilCfScore,
	)...)...)

	return rowToProfile(row)
}

// Delete removes a quality profile. Returns ErrNotFound if it does not exist,
// and ErrInUse if any movie or library currently references it.
func (s *Service) Delete(ctx context.Context, id string) error {
	// Confirm existence first.
	existing, err := s.q.GetQualityProfile(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("fetching quality profile %q for delete: %w", id, err)
	}

	// Check referential usage (movies + libraries).
	inUse, err := s.q.QualityProfileInUse(ctx, dbgen.QualityProfileInUseParams{
		QualityProfileID:        id,
		DefaultQualityProfileID: id,
	})
	if err != nil {
		return fmt.Errorf("checking quality profile usage for %q: %w", id, err)
	}
	if inUse != 0 {
		return ErrInUse
	}

	if err := s.q.DeleteQualityProfile(ctx, id); err != nil {
		return fmt.Errorf("deleting quality profile %q: %w", id, err)
	}
	s.logger.InfoContext(ctx, "quality profile deleted", "quality_profile", existing.Name, "quality_profile_id", id)
	return nil
}

// rowToProfile converts a DB row into the domain Profile type.
func rowToProfile(row dbgen.QualityProfile) (Profile, error) {
	var cutoff plugin.Quality
	if err := json.Unmarshal([]byte(row.CutoffJson), &cutoff); err != nil {
		return Profile{}, fmt.Errorf("unmarshaling cutoff for profile %q: %w", row.ID, err)
	}

	var qualities []plugin.Quality
	if err := json.Unmarshal([]byte(row.QualitiesJson), &qualities); err != nil {
		return Profile{}, fmt.Errorf("unmarshaling qualities for profile %q: %w", row.ID, err)
	}

	var upgradeUntil *plugin.Quality
	if row.UpgradeUntilJson != nil {
		var q plugin.Quality
		if err := json.Unmarshal([]byte(*row.UpgradeUntilJson), &q); err != nil {
			return Profile{}, fmt.Errorf("unmarshaling upgrade_until for profile %q: %w", row.ID, err)
		}
		upgradeUntil = &q
	}

	return Profile{
		ID:                   row.ID,
		Name:                 row.Name,
		Cutoff:               cutoff,
		Qualities:            qualities,
		UpgradeAllowed:       row.UpgradeAllowed,
		UpgradeUntil:         upgradeUntil,
		MinCustomFormatScore: int(row.MinCustomFormatScore),
		UpgradeUntilCFScore:  int(row.UpgradeUntilCfScore),
		ManagedByPulse:       row.ManagedByPulse,
	}, nil
}
