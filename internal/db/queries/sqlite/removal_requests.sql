-- name: CreateRemovalRequest :one
INSERT INTO removal_requests (id, path, size_bytes, modified_at_ns, reason, note, keep_path, requested_by, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetRemovalRequest :one
SELECT * FROM removal_requests WHERE id = ?;

-- name: GetPendingRemovalRequestByPath :one
SELECT * FROM removal_requests WHERE path = ? AND status = 'pending';

-- name: ListRemovalRequestsByStatus :many
SELECT * FROM removal_requests WHERE status = ? ORDER BY created_at DESC, id LIMIT ?;

-- name: CountPendingRemovalRequests :one
SELECT COUNT(*) FROM removal_requests WHERE status = 'pending';

-- name: ResolveRemovalRequest :exec
UPDATE removal_requests SET status = ?, resolved_at = ?, last_error = '' WHERE id = ? AND status = 'pending';

-- name: SetRemovalRequestError :exec
UPDATE removal_requests SET last_error = ? WHERE id = ?;
