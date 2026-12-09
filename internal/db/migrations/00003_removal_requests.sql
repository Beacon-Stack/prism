-- +goose Up

-- A file another Beacon app (Atlas) asks to have removed, for a person to
-- review. Prism never removes on a request alone: the row waits as
-- 'pending' until someone approves it ('removed') or dismisses it.
--
-- size_bytes and modified_at_ns describe the file when the request was
-- made; a file that has changed since is not removed. keep_path is the
-- copy the requester means to keep, when the file is a duplicate.
CREATE TABLE removal_requests (
    id             TEXT PRIMARY KEY,
    path           TEXT    NOT NULL,
    size_bytes     BIGINT  NOT NULL,
    modified_at_ns BIGINT  NOT NULL DEFAULT 0,
    reason         TEXT    NOT NULL DEFAULT 'other'
                   CHECK (reason IN ('duplicate_title', 'duplicate_identical', 'other')),
    note           TEXT    NOT NULL DEFAULT '',
    keep_path      TEXT    NOT NULL DEFAULT '',
    requested_by   TEXT    NOT NULL DEFAULT '',
    status         TEXT    NOT NULL DEFAULT 'pending'
                   CHECK (status IN ('pending', 'removed', 'dismissed')),
    -- Why the last attempt to remove it failed; the request stays pending.
    last_error     TEXT    NOT NULL DEFAULT '',
    created_at     TEXT    NOT NULL,
    resolved_at    TEXT
);

-- One open request per file.
CREATE UNIQUE INDEX removal_requests_pending_path ON removal_requests(path) WHERE status = 'pending';
CREATE INDEX removal_requests_status ON removal_requests(status, created_at);

-- +goose Down

DROP TABLE IF EXISTS removal_requests;
