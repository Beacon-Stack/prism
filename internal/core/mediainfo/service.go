package mediainfo

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/internal/instrument"
)

// Service provides mediainfo scanning backed by the database.
type Service struct {
	scanner *Scanner
	q       dbgen.Querier
	logger  *slog.Logger
	scans   *instrument.Calls // nil until Instrument
}

// Instrument counts and times ffprobe scans. Call it once, before the
// service is used.
func (s *Service) Instrument(reg prometheus.Registerer) {
	s.scans = instrument.NewCalls(reg, instrument.Opts{
		Total:    "prism_mediainfo_scans_total",
		Help:     "Movie files read with ffprobe, by outcome (ok, timeout, cancelled, failed).",
		Duration: "prism_mediainfo_scan_duration_seconds",
	})
}

// NewService creates a Service. scanner may be a disabled Scanner (Available()
// returns false); in that case ScanFile and ScanAll are no-ops.
func NewService(scanner *Scanner, q dbgen.Querier, logger *slog.Logger) *Service {
	return &Service{scanner: scanner, q: q, logger: logger}
}

// Available reports whether the underlying scanner is operational.
func (s *Service) Available() bool {
	return s.scanner.Available()
}

// FFprobeVersion returns the resolved ffprobe path for display, or "".
func (s *Service) FFprobeVersion() string {
	return s.scanner.FFprobePath()
}

// ScanFile scans one file by its database ID and file path, updating the
// movie_files row with the resulting mediainfo JSON.
func (s *Service) ScanFile(ctx context.Context, fileID, filePath string) error {
	if !s.scanner.Available() {
		return nil
	}

	start := time.Now()
	result, err := s.scanner.Scan(ctx, filePath)
	s.scans.Done(start, instrument.Outcome(ctx, err))
	if err != nil {
		return fmt.Errorf("scanning %q: %w", filePath, err)
	}

	b, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("marshaling mediainfo: %w", err)
	}

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	return s.q.UpdateMovieFileMediainfo(ctx, dbgen.UpdateMovieFileMediainfoParams{
		MediainfoJson:      string(b),
		MediainfoScannedAt: &nowStr,
		ID:                 fileID,
	})
}

// ScanAll scans every movie_file where mediainfo_json is empty. It returns
// the number of files successfully scanned. Intended for on-demand "scan all"
// from the settings page.
func (s *Service) ScanAll(ctx context.Context) (int, error) {
	if !s.scanner.Available() {
		return 0, nil
	}

	rows, err := s.q.ListUnscannedMovieFiles(ctx)
	if err != nil {
		return 0, fmt.Errorf("listing unscanned files: %w", err)
	}

	var count int
	for _, row := range rows {
		if err := s.ScanFile(ctx, row.ID, row.Path); err != nil {
			s.logger.DebugContext(ctx, "ffprobe could not read a file", "file_id", row.ID, "path", row.Path, "error", err)
			continue
		}
		count++
	}

	s.logger.InfoContext(ctx, "media files read with ffprobe", "files", count, "failed", len(rows)-count)
	return count, nil
}
