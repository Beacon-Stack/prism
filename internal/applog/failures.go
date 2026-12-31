package applog

import (
	"context"
	"log/slog"
	"strings"
	"sync"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"
)

// Failures logs failures that come back every cycle once, then quietly
// until they end (see beaconlog.Repeats), and writes the ones that need
// a person at ERROR: credentials that are refused, a folder that cannot
// be read. Waiting mends a timeout; it does not mend those.
type Failures struct {
	repeats *beaconlog.Repeats

	mu     sync.Mutex
	severe map[string]bool // keys whose current failure was logged at ERROR
}

// NewFailures returns a Failures that logs to logger.
func NewFailures(logger *slog.Logger) *Failures {
	return &Failures{
		repeats: beaconlog.NewRepeats(slog.New(levelHandler{next: logger.Handler()}), 0),
		severe:  map[string]bool{},
	}
}

// Failed records a failure of key. A failure that turns severe while key
// was already failing is logged again, at ERROR, because it now needs
// something else done about it.
func (f *Failures) Failed(ctx context.Context, key string, severe bool, msg string, args ...any) {
	f.mu.Lock()
	turned := severe && !f.severe[key]
	f.severe[key] = severe
	f.mu.Unlock()

	switch {
	case turned:
		ctx = context.WithValue(ctx, raiseKey{}, slog.LevelDebug)
	case severe:
		ctx = context.WithValue(ctx, raiseKey{}, slog.LevelWarn)
	}
	f.repeats.Failed(ctx, key, msg, args...)
}

// OK records a success of key, logged only when key was failing.
func (f *Failures) OK(ctx context.Context, key, msg string, args ...any) {
	f.mu.Lock()
	delete(f.severe, key)
	f.mu.Unlock()
	f.repeats.OK(ctx, key, msg, args...)
}

// raiseKey holds the level from which a line logged with the context is
// written at ERROR instead.
type raiseKey struct{}

type levelHandler struct{ next slog.Handler }

func raised(ctx context.Context, level slog.Level) slog.Level {
	if from, ok := ctx.Value(raiseKey{}).(slog.Level); ok && level >= from {
		return slog.LevelError
	}
	return level
}

func (h levelHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, raised(ctx, level))
}

func (h levelHandler) Handle(ctx context.Context, r slog.Record) error {
	r.Level = raised(ctx, r.Level)
	return h.next.Handle(ctx, r)
}

func (h levelHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return levelHandler{next: h.next.WithAttrs(attrs)}
}

func (h levelHandler) WithGroup(name string) slog.Handler {
	return levelHandler{next: h.next.WithGroup(name)}
}

// refusals are the ways the plugins say that the other side answered but
// would not let Prism in.
var refusals = []string{
	"http 401", "status 401", "http 403", "status 403",
	"authentication failed", "unauthorized", "login failed", "session expired",
	"incorrect user credentials", "invalid api key", "api key incorrect",
}

// Refused reports whether err says the credentials were turned down.
func Refused(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	for _, r := range refusals {
		if strings.Contains(text, r) {
			return true
		}
	}
	return false
}
