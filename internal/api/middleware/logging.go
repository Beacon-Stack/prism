package middleware

import (
	"log/slog"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/beacon-stack/pulse/pkg/auth"
	beaconlog "github.com/beacon-stack/pulse/pkg/log"
)

// Caller puts how the caller was let in on the request's log lines:
// api_key (another app or a script), session (someone who logged in) or
// local (the local network, without a login). It runs after the gate.
func Caller(gate *auth.Auth) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(beaconlog.With(r.Context(), "caller", callerKind(gate, r))))
		})
	}
}

// callerKind works out the kind from what the gate tells. A local address
// that also sends a login cookie counts as a session, even if that cookie
// has run out: the gate doesn't say which of the two let it in.
func callerKind(gate *auth.Auth, r *http.Request) string {
	if auth.ViaAPIKey(r.Context()) {
		return "api_key"
	}
	mode := gate.Settings().Mode()
	if mode == auth.RequiredNone {
		return "local"
	}
	if _, err := r.Cookie(gate.CookieName()); err == nil || mode == auth.RequiredEverywhere {
		return "session"
	}
	return "local"
}

// LogErrors logs why a request was refused or failed, which the request
// line (status only) doesn't say: ERROR when the fault is Prism's, DEBUG
// when it is in the request.
func LogErrors(logger *slog.Logger) huma.Transformer {
	return func(hctx huma.Context, _ string, v any) (any, error) {
		e, ok := v.(*huma.ErrorModel)
		if !ok {
			return v, nil
		}
		level := slog.LevelDebug
		// 502, 503 and 504 speak of something outside, which has its own line.
		if e.Status == http.StatusInternalServerError {
			level = slog.LevelError
		}
		args := []any{"operation", hctx.Operation().OperationID, "status", e.Status, "reason", e.Detail}
		for _, d := range e.Errors {
			if d != nil {
				args = append(args, "error", d.Message)
				break
			}
		}
		logger.Log(hctx.Context(), level, "request not carried out", args...)
		return v, nil
	}
}
