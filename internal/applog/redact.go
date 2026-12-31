// Package applog holds what Prism adds to the Beacon logger (pulse
// pkg/log): a handler that keeps secrets and full addresses out of every
// line, failures that repeat, and a line per call to another system.
package applog

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
)

var (
	// quotedURL is how *url.Error prints an address: %q, so a quote in
	// the address is escaped.
	quotedURL = regexp.MustCompile(`"[a-zA-Z][a-zA-Z0-9+.-]*://(?:[^"\\]|\\.)*"`)
	bareURL   = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s"'<>]+`)
	magnet    = regexp.MustCompile(`magnet:\?[^\s"'<>]+`)

	// secretPair is a named secret with its value, as in a query string
	// or a JSON body. The value must follow at once, so that prose such
	// as "bad token: unexpected EOF" is left alone.
	secretPair = regexp.MustCompile(`(?i)\b(api[_-]?key|x-api-key|passkey|passw(?:or)?d|token|x-plex-token|secret)("?[=:]"?)[^\s"'&,;}]+`)
	bearer     = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[a-z0-9+/._~=-]{8,}`)
)

const hidden = "***"

// secretKeys are field names whose value is never written, whatever it is.
var secretKeys = map[string]bool{
	"api_key": true, "apikey": true, "key": true, "password": true, "token": true,
	"secret": true, "authorization": true, "cookie": true, "settings": true,
}

// Clean returns s fit for a log: an address is cut down to its host, a
// magnet link to its scheme, and the value of anything named as a secret
// is hidden. An address goes whole because a key can sit in its path or
// user part as well as in its query string.
func Clean(s string) string {
	if strings.Contains(s, "://") {
		s = quotedURL.ReplaceAllStringFunc(s, func(m string) string {
			return `"` + hostOf(m[1:len(m)-1]) + `"`
		})
		s = bareURL.ReplaceAllStringFunc(s, func(m string) string {
			// Punctuation that ends the sentence is not the address.
			trimmed := strings.TrimRight(m, ".,;:)]}")
			return hostOf(trimmed) + m[len(trimmed):]
		})
	}
	if strings.Contains(s, "magnet:") {
		s = magnet.ReplaceAllString(s, "magnet:"+hidden)
	}
	s = secretPair.ReplaceAllString(s, "${1}${2}"+hidden)
	return bearer.ReplaceAllString(s, "${1} "+hidden)
}

// hostOf returns the host and port of an address, or a stand-in when it
// cannot be read: an address that does not parse is not printed.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "(address)"
	}
	return u.Host
}

// Redact returns a handler that passes every message and field through
// Clean on its way to next. The code that logs is expected to leave
// secrets out; this is the net below it, and covers errors whose text
// comes from elsewhere.
func Redact(next slog.Handler) slog.Handler { return redactHandler{next: next} }

type redactHandler struct{ next slog.Handler }

func (h redactHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h redactHandler) Handle(ctx context.Context, r slog.Record) error {
	out := slog.NewRecord(r.Time, r.Level, Clean(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(cleanAttr(a))
		return true
	})
	return h.next.Handle(ctx, out)
}

func (h redactHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	clean := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		clean[i] = cleanAttr(a)
	}
	return redactHandler{next: h.next.WithAttrs(clean)}
}

func (h redactHandler) WithGroup(name string) slog.Handler {
	return redactHandler{next: h.next.WithGroup(name)}
}

func cleanAttr(a slog.Attr) slog.Attr {
	if secretKeys[strings.ToLower(a.Key)] {
		return slog.String(a.Key, hidden)
	}
	v := a.Value.Resolve()
	switch v.Kind() { //nolint:exhaustive // numbers, times and booleans hold no secrets
	case slog.KindString:
		return slog.String(a.Key, Clean(v.String()))
	case slog.KindGroup:
		group := v.Group()
		clean := make([]slog.Attr, len(group))
		for i, g := range group {
			clean[i] = cleanAttr(g)
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(clean...)}
	case slog.KindAny:
		switch x := v.Any().(type) {
		case error:
			return slog.String(a.Key, Clean(x.Error()))
		case fmt.Stringer:
			return slog.String(a.Key, Clean(x.String()))
		case []string:
			clean := make([]string, len(x))
			for i, s := range x {
				clean[i] = Clean(s)
			}
			return slog.Any(a.Key, clean)
		}
	}
	return slog.Attr{Key: a.Key, Value: v}
}
