-- Counts read when /metrics is scraped (internal/appmetrics).

-- name: CountMoviesByState :many
SELECT status, monitored, minimum_availability, COUNT(*) AS count
FROM movies
GROUP BY status, monitored, minimum_availability;

-- name: ListMovieFacts :many
-- What internal/availability needs to say where each movie stands.
SELECT id, tmdb_id, title, original_title, year, status, monitored FROM movies;

-- name: GetMovieTotals :one
SELECT
    (SELECT COUNT(DISTINCT movie_id) FROM movie_files)              AS with_file,
    (SELECT COUNT(*) FROM movies WHERE held_since IS NOT NULL)      AS held,
    (SELECT COUNT(*) FROM movie_files WHERE mediainfo_json = '')    AS files_unscanned;

-- name: ListLibraryTotals :many
SELECT
    l.id, l.name, l.root_path, l.min_free_space_gb,
    (SELECT COUNT(*) FROM movies m WHERE m.library_id = l.id)       AS movies,
    (SELECT COUNT(*) FROM movie_files mf JOIN movies m ON m.id = mf.movie_id
       WHERE m.library_id = l.id)                                   AS files,
    CAST((SELECT COALESCE(SUM(mf.size_bytes), 0) FROM movie_files mf JOIN movies m ON m.id = mf.movie_id
       WHERE m.library_id = l.id) AS INTEGER)                       AS bytes,
    (SELECT COUNT(*) FROM library_file_candidates c
       WHERE c.library_id = l.id)                                   AS untracked_files
FROM libraries l
ORDER BY l.name;

-- name: CountGrabsByStatus :many
SELECT download_status, protocol, COUNT(*) AS count
FROM grab_history
GROUP BY download_status, protocol;

-- name: CountGrabsByIndexer :many
-- Only indexers that are still set up: history keeps the ids of ones
-- removed long ago.
SELECT ic.id AS indexer_id, gh.download_status, COUNT(*) AS count
FROM grab_history gh
JOIN indexer_configs ic ON ic.id = gh.indexer_id
GROUP BY ic.id, gh.download_status;

-- name: CountRemovalRequestsByStatus :many
SELECT status, COUNT(*) AS count FROM removal_requests GROUP BY status;

-- name: ListWatchSyncStates :many
SELECT s.media_server_id, s.last_sync_at
FROM watch_sync_state s
JOIN media_server_configs c ON c.id = s.media_server_id;

-- name: GetSetupTotals :one
SELECT
    (SELECT COUNT(*) FROM quality_profiles)  AS quality_profiles,
    (SELECT COUNT(*) FROM custom_formats)    AS custom_formats,
    (SELECT COUNT(*) FROM tags)              AS tags,
    (SELECT COUNT(*) FROM collections)       AS collections,
    (SELECT COUNT(*) FROM import_exclusions) AS import_exclusions;
