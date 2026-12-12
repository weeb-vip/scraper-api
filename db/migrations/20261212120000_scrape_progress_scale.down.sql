CREATE INDEX IF NOT EXISTS scrape_run_item_state ON scrape_run_item (run_name, state);
DROP INDEX IF EXISTS scrape_run_item_state_kind;
DROP INDEX IF EXISTS scrape_run_item_queue;
DROP INDEX IF EXISTS scrape_run_item_problem_path;
ALTER TABLE scrape_run_item
    DROP COLUMN IF EXISTS problems_below,
    DROP COLUMN IF EXISTS children;
