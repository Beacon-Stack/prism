-- +goose Up

-- The grab a movie file was downloaded by, set when the import knows it.
-- NULL for files found by a library scan, imported from a download Prism
-- did not grab, or imported before this column existed.
ALTER TABLE movie_files ADD COLUMN grab_id TEXT;

-- +goose Down
ALTER TABLE movie_files DROP COLUMN grab_id;
