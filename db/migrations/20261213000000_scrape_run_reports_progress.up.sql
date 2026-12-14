-- Whether a run's scraper was set up to send progress events (SCRAPE_RUN and
-- NATSURL), so the run page can tell "not reported yet" from "never will".
-- Runs recorded before this keep the old reading: they might report.
ALTER TABLE scrape_run
    ADD COLUMN IF NOT EXISTS reports_progress BOOLEAN NOT NULL DEFAULT TRUE;
