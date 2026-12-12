-- Per-item progress of scrape runs, folded from anime_scraper's item events
-- (NATS scrape.runs.<run>.items). Outlives the Job, whose pod and log go 48h
-- after it finishes.

CREATE TABLE IF NOT EXISTS scrape_run (
    name           TEXT PRIMARY KEY,
    kind           TEXT        NOT NULL DEFAULT '',
    summary        TEXT        NOT NULL DEFAULT '',
    triggered_by   TEXT        NOT NULL DEFAULT '',
    cron_job       TEXT        NOT NULL DEFAULT '',
    scheduled      BOOLEAN     NOT NULL DEFAULT FALSE,
    command        TEXT        NOT NULL DEFAULT '',
    pod            TEXT        NOT NULL DEFAULT '',
    workers        INT         NOT NULL DEFAULT 0,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- From the events: run.started, the latest event, and run.summary.
    started_at     TIMESTAMPTZ,
    last_event_at  TIMESTAMPTZ,
    ended_at       TIMESTAMPTZ,
    last_seq       BIGINT      NOT NULL DEFAULT 0,
    deduped        INT         NOT NULL DEFAULT 0,
    -- The Job's final state, kept once the Job itself is gone.
    status         TEXT        NOT NULL DEFAULT '',
    reason         TEXT        NOT NULL DEFAULT '',
    finished_at    TIMESTAMPTZ,
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS scrape_run_updated_at ON scrape_run (updated_at);

CREATE TABLE IF NOT EXISTS scrape_run_item (
    run_name      TEXT        NOT NULL REFERENCES scrape_run (name) ON DELETE CASCADE,
    id            TEXT        NOT NULL,
    kind          TEXT        NOT NULL,
    parent_id     TEXT,
    -- Ancestor ids joined by '/', ending in this id: the subtree of an item
    -- is every row whose path starts with its path and a '/'.
    path          TEXT        NOT NULL,
    depth         INT         NOT NULL DEFAULT 0,
    label         TEXT        NOT NULL DEFAULT '',
    url           TEXT        NOT NULL DEFAULT '',
    -- What the item was queued with, so a failed one can be queued again.
    data          JSONB       NOT NULL DEFAULT '{}',
    -- queued | running | retrying | ok | partial | failed
    state         TEXT        NOT NULL,
    attempt       INT         NOT NULL DEFAULT 0,
    max_attempts  INT         NOT NULL DEFAULT 1,
    worker        INT         NOT NULL DEFAULT 0,
    queued_at     TIMESTAMPTZ NOT NULL,
    -- The cluster's queue is FIFO and a retry joins the back: this is the
    -- seq of the event that last put the item in the queue.
    queue_seq     BIGINT      NOT NULL DEFAULT 0,
    started_at    TIMESTAMPTZ,
    finished_at   TIMESTAMPTZ,
    duration_ms   BIGINT      NOT NULL DEFAULT 0,
    error         TEXT        NOT NULL DEFAULT '',
    error_class   TEXT        NOT NULL DEFAULT '',
    warnings      JSONB       NOT NULL DEFAULT '[]',
    attempts      JSONB       NOT NULL DEFAULT '[]',
    -- The seq of the last event folded in; older events are ignored.
    last_seq      BIGINT      NOT NULL DEFAULT 0,
    PRIMARY KEY (run_name, id)
);

CREATE INDEX IF NOT EXISTS scrape_run_item_parent ON scrape_run_item (run_name, parent_id);
CREATE INDEX IF NOT EXISTS scrape_run_item_state ON scrape_run_item (run_name, state);
CREATE INDEX IF NOT EXISTS scrape_run_item_path ON scrape_run_item (run_name, path text_pattern_ops);
CREATE INDEX IF NOT EXISTS scrape_run_item_seq ON scrape_run_item (run_name, last_seq);
