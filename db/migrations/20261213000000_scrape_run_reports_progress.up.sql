-- Whether a run's scraper was set up to send progress events (SCRAPE_RUN and
-- NATSURL), so the run page can tell "not reported yet" from "never will".
-- NULL is unknown and read as reporting; saving the run's meta without it
-- keeps what is stored.
ALTER TABLE scrape_run
    ADD COLUMN IF NOT EXISTS reports_progress BOOLEAN;

-- Runs already recorded: one that sent any event reported; one that has
-- finished without a single event (no run.started, no item) did not.
UPDATE scrape_run SET reports_progress = TRUE
WHERE reports_progress IS NULL AND (last_seq > 0 OR started_at IS NOT NULL);

UPDATE scrape_run r SET reports_progress = FALSE
WHERE r.reports_progress IS NULL
  AND r.last_seq = 0 AND r.started_at IS NULL
  AND (r.status <> '' OR r.finished_at IS NOT NULL OR r.ended_at IS NOT NULL)
  AND NOT EXISTS (SELECT 1 FROM scrape_run_item i WHERE i.run_name = r.name);

-- Runs of a CronJob recorded as scheduled whose name is not one the CronJob
-- controller gives (<cronjob>-<scheduled minute>) were made by hand, with
-- `kubectl create job --from=cronjob/...`. Their Job (and its annotation)
-- may be gone, so the name is what is left to go by.
UPDATE scrape_run
SET scheduled    = FALSE,
    summary      = 'Manual run of ' || cron_job,
    triggered_by = CASE WHEN triggered_by = '' THEN 'kubectl' ELSE triggered_by END
WHERE scheduled
  AND cron_job <> ''
  AND summary = 'Scheduled run of ' || cron_job
  AND name !~ ('^' || regexp_replace(cron_job, '([.^$*+?()\[\]{}|\\])', '\\\1', 'g') || '-[0-9]+$');
