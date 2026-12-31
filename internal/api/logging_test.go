package api_test

import (
	"net/http"
	"testing"
	"time"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"

	"github.com/beacon-stack/prism/internal/api"
	"github.com/beacon-stack/prism/internal/config"
	"github.com/beacon-stack/prism/internal/core/tag"
	"github.com/beacon-stack/prism/internal/testutil"
)

// A change made through the API is one INFO line from the part of the app
// that made it and one for the request, tied by request_id, and says what
// kind of caller asked.
func TestLogging_APIChange(t *testing.T) {
	logger, log := testutil.NewLog(t)
	tags := tag.NewService(testutil.NewTestDB(t))
	tags.SetLogger(beaconlog.Component(logger, "tags"))
	router := api.NewRouter(api.RouterConfig{
		Auth: config.Secret(testAPIKey), Logger: beaconlog.Component(logger, "api"), StartTime: time.Now(), TagService: tags,
	})

	if rec := do(t, router, http.MethodPost, "/api/v1/tags", map[string]string{"name": "keep"}); rec.Code >= 300 {
		t.Fatalf("creating a tag: %d %s", rec.Code, rec.Body)
	}

	made := log.Find("tag created", "tag", "keep", "component", "tags", "caller", "api_key")
	if len(made) != 1 {
		t.Fatalf("tag created logged %d times, want 1. Log:\n%s", len(made), log.Text())
	}
	id, _ := made[0].Fields["request_id"].(string)
	if id == "" {
		t.Fatal("the change carries no request_id")
	}
	var request int
	for _, e := range log.AtLeast(0) {
		if e.Fields["request_id"] == id && e.Fields["path"] == "/api/v1/tags" {
			request++
		}
	}
	if request != 1 {
		t.Errorf("%d request lines at INFO with the change's request_id, want 1. Log:\n%s", request, log.Text())
	}

	// Reading is not worth a line at INFO.
	before := len(log.AtLeast(0))
	do(t, router, http.MethodGet, "/api/v1/tags", nil)
	if n := len(log.AtLeast(0)); n != before {
		t.Errorf("a GET added %d lines at INFO", n-before)
	}
}

// Why a request was refused is in the log, not only that it was.
func TestLogging_RefusedRequestSaysWhy(t *testing.T) {
	logger, log := testutil.NewLog(t)
	router := api.NewRouter(api.RouterConfig{
		Auth: config.Secret(testAPIKey), Logger: logger, StartTime: time.Now(), TagService: tag.NewService(testutil.NewTestDB(t)),
	})
	do(t, router, http.MethodPost, "/api/v1/tags", map[string]int{"name": 3})
	if len(log.Find("request not carried out", "status", http.StatusUnprocessableEntity)) != 1 {
		t.Errorf("no line says why the request was refused. Log:\n%s", log.Text())
	}
}
