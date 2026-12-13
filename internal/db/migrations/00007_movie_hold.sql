-- +goose Up

-- A movie whose last file was removed through a removal request is held:
-- nothing automatic (RSS sync, search on add, a bulk search) fetches it
-- again. The hold ends when a person asks for the movie, or a file for it
-- is imported. NULL = not held. Its status and monitoring are untouched.
ALTER TABLE movies ADD COLUMN held_since TEXT;

-- +goose Down
ALTER TABLE movies DROP COLUMN held_since;
