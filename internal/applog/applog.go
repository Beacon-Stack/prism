package applog

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"
)

// Discard is the logger of a service that was not given one.
func Discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

// Trigger says on ctx what set work in motion (rss, automatic, manual,
// import_list, ...), so every line of it carries trigger. One already
// there is kept: the outermost caller knows best.
func Trigger(ctx context.Context, trigger string) context.Context {
	for _, f := range beaconlog.Fields(ctx) {
		if f.Key == "trigger" {
			return ctx
		}
	}
	return beaconlog.With(ctx, "trigger", trigger)
}

type bulkKey struct{}

// Bulk marks work that makes the same change to many things at once (a
// library scan, an import list), which says at INFO what it came to.
// ChangeLevel then puts the line of each change at DEBUG.
func Bulk(ctx context.Context) context.Context { return context.WithValue(ctx, bulkKey{}, true) }

// ChangeLevel is the level for a line saying that something was changed.
func ChangeLevel(ctx context.Context) slog.Level {
	if ctx.Value(bulkKey{}) != nil {
		return slog.LevelDebug
	}
	return slog.LevelInfo
}

// NewID returns a short id for tying together the lines of one run.
func NewID() string { return uuid.NewString()[:8] }

// Diff returns fields for what an edit changed, given as name, before and
// after three at a time. What stayed the same is left out.
func Diff(triples ...any) []any {
	var out []any
	for i := 0; i+2 < len(triples); i += 3 {
		if before, after := fmt.Sprint(triples[i+1]), fmt.Sprint(triples[i+2]); before != after {
			out = append(out, triples[i], before+" -> "+after)
		}
	}
	return out
}

// Tested logs the answer to a test of something that is set up (what: an
// indexer, a download client) that a person asked for.
func Tested(ctx context.Context, logger *slog.Logger, what, id string, err error, args ...any) {
	args = append([]any{"what", what, "id", id}, args...)
	switch {
	case err == nil:
		logger.InfoContext(ctx, what+" tested: it answers", args...)
	case Refused(err):
		logger.ErrorContext(ctx, what+" tested: it refused the credentials", append(args, "error", err)...)
	default:
		logger.WarnContext(ctx, what+" tested: it failed", append(args, "error", err)...)
	}
}

// Outbound returns a transport that logs each call at DEBUG: what was
// called, how it answered and how long it took. Only the host is named.
// Some services take their key in the path, so a path is not safe either.
func Outbound(component string, next http.RoundTripper) http.RoundTripper {
	return outbound{component: component, next: next}
}

type outbound struct {
	component string
	next      http.RoundTripper
}

func (o outbound) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now()
	resp, err := o.next.RoundTrip(req)

	// Clients are built by plugins that have no logger of their own.
	logger, ctx := slog.Default(), req.Context()
	if logger.Enabled(ctx, slog.LevelDebug) {
		attrs := []slog.Attr{
			slog.String("component", o.component),
			slog.String("method", req.Method),
			slog.String("host", req.URL.Host),
			slog.Int64("duration_ms", time.Since(start).Milliseconds()),
		}
		if err != nil {
			attrs = append(attrs, slog.String("error", Clean(err.Error())))
		} else {
			attrs = append(attrs, slog.Int("status", resp.StatusCode))
		}
		logger.LogAttrs(ctx, slog.LevelDebug, "outbound call", attrs...)
	}
	return resp, err
}
