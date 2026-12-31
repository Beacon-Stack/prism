package testutil

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"

	"github.com/beacon-stack/prism/internal/applog"
)

// LogCapture holds what a test's code logged.
type LogCapture struct {
	t    *testing.T
	sys  *beaconlog.System
	path string
}

// NewLog returns a logger built the way the app builds its own, at DEBUG,
// and what it has written.
func NewLog(t *testing.T) (*slog.Logger, *LogCapture) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "log.json")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("creating log file: %v", err)
	}
	t.Cleanup(func() { _ = f.Close() })
	logger, sys := beaconlog.New(beaconlog.Config{Service: "prism", Level: "debug", BufferSize: 10_000, Output: f})
	return slog.New(applog.Redact(logger.Handler())), &LogCapture{t: t, sys: sys, path: path}
}

// Find returns the lines with exactly this message, oldest first, whose
// fields include every key and value given: Find("release grabbed",
// "movie_id", id).
func (c *LogCapture) Find(msg string, fields ...any) []beaconlog.Entry {
	c.t.Helper()
	var out []beaconlog.Entry
next:
	for _, e := range c.sys.Buffer.Entries() {
		if e.Message != msg {
			continue
		}
		for i := 0; i+1 < len(fields); i += 2 {
			if fmt.Sprint(e.Fields[fmt.Sprint(fields[i])]) != fmt.Sprint(fields[i+1]) {
				continue next
			}
		}
		out = append(out, e)
	}
	return out
}

// AtLeast returns the lines at level or above, oldest first.
func (c *LogCapture) AtLeast(level slog.Level) []beaconlog.Entry {
	c.t.Helper()
	var out []beaconlog.Entry
	for _, e := range c.sys.Buffer.Entries() {
		var l slog.Level
		if err := l.UnmarshalText([]byte(strings.ToUpper(e.Level))); err != nil {
			c.t.Fatalf("log level %q: %v", e.Level, err)
		}
		if l >= level {
			out = append(out, e)
		}
	}
	return out
}

// Text returns everything written, as it appears on standard output.
func (c *LogCapture) Text() string {
	c.t.Helper()
	b, err := os.ReadFile(c.path)
	if err != nil {
		c.t.Fatalf("reading log: %v", err)
	}
	return string(b)
}
