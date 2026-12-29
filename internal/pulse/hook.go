package pulse

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/beacon-stack/prism/internal/core/downloader"
	"github.com/beacon-stack/prism/internal/core/indexer"
)

// SyncHandler returns an http.HandlerFunc that triggers an immediate
// sync of indexers and download clients from the Pulse control plane.
// Called by Pulse when configs change.
//
// POST /api/v1/hooks/pulse/sync
func (i *Integration) SyncHandler(indexerSvc *indexer.Service, dlSvc *downloader.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, `{"status":405}`, http.StatusMethodNotAllowed)
			return
		}

		go func() {
			ctx := context.Background()
			if err := i.counted(ctx, "indexers", i.SyncIndexers(ctx, indexerSvc)); err != nil {
				i.logger.Warn("pulse: push-triggered indexer sync failed", "error", err)
			}
			if err := i.counted(ctx, "download_clients", i.SyncDownloadClients(ctx, dlSvc)); err != nil {
				i.logger.Warn("pulse: push-triggered download client sync failed", "error", err)
			}
		}()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "accepted"})
	}
}
