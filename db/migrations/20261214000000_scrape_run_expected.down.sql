ALTER TABLE scrape_run
    DROP COLUMN IF EXISTS expected,
    DROP COLUMN IF EXISTS expected_more,
    DROP COLUMN IF EXISTS expected_seq;
