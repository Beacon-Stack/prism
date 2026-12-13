-- +goose Up

-- Recycle bin (as in Radarr's Media Management > File Management, and the
-- same as Pilot's).
--
--   recycle_bin_path          folder files Prism removes are moved to,
--                             instead of being deleted; '' = none set
--   recycle_bin_cleanup_days  files older than this in the recycle bin are
--                             deleted; 0 = never
ALTER TABLE media_management ADD COLUMN recycle_bin_path TEXT NOT NULL DEFAULT '';
ALTER TABLE media_management ADD COLUMN recycle_bin_cleanup_days INTEGER NOT NULL DEFAULT 7;

-- +goose Down
ALTER TABLE media_management DROP COLUMN recycle_bin_cleanup_days;
ALTER TABLE media_management DROP COLUMN recycle_bin_path;
