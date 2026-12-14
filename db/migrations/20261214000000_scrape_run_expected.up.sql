-- How many items a run expects in all, from the scraper's run.expected
-- event (an AniList sync reads its queries' totals): NULL when it sent none.
-- expected_more: the count can still grow (a floor). expected_seq is the
-- event's seq, so an older one folded late never replaces a newer one.
ALTER TABLE scrape_run
    ADD COLUMN IF NOT EXISTS expected      INTEGER,
    ADD COLUMN IF NOT EXISTS expected_more BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS expected_seq  BIGINT  NOT NULL DEFAULT 0;
