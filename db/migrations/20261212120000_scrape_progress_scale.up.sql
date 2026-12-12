-- Keeps the run page fast on runs of 100k+ items: counters the fold keeps on
-- each item instead of counting below every listed row on every request,
-- and indexes the list's sorts and queue positions can walk.

ALTER TABLE scrape_run_item
    -- How many items this one queued directly.
    ADD COLUMN IF NOT EXISTS children       INT NOT NULL DEFAULT 0,
    -- How many items anywhere below this one are failed or retrying.
    ADD COLUMN IF NOT EXISTS problems_below INT NOT NULL DEFAULT 0;

-- Existing runs: fill the counters in once.
UPDATE scrape_run_item p SET children = c.n
FROM (
    SELECT run_name, parent_id, count(*) AS n
    FROM scrape_run_item WHERE parent_id IS NOT NULL
    GROUP BY run_name, parent_id
) c
WHERE p.run_name = c.run_name AND p.id = c.parent_id;

UPDATE scrape_run_item p SET problems_below = a.n
FROM (
    SELECT d.run_name, anc.id, count(*) AS n
    FROM scrape_run_item d,
         unnest((string_to_array(d.path, '/'))[1:array_length(string_to_array(d.path, '/'), 1) - 1]) AS anc(id)
    WHERE d.state IN ('failed', 'retrying')
    GROUP BY d.run_name, anc.id
) a
WHERE p.run_name = a.run_name AND p.id = a.id;

-- Queue positions: the queued and retrying items of a run in queue order.
CREATE INDEX IF NOT EXISTS scrape_run_item_queue
    ON scrape_run_item (run_name, queue_seq, id)
    WHERE state IN ('queued', 'retrying');

-- Counting the problems below an item reads only the failed and retrying.
CREATE INDEX IF NOT EXISTS scrape_run_item_problem_path
    ON scrape_run_item (run_name, path text_pattern_ops)
    WHERE state IN ('failed', 'retrying');

-- Counts by state and kind without reading the rows.
CREATE INDEX IF NOT EXISTS scrape_run_item_state_kind ON scrape_run_item (run_name, state, kind);
DROP INDEX IF EXISTS scrape_run_item_state;
