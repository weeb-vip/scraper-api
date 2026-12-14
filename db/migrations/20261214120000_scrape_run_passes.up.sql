-- A run can be several passes of the scraper under one SCRAPE_RUN (the
-- AniList CronJob syncs anime, then manga, in one pod), each with its own
-- run.started and run.summary. passes keeps those events (and each pass's
-- newest run.expected, and the run's latest event) as JSON, so the fold can
-- tell when the last pass has ended; NULL for a run recorded before.
-- passes_started and passes_ended count them. events counts the events
-- folded: the run's size, and the live stream's cursor, which seq cannot be
-- (an older scraper restarts it in each process).
ALTER TABLE scrape_run
    ADD COLUMN IF NOT EXISTS passes         JSONB,
    ADD COLUMN IF NOT EXISTS passes_started INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS passes_ended   INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS events         BIGINT  NOT NULL DEFAULT 0;

-- changed: the run's events count when an event last changed the item, what
-- the live stream pages by. 0 for items last changed before this; last_seq
-- stands in for those (it was the stream's cursor until now). The index
-- covers only items changed from now on, so it builds at once.
ALTER TABLE scrape_run_item
    ADD COLUMN IF NOT EXISTS changed BIGINT NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS scrape_run_item_changed
    ON scrape_run_item (run_name, changed) WHERE changed > 0;

-- Until now each seq started at 1 and counted every event: carry on from
-- there, so a stream's cursor taken from last_seq stays valid.
UPDATE scrape_run SET events = last_seq WHERE events = 0 AND last_seq > 0;

-- Repair runs of several passes the old fold got wrong, from the last two
-- days. Their signature: items queued after the run's ended_at with seqs
-- below its last -- a later process restarted seq at 1, so an earlier
-- pass's run.summary ended the run while the next went on (and that pass's
-- run.started moved started_at). A run of one pass queues nothing after its
-- summary and is left alone.
--
-- Such a run gets its passes written out: the first from its first item to
-- the summary it has (its deduped kept), the second from the first item
-- queued after that; ended_at is cleared, so the second pass's summary, or
-- the Job's end, ends it. started_at goes back to the first item.
WITH multi AS (
    SELECT r.name, f.first_at, p2.second_at, p2.second_seq
    FROM scrape_run r
    CROSS JOIN LATERAL (
        SELECT min(i.queued_at) AS second_at, min(i.queue_seq) AS second_seq
        FROM scrape_run_item i
        WHERE i.run_name = r.name
          AND i.queued_at > r.ended_at + interval '1 second'
          AND i.queue_seq < r.last_seq
    ) p2
    CROSS JOIN LATERAL (
        SELECT min(i.queued_at) AS first_at FROM scrape_run_item i WHERE i.run_name = r.name
    ) f
    WHERE r.passes IS NULL AND r.ended_at IS NOT NULL AND r.last_seq > 0
      AND r.last_event_at > now() - interval '2 days'
      AND p2.second_at IS NOT NULL
)
UPDATE scrape_run r SET
    started_at = LEAST(r.started_at, m.first_at),
    ended_at = NULL,
    passes_started = 2,
    passes_ended = 1,
    passes = jsonb_build_object(
        'starts', jsonb_build_array(
            jsonb_build_object('seq', 0, 'ts', floor(extract(epoch FROM LEAST(r.started_at, m.first_at)) * 1000)::bigint, 'legacy', true),
            jsonb_build_object('seq', GREATEST(m.second_seq - 1, 0), 'ts', floor(extract(epoch FROM m.second_at) * 1000)::bigint - 1, 'legacy', true)),
        'ends', jsonb_build_array(
            jsonb_build_object('seq', r.last_seq, 'ts', floor(extract(epoch FROM r.ended_at) * 1000)::bigint, 'deduped', r.deduped, 'legacy', true)),
        'expected', CASE WHEN r.expected IS NULL THEN '[]'::jsonb ELSE jsonb_build_array(
            jsonb_build_object('seq', r.expected_seq, 'ts', floor(extract(epoch FROM r.ended_at) * 1000)::bigint, 'n', r.expected, 'more', r.expected_more, 'legacy', true)) END,
        'latest', jsonb_build_object('seq', r.last_seq, 'ts', floor(extract(epoch FROM r.last_event_at) * 1000)::bigint, 'legacy', true))
FROM multi m
WHERE r.name = m.name;
