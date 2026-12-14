DROP INDEX IF EXISTS scrape_run_item_changed;
ALTER TABLE scrape_run_item DROP COLUMN IF EXISTS changed;
ALTER TABLE scrape_run
    DROP COLUMN IF EXISTS passes,
    DROP COLUMN IF EXISTS passes_started,
    DROP COLUMN IF EXISTS passes_ended,
    DROP COLUMN IF EXISTS events;
