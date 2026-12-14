-- The relabelled kubectl runs keep their corrected labels: the old ones
-- were wrong.
ALTER TABLE scrape_run DROP COLUMN IF EXISTS reports_progress;
