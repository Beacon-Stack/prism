// Package mediaservers wires the event bus to the media server plugin system.
// The Dispatcher subscribes to import_complete events and triggers a library
// refresh on every enabled media server so new files appear immediately.
package mediaservers

import (
	"context"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/beacon-stack/prism/internal/applog"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/internal/events"
	"github.com/beacon-stack/prism/internal/instrument"
	"github.com/beacon-stack/prism/internal/registry"
)

// Dispatcher subscribes to the event bus and dispatches import_complete events
// to all enabled media server plugins.
type Dispatcher struct {
	q      dbgen.Querier
	reg    *registry.Registry
	bus    *events.Bus
	logger *slog.Logger

	refreshes *instrument.Calls // nil until Instrument
	failures  *applog.Failures  // by media server ID
}

// Instrument counts and times the library refreshes asked of media
// servers. Servers are labelled by id; prism_media_server_info
// (internal/appmetrics) gives each id its name. Call it once, before
// Subscribe.
func (d *Dispatcher) Instrument(reg prometheus.Registerer) {
	d.refreshes = instrument.NewCalls(reg, instrument.Opts{
		Total:    "prism_media_server_refreshes_total",
		Help:     "Times a media server was told to pick up an imported file, by outcome (ok, timeout, cancelled, failed).",
		Duration: "prism_media_server_refresh_duration_seconds",
		Labels:   []string{"media_server_id"},
	})
}

// NewDispatcher creates a Dispatcher. Call Subscribe() to start receiving events.
func NewDispatcher(q dbgen.Querier, reg *registry.Registry, bus *events.Bus, logger *slog.Logger) *Dispatcher {
	return &Dispatcher{q: q, reg: reg, bus: bus, logger: logger, failures: applog.NewFailures(logger)}
}

// Subscribe registers the dispatcher as a handler on the event bus.
func (d *Dispatcher) Subscribe() {
	d.bus.Subscribe(func(ctx context.Context, e events.Event) {
		if e.Type != events.TypeImportComplete {
			return
		}
		d.handle(ctx, e)
	})
}

func (d *Dispatcher) handle(ctx context.Context, e events.Event) {
	destPath, _ := e.Data["dest_path"].(string)
	if destPath == "" {
		d.logger.WarnContext(ctx, "mediaserver dispatcher: import_complete event missing dest_path")
		return
	}

	rows, err := d.q.ListEnabledMediaServers(ctx)
	if err != nil {
		d.logger.ErrorContext(ctx, "mediaserver dispatcher: could not load configs", "error", err)
		return
	}

	for _, row := range rows {
		ms, err := d.reg.NewMediaServer(row.Kind, []byte(row.Settings))
		if err != nil {
			d.failures.Failed(ctx, row.ID, true, "media server settings cannot be used",
				"media_server", row.Name,
				"media_server_id", row.ID,
				"kind", row.Kind,
				"error", err,
			)
			continue
		}

		start := time.Now()
		err = ms.RefreshLibrary(ctx, destPath)
		d.refreshes.Done(start, instrument.Outcome(ctx, err), row.ID)
		if err != nil {
			d.failures.Failed(ctx, row.ID, applog.Refused(err), "media server could not be told about a new file",
				"media_server", row.Name,
				"media_server_id", row.ID,
				"path", destPath,
				"error", err,
			)
			continue
		}
		d.failures.OK(ctx, row.ID, "media server answers again", "media_server", row.Name, "media_server_id", row.ID)
		d.logger.InfoContext(ctx, "media server told about a new file", "media_server", row.Name, "kind", row.Kind,
			"path", destPath, "duration_ms", time.Since(start).Milliseconds())
	}
}
