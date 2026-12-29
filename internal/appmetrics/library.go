package appmetrics

import (
	"context"
	"sync"
	"time"

	"github.com/beacon-stack/pulse/pkg/metrics"

	"github.com/beacon-stack/prism/internal/availability"
	"github.com/beacon-stack/prism/internal/core/movie"
	"github.com/beacon-stack/prism/pkg/plugin"
)

// The values movies.status and movies.minimum_availability are given.
var (
	movieStatuses       = []string{"announced", "released", "wanted", "downloaded", "missing", "unknown"}
	minimumAvailability = []string{"tba", "announced", "in_cinemas", "released"}
)

// movies counts the library's movies and what is still to be found.
func (d Deps) movies(ctx context.Context, s *metrics.Set) error {
	rows, err := d.Q.CountMoviesByState(ctx)
	if err != nil {
		return err
	}
	type key struct {
		status, minimum string
		monitored       bool
	}
	counts := map[key]int64{}
	for _, r := range rows {
		counts[key{oneOf(r.Status, movieStatuses), oneOf(r.MinimumAvailability, minimumAvailability), r.Monitored}] += r.Count
	}
	for k, n := range counts {
		s.Gauge("prism_movies", "Movies in the library, by stored status, whether they are monitored, and how early they may be downloaded.", float64(n),
			"status", k.status, "monitored", yesNo(k.monitored), "minimum_availability", k.minimum)
	}

	totals, err := d.Q.GetMovieTotals(ctx)
	if err != nil {
		return err
	}
	s.Gauge("prism_movies_with_file", "Movies with at least one file.", float64(totals.WithFile))
	s.Gauge("prism_movies_held", "Movies not downloaded again until somebody asks, because their file was removed.", float64(totals.Held))
	s.Gauge("prism_movie_files_unscanned", "Movie files ffprobe has not read.", float64(totals.FilesUnscanned))

	missing, err := d.Q.CountMonitoredMoviesWithoutFile(ctx)
	if err != nil {
		return err
	}
	s.Gauge("prism_movies_missing", "Monitored movies with no file: the Wanted page's Missing list.", float64(missing))
	if d.Movies != nil {
		unmet, err := d.Movies.CountCutoffUnmet(ctx)
		if err != nil {
			return err
		}
		s.Gauge("prism_movies_cutoff_unmet", "Monitored movies whose best file is below their profile's cutoff: the Wanted page's Cutoff Unmet list.", float64(unmet))
	}
	mismatches, err := d.Q.CountEditionMismatches(ctx)
	if err != nil {
		return err
	}
	s.Gauge("prism_edition_mismatches", "Movie files that are not the edition preferred for their movie.", float64(mismatches))
	return nil
}

// availability counts movies by where each stands for somebody who wants
// to watch it, the state the library page shows.
func (d Deps) availability(ctx context.Context, s *metrics.Set) error {
	rows, err := d.Q.ListMovieFacts(ctx)
	if err != nil {
		return err
	}
	movies := make([]movie.Movie, 0, len(rows))
	for _, r := range rows {
		movies = append(movies, movie.Movie{
			ID: r.ID, TMDBID: int(r.TmdbID), Title: r.Title, OriginalTitle: r.OriginalTitle,
			Year: int(r.Year), Status: r.Status, Monitored: r.Monitored,
		})
	}
	counts := map[availability.State]int{}
	for _, info := range d.Availability.For(ctx, movies) {
		counts[info.State]++
	}
	for _, state := range []availability.State{
		availability.Available, availability.Downloading, availability.Downloaded, availability.Missing,
		availability.Upcoming, availability.Wanted, availability.Unmonitored,
	} {
		s.Gauge("prism_movies_by_availability", "Movies by where they stand: available (on a media server), downloading, downloaded (on disk only), missing (the file is gone), upcoming, wanted, unmonitored.",
			float64(counts[state]), "state", string(state))
	}
	return nil
}

// The qualities a file can have.
var (
	resolutions = []string{
		string(plugin.ResolutionUnknown), string(plugin.ResolutionSD), string(plugin.Resolution480p), string(plugin.Resolution576p),
		string(plugin.Resolution720p), string(plugin.Resolution1080p), string(plugin.Resolution2160p),
	}
	sources = []string{
		string(plugin.SourceUnknown), string(plugin.SourceCAM), string(plugin.SourceTelesync), string(plugin.SourceTELECINE),
		string(plugin.SourceWorkprint), string(plugin.SourceDVDSCR), string(plugin.SourceRegional), string(plugin.SourceDVD),
		string(plugin.SourceDVDR), string(plugin.SourceHDTV), string(plugin.SourceWEBRip), string(plugin.SourceWEBDL),
		string(plugin.SourceBluRay), string(plugin.SourceRemux), string(plugin.SourceBRDisk), string(plugin.SourceRawHD),
	}
)

// quality counts movies by the quality of their files, as the Statistics
// page does.
func (d Deps) quality(ctx context.Context, s *metrics.Set) error {
	tiers, err := d.Stats.QualityTiers(ctx)
	if err != nil {
		return err
	}
	type key struct{ resolution, source string }
	counts := map[key]int64{}
	for _, t := range tiers {
		counts[key{oneOf(t.Resolution, resolutions), oneOf(t.Source, sources)}] += t.Count
	}
	for k, n := range counts {
		s.Gauge("prism_movies_by_quality", "Movies with a file of a resolution and source. One with files of two qualities is counted in both.",
			float64(n), "resolution", k.resolution, "source", k.source)
	}
	return nil
}

// libraries counts what each library holds.
func (d Deps) libraries(ctx context.Context, s *metrics.Set) error {
	rows, err := d.Q.ListLibraryTotals(ctx)
	if err != nil {
		return err
	}
	s.Gauge("prism_libraries", "Libraries set up.", float64(len(rows)))
	for _, l := range rows {
		s.Gauge("prism_library_info", "Always 1; names the library behind a library_id.", 1, "library_id", l.ID, "library", l.Name)
		s.Gauge("prism_library_movies", "Movies in a library.", float64(l.Movies), "library_id", l.ID)
		s.Gauge("prism_library_files", "Movie files in a library.", float64(l.Files), "library_id", l.ID)
		s.Gauge("prism_library_files_bytes", "Size of a library's movie files.", float64(l.Bytes), "library_id", l.ID)
		s.Gauge("prism_library_untracked_files", "Video files found in a library's folder at the last disk scan that belong to no movie.", float64(l.UntrackedFiles), "library_id", l.ID)
		s.Gauge("prism_library_min_free_bytes", "Free space a library is set to keep; 0 is no minimum.", float64(l.MinFreeSpaceGb)*(1<<30), "library_id", l.ID)
	}
	return nil
}

// disks reads the free space where each library is.
func (d Deps) disks(ctx context.Context, s *metrics.Set, disks *diskReader) error {
	libs, err := d.Q.ListLibraries(ctx)
	if err != nil {
		return err
	}
	paths := make([]string, 0, len(libs))
	for _, l := range libs {
		paths = append(paths, l.RootPath)
	}
	free := disks.read(paths)
	for _, l := range libs {
		n, ok := free[l.RootPath]
		s.Gauge("prism_library_disk_readable", "1 when the disk a library is on answered.", flag(ok), "library_id", l.ID)
		if ok {
			s.Gauge("prism_library_free_bytes", "Free space on the disk a library is on. Absent when it did not answer.", float64(n), "library_id", l.ID)
		}
	}
	return nil
}

// diskReader reads free space without waiting on a disk that hangs, as a
// network share does when its server is gone. That call cannot be
// cancelled, so a path still waiting on an earlier one is not asked again.
type diskReader struct {
	free    func(path string) int64 // -1 when it cannot be read
	timeout time.Duration           // how long the disks get to answer

	mu      sync.Mutex
	pending map[string]bool
}

// read returns the free bytes at each path that answered.
func (r *diskReader) read(paths []string) map[string]int64 {
	type answer struct {
		path string
		free int64
	}
	answers := make(chan answer, len(paths))
	asked := 0
	r.mu.Lock()
	if r.pending == nil {
		r.pending = map[string]bool{}
	}
	for _, path := range paths {
		if r.pending[path] {
			continue
		}
		r.pending[path] = true
		asked++
		go func() {
			free := r.free(path)
			r.mu.Lock()
			delete(r.pending, path)
			r.mu.Unlock()
			answers <- answer{path, free}
		}()
	}
	r.mu.Unlock()

	out := map[string]int64{}
	timeout := time.NewTimer(r.timeout)
	defer timeout.Stop()
	for range asked {
		select {
		case a := <-answers:
			if a.free >= 0 {
				out[a.path] = a.free
			}
		case <-timeout.C:
			return out
		}
	}
	return out
}
