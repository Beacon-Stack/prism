-- +goose Up

-- Other names (hard links) of the file a request names, inside the
-- libraries, removed with it: a JSON array of paths.
ALTER TABLE removal_requests ADD COLUMN also_paths TEXT NOT NULL DEFAULT '[]';

-- The other names removed with a file, made again as hard links on
-- restore; and what could not be done to them.
ALTER TABLE removed_files ADD COLUMN also_paths TEXT NOT NULL DEFAULT '[]';
ALTER TABLE removed_files ADD COLUMN warning TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE removed_files DROP COLUMN warning;
ALTER TABLE removed_files DROP COLUMN also_paths;
ALTER TABLE removal_requests DROP COLUMN also_paths;
