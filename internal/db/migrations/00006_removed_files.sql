-- +goose Up

-- A removal request being carried out: set while the file is checked and
-- moved to the recycle bin, which can take minutes for a large file on a
-- network share. The request stays 'pending' meanwhile. Nothing survives
-- a restart, so it is cleared on startup.
ALTER TABLE removal_requests ADD COLUMN checking_since TEXT;

-- What was removed through a removal request: enough to find the file in
-- the recycle bin and put it back, or to download it again.
--
-- The movie's title and year are copied so the record still reads right
-- after the movie is deleted (movie_id is then NULL). release_link says
-- how the release_* fields were found: 'recorded' when the file's import
-- recorded its grab, 'guessed' when it was taken to be the movie's last
-- completed grab before the file was imported, '' when nothing is known.
CREATE TABLE removed_files (
    id                 TEXT PRIMARY KEY,
    removal_request_id TEXT    NOT NULL DEFAULT '',
    path               TEXT    NOT NULL,
    size_bytes         BIGINT  NOT NULL,
    movie_id           TEXT    REFERENCES movies(id) ON DELETE SET NULL,
    movie_title        TEXT    NOT NULL DEFAULT '',
    movie_year         INTEGER NOT NULL DEFAULT 0,
    quality_json       TEXT    NOT NULL DEFAULT '{}',
    edition            TEXT,
    mediainfo_json     TEXT    NOT NULL DEFAULT '',
    imported_at        TEXT    NOT NULL DEFAULT '',
    bin_path           TEXT    NOT NULL,
    removed_at         TEXT    NOT NULL,
    requested_by       TEXT    NOT NULL DEFAULT '',
    reason             TEXT    NOT NULL DEFAULT '',
    note               TEXT    NOT NULL DEFAULT '',
    release_link       TEXT    NOT NULL DEFAULT ''
                       CHECK (release_link IN ('', 'recorded', 'guessed')),
    grab_id            TEXT,
    release_title      TEXT    NOT NULL DEFAULT '',
    release_guid       TEXT    NOT NULL DEFAULT '',
    indexer_id         TEXT,
    protocol           TEXT    NOT NULL DEFAULT '',
    release_size       BIGINT  NOT NULL DEFAULT 0,
    -- The download client's id for the download: a torrent's info hash.
    client_item_id     TEXT    NOT NULL DEFAULT '',
    -- Set while the file is being moved back out of the recycle bin.
    restoring_since    TEXT,
    restored_at        TEXT,
    -- Why the last attempt to put it back failed.
    last_error         TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX removed_files_removed_at ON removed_files(removed_at DESC);
CREATE INDEX removed_files_movie_id   ON removed_files(movie_id);

-- +goose Down

DROP TABLE IF EXISTS removed_files;
ALTER TABLE removal_requests DROP COLUMN checking_since;
