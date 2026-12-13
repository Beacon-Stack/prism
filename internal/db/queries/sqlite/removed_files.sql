-- name: CreateRemovedFile :one
INSERT INTO removed_files (
    id, removal_request_id, path, size_bytes, movie_id, movie_title, movie_year,
    quality_json, edition, mediainfo_json, imported_at, bin_path, removed_at,
    requested_by, reason, note, release_link, grab_id, release_title,
    release_guid, indexer_id, protocol, release_size, client_item_id, also_paths, warning
) VALUES (
    ?, ?, ?, ?, ?, ?, ?,
    ?, ?, ?, ?, ?, ?,
    ?, ?, ?, ?, ?, ?,
    ?, ?, ?, ?, ?, ?, ?
)
RETURNING *;

-- name: GetRemovedFile :one
SELECT * FROM removed_files WHERE id = ?;

-- name: ListRemovedFiles :many
SELECT * FROM removed_files ORDER BY removed_at DESC, id LIMIT ?;

-- name: StartRestore :execrows
-- Claims a record for putting its file back; 0 rows when it was already
-- put back or is being put back.
UPDATE removed_files SET restoring_since = ?, last_error = ''
WHERE id = ? AND restored_at IS NULL AND restoring_since IS NULL;

-- name: FinishRestore :exec
UPDATE removed_files SET restoring_since = NULL, restored_at = ?, last_error = '', warning = ? WHERE id = ?;

-- name: FailRestore :exec
UPDATE removed_files SET restoring_since = NULL, last_error = ? WHERE id = ?;

-- name: ClearRestores :exec
-- On startup: a restore that was under way when Prism stopped did not
-- finish.
UPDATE removed_files
SET restoring_since = NULL, last_error = 'Prism stopped while putting this file back. Check where it is and try again.'
WHERE restoring_since IS NOT NULL;

-- name: GetRemovedFileByRequest :one
SELECT * FROM removed_files WHERE removal_request_id = ? ORDER BY removed_at DESC LIMIT 1;
