package indexer_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/beacon-stack/prism/internal/core/indexer"
	"github.com/beacon-stack/prism/internal/registry"
	"github.com/beacon-stack/prism/internal/testutil"
	"github.com/beacon-stack/prism/pkg/plugin"
)

// TestSeedAccuracy walks the whole loop: tracker checks and finished
// grabs are recorded per indexer, and the record says who inflates.
func TestSeedAccuracy(t *testing.T) {
	ctx := context.Background()
	svc := indexer.NewService(testutil.NewTestDB(t), registry.New(), nil, nil)

	// "inflator" lists four times what trackers report; "honest" is exact.
	var results []indexer.SearchResult
	verified := map[string]indexer.VerifiedSeeds{}
	for i := 0; i < 12; i++ {
		for _, idx := range []string{"inflator", "honest"} {
			guid := fmt.Sprintf("%s-%d", idx, i)
			results = append(results, indexer.SearchResult{
				Release:   plugin.Release{GUID: guid, Seeds: 40},
				IndexerID: idx,
			})
			seeds := 40
			if idx == "inflator" {
				seeds = 10
			}
			verified[guid] = indexer.VerifiedSeeds{Seeders: seeds}
		}
	}
	svc.ApplyVerifiedSeeds(ctx, results, verified)
	// Checking the same releases again must not count them twice.
	svc.ApplyVerifiedSeeds(ctx, results, verified)

	acc := svc.SeedAccuracy(ctx)
	if a := acc["inflator"]; a.Samples != 12 || a.Ratio() != 0.25 || !a.Inflates() {
		t.Fatalf("inflator = %+v (ratio %.2f), want 12 samples at 0.25 and flagged", a, a.Ratio())
	}
	if a := acc["honest"]; a.Samples != 12 || a.Ratio() != 1 || a.Inflates() {
		t.Fatalf("honest = %+v (ratio %.2f), want 12 samples at 1.00 and not flagged", a, a.Ratio())
	}

	// A grab that couldn't be checked beforehand counts once the
	// download reports what trackers say, and only once.
	svc.NoteAdvertisedSeeds(ctx, "newcomer", "g1", 80)
	if _, ok := svc.SeedAccuracy(ctx)["newcomer"]; ok {
		t.Fatal("a noted grab with nothing observed yet must not count")
	}
	svc.RecordObservedSeeds(ctx, "newcomer", "g1", 20)
	svc.RecordObservedSeeds(ctx, "newcomer", "g1", 2) // later polls change nothing
	svc.RecordObservedSeeds(ctx, "newcomer", "never-noted", 5)
	if a := svc.SeedAccuracy(ctx)["newcomer"]; a.Samples != 1 || a.Advertised != 80 || a.Verified != 20 {
		t.Fatalf("newcomer = %+v, want one sample of 80 advertised, 20 verified", a)
	}
	if svc.SeedAccuracy(ctx)["newcomer"].Inflates() {
		t.Fatal("one sample is not enough to discount an indexer")
	}
}
