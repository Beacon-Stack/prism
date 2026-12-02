package indexer

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// minSeedersReasonPrefix starts every FilterReasons entry written by the
// minimum-seeders filter.
const minSeedersReasonPrefix = "below minimum seeders"

// VerifiedSeeds is a seed and leecher count that trackers reported for a
// release just now.
type VerifiedSeeds struct {
	Seeders  int
	Leechers int
}

// ApplyVerifiedSeeds replaces the advertised seed counts of the results
// named in verified (keyed by release GUID) with the counts trackers
// reported, then redoes the two things that depend on seeds: the
// minimum-seeders filter and the seeds tie-break in the ordering.
//
// A verified count beats the indexer's in both directions: a release the
// indexer listed with 40 seeds and trackers report with 1 is flagged, and
// one the indexer listed with 0 that trackers report with 30 is cleared.
// Results not in verified are left exactly as they were.
func (s *Service) ApplyVerifiedSeeds(ctx context.Context, results []SearchResult, verified map[string]VerifiedSeeds) {
	if len(verified) == 0 {
		return
	}
	applyVerifiedSeeds(results, verified, s.minSeedersByIndexer(ctx))
	s.recordSeedChecks(ctx, results)
}

func (s *Service) minSeedersByIndexer(ctx context.Context) map[string]int {
	out := make(map[string]int)
	if rows, err := s.q.ListIndexerConfigs(ctx); err == nil {
		for _, r := range rows {
			out[r.ID] = int(r.MinSeeders)
		}
	}
	return out
}

// verifiedSeedsReason is the filter reason for a tracker-checked seed
// count below minSeeds (5 when unset), or "" when it is enough.
func verifiedSeedsReason(seeds, minSeeds int) string {
	if minSeeds <= 0 {
		minSeeds = 5
	}
	if seeds >= minSeeds {
		return ""
	}
	return fmt.Sprintf("%s (%d < %d, checked with trackers)", minSeedersReasonPrefix, seeds, minSeeds)
}

func applyVerifiedSeeds(results []SearchResult, verified map[string]VerifiedSeeds, minByIndexer map[string]int) {
	for i := range results {
		r := &results[i]
		v, ok := verified[r.GUID]
		if !ok {
			continue
		}
		// An estimated row already holds the listed figure there.
		if !r.SeedsVerified && !r.SeedsEstimated {
			r.AdvertisedSeeds = r.Seeds
		}
		r.SeedsVerified, r.SeedsEstimated = true, false
		r.Seeds, r.Peers = v.Seeders, v.Leechers

		kept := r.FilterReasons[:0:0]
		for _, reason := range r.FilterReasons {
			if !strings.HasPrefix(reason, minSeedersReasonPrefix) {
				kept = append(kept, reason)
			}
		}
		if reason := verifiedSeedsReason(r.Seeds, minByIndexer[r.IndexerID]); reason != "" {
			kept = append(kept, reason)
		}
		r.FilterReasons = kept
	}

	sort.SliceStable(results, func(i, j int) bool {
		si, sj := results[i].QualityScore, results[j].QualityScore
		if si != sj {
			return si > sj
		}
		return results[i].Seeds > results[j].Seeds
	})
}
