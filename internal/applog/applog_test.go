package applog_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"

	"github.com/beacon-stack/prism/internal/applog"
	"github.com/beacon-stack/prism/internal/testutil"
)

func TestClean(t *testing.T) {
	cases := map[string]string{
		`Get "http://tracker.example:9696/api?t=search&apikey=SECRET": context deadline exceeded`: `Get "tracker.example:9696": context deadline exceeded`,
		`fetch https://user:SECRET@host.example/dl/SECRET/file.torrent, giving up`:                `fetch host.example, giving up`,
		`added magnet:?xt=urn:btih:abc&tr=http%3A%2F%2Ft%2FSECRET to client`:                      `added magnet:*** to client`,
		`{"api_key":"SECRET","n":1}`:                    `{"api_key":"***","n":1}`,
		`apikey=SECRET&limit=5`:                         `apikey=***&limit=5`,
		`Authorization: Bearer SECRETSECRET`:            `Authorization: Bearer ***`,
		`bad token: unexpected EOF`:                     `bad token: unexpected EOF`,
		`/movies/Heat (1995)/Heat (1995) - Bluray.mkv`:  `/movies/Heat (1995)/Heat (1995) - Bluray.mkv`,
		`Mission: Impossible - Fallout 2018 1080p x264`: `Mission: Impossible - Fallout 2018 1080p x264`,
	}
	for in, want := range cases {
		if got := applog.Clean(in); got != want {
			t.Errorf("Clean(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestRedact_CoversMessagesFieldsAndBoundFields(t *testing.T) {
	logger, out := testutil.NewLog(t)
	urlErr := &url.Error{Op: "Get", URL: "http://h.example/x?apikey=SECRET", Err: errors.New("refused")}
	logger.With("url", "http://h.example/SECRET").WithGroup("g").Info("calling http://h.example/?token=SECRET",
		"error", urlErr, "api_key", "SECRET", slog.Group("inner", "password", "SECRET"), "urls", []string{"http://h.example/SECRET"})
	text := out.Text()
	if strings.Contains(text, "SECRET") {
		t.Fatalf("a secret got through: %s", text)
	}
	if !strings.Contains(text, "refused") || !strings.Contains(text, "h.example") {
		t.Fatalf("the cause and the host should remain: %s", text)
	}
}

func TestFailures_ErrorOnlyWhenAPersonIsNeeded(t *testing.T) {
	logger, out := testutil.NewLog(t)
	f := applog.NewFailures(logger)
	ctx := context.Background()

	f.Failed(ctx, "a", false, "failed")
	f.Failed(ctx, "a", false, "failed")
	f.Failed(ctx, "a", true, "failed") // now refused: worth saying again
	f.Failed(ctx, "a", true, "failed")
	f.OK(ctx, "a", "answers again")
	f.OK(ctx, "a", "answers again")

	var levels []string
	for _, e := range append(out.Find("failed"), out.Find("answers again")...) {
		levels = append(levels, e.Level)
	}
	if got, want := strings.Join(levels, " "), "WARN DEBUG ERROR DEBUG INFO"; got != want {
		t.Errorf("levels = %s, want %s", got, want)
	}
}

func TestRefused(t *testing.T) {
	for text, want := range map[string]bool{
		"torznab: server returned HTTP 401":               true,
		"newznab error 100: Incorrect user credentials":   true,
		"qbittorrent: authentication failed":              true,
		"context deadline exceeded":                       false,
		"torznab: server returned HTTP 500":               false,
		"dial tcp 10.0.0.1:4012: connect: no route found": false,
	} {
		if got := applog.Refused(errors.New(text)); got != want {
			t.Errorf("Refused(%q) = %v, want %v", text, got, want)
		}
	}
	if applog.Refused(nil) {
		t.Error("Refused(nil) = true")
	}
}

func TestTrigger_TheOutermostCallerWins(t *testing.T) {
	ctx := applog.Trigger(applog.Trigger(context.Background(), "manual"), "automatic")
	fields := beaconlog.Fields(ctx)
	if len(fields) != 1 || fields[0].Value.String() != "manual" {
		t.Errorf("fields = %v, want trigger=manual", fields)
	}
}

func TestOutbound_LogsHostStatusAndNoAddress(t *testing.T) {
	logger, out := testutil.NewLog(t)
	prev := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(prev) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	defer srv.Close()
	client := &http.Client{Transport: applog.Outbound("indexer", http.DefaultTransport)}
	ctx := beaconlog.With(context.Background(), "grab_id", "g1")
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/SECRET/dl?apikey=SECRET", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	if n := len(out.Find("outbound call", "component", "indexer", "status", 418, "grab_id", "g1")); n != 1 {
		t.Errorf("got %d lines, want 1: %s", n, out.Text())
	}
	if strings.Contains(out.Text(), "SECRET") {
		t.Errorf("a secret got through: %s", out.Text())
	}
}

// Work on many things at once says so once; each change is at DEBUG.
func TestChangeLevel(t *testing.T) {
	ctx := context.Background()
	if got := applog.ChangeLevel(ctx); got != slog.LevelInfo {
		t.Errorf("a single change is at %v, want INFO", got)
	}
	if got := applog.ChangeLevel(applog.Bulk(ctx)); got != slog.LevelDebug {
		t.Errorf("a change within bulk work is at %v, want DEBUG", got)
	}
}

func TestDiff_OnlyWhatChanged(t *testing.T) {
	got := applog.Diff("monitored", true, false, "title", "A", "A")
	if len(got) != 2 || got[0] != "monitored" || got[1] != "true -> false" {
		t.Errorf("Diff = %v, want monitored: true -> false only", got)
	}
}

// Refused credentials need a person; anything else may pass by itself.
func TestTested_Levels(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"answers": {nil, "INFO"},
		"refused": {errors.New("HTTP 401"), "ERROR"},
		"down":    {errors.New("connection refused"), "WARN"},
	} {
		var b strings.Builder
		applog.Tested(context.Background(), slog.New(slog.NewTextHandler(&b, nil)), "indexer", "i1", tc.err)
		if !strings.Contains(b.String(), "level="+tc.want+" ") {
			t.Errorf("%s: %q, want level %s", name, b.String(), tc.want)
		}
	}
}
