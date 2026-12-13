-- name: CreateIndexerConfig :one
INSERT INTO indexer_configs (id, name, kind, enabled, priority, settings, min_seeders, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetIndexerConfig :one
SELECT * FROM indexer_configs WHERE id = ?;

-- name: ListIndexerConfigs :many
SELECT * FROM indexer_configs ORDER BY priority ASC, name ASC;

-- name: ListEnabledIndexers :many
SELECT * FROM indexer_configs WHERE enabled = TRUE ORDER BY priority ASC, name ASC;

-- name: UpdateIndexerConfig :one
UPDATE indexer_configs SET
    name        = ?,
    kind        = ?,
    enabled     = ?,
    priority    = ?,
    settings    = ?,
    min_seeders = ?,
    updated_at  = ?
WHERE id = ?
RETURNING *;

-- name: DeleteIndexerConfig :exec
DELETE FROM indexer_configs WHERE id = ?;

-- name: CreateGrabHistory :one
INSERT INTO grab_history (
    id, movie_id, indexer_id, release_guid, release_title,
    release_source, release_resolution, release_codec, release_hdr,
    protocol, size, download_client_id, client_item_id, grabbed_at,
    download_status, downloaded_bytes, score_breakdown, release_edition
) VALUES (
    ?, ?, ?, ?, ?,
    ?, ?, ?, ?,
    ?, ?, ?, ?, ?,
    ?, ?, ?, ?
)
RETURNING *;

-- name: ListGrabHistoryByMovie :many
SELECT * FROM grab_history WHERE movie_id = ? ORDER BY grabbed_at DESC;

-- name: ListGrabHistory :many
SELECT * FROM grab_history ORDER BY grabbed_at DESC LIMIT ?;

-- name: UpdateGrabStatus :exec
UPDATE grab_history
SET download_status = ?, downloaded_bytes = ?
WHERE id = ?;

-- name: ListActiveGrabs :many
SELECT * FROM grab_history
WHERE client_item_id IS NOT NULL
  AND download_status NOT IN ('completed', 'failed', 'removed')
ORDER BY grabbed_at DESC;

-- name: MarkGrabRemoved :exec
UPDATE grab_history SET download_status = 'removed' WHERE id = ?;

-- name: ListGrabHistoryByStatus :many
SELECT * FROM grab_history WHERE download_status = ? ORDER BY grabbed_at DESC LIMIT ?;

-- name: ListGrabHistoryByStatusSince :many
-- Powers the Activity-page "Needs attention" rail: returns recent
-- failed/removed/stalled grabs within a time window. grab_history.grabbed_at
-- is TEXT-encoded RFC3339 so the comparison is lexicographic but
-- order-preserving.
SELECT * FROM grab_history
WHERE download_status = sqlc.arg('status')
  AND grabbed_at > sqlc.arg('since')
ORDER BY grabbed_at DESC
LIMIT sqlc.arg('limit');

-- name: ListGrabHistoryByProtocol :many
SELECT * FROM grab_history WHERE protocol = ? ORDER BY grabbed_at DESC LIMIT ?;

-- name: ListGrabHistoryByStatusAndProtocol :many
SELECT * FROM grab_history WHERE download_status = ? AND protocol = ? ORDER BY grabbed_at DESC LIMIT ?;

-- name: GetGrabByID :one
SELECT * FROM grab_history WHERE id = ?;

-- name: GetLatestGrabByClientItemID :one
-- The grab a download client knows by this id (for a torrent, its info
-- hash). An id can come back after a grab was removed and made again, so
-- the newest wins. Hashes are compared without regard to case.
SELECT * FROM grab_history
WHERE lower(client_item_id) = lower(sqlc.arg('client_item_id'))
ORDER BY grabbed_at DESC
LIMIT 1;

-- name: GetLastCompletedGrabBefore :one
-- The movie's newest finished download grabbed no later than the given
-- time: the best guess at where a file imported at that time came from,
-- when the import did not record it.
SELECT * FROM grab_history
WHERE movie_id = sqlc.arg('movie_id')
  AND download_status = 'completed'
  AND grabbed_at <= sqlc.arg('before')
ORDER BY grabbed_at DESC
LIMIT 1;
