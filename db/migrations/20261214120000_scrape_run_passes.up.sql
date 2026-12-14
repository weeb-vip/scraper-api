-- A run can be several passes of the scraper under one SCRAPE_RUN (the
-- AniList CronJob syncs anime, then manga, in one pod), each with its own
-- run.started and run.summary. passes keeps those events (and each pass's
-- newest run.expected) as JSON, so the fold can tell when the last pass has
-- ended; NULL for a run recorded before. passes_started and passes_ended
-- count them. events counts the events folded: the run's size, which seq no
-- longer says once the scraper seeds it from the clock.
ALTER TABLE scrape_run
    ADD COLUMN IF NOT EXISTS passes         JSONB,
    ADD COLUMN IF NOT EXISTS passes_started INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS passes_ended   INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS events         BIGINT  NOT NULL DEFAULT 0;

-- Until now each seq started at 1 and counted every event.
UPDATE scrape_run SET events = last_seq WHERE events = 0 AND last_seq > 0;

-- Repair runs folded before passes were known, from the last two days:
-- a later pass's run.started moved started_at to that pass's start; take
-- the run's first item instead, when it is earlier.
UPDATE scrape_run r SET started_at = f.first
FROM (
    SELECT i.run_name, min(i.queued_at) AS first
    FROM scrape_run_item i
    JOIN scrape_run s ON s.name = i.run_name
    WHERE s.last_seq > 0 AND s.last_event_at > now() - interval '2 days'
    GROUP BY i.run_name
) f
WHERE r.name = f.run_name AND f.first < r.started_at;

-- And an earlier pass's run.summary ended the run while later passes went
-- on: a run whose events go on after its end has not ended (the next
-- summary, or the Job's end, ends it).
UPDATE scrape_run SET ended_at = NULL
WHERE ended_at IS NOT NULL AND passes IS NULL
  AND last_event_at > ended_at + interval '1 second';
