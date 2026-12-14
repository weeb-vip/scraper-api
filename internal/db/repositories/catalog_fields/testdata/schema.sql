-- Test schema for the catalog_fields repository: the tables as
-- anime-scraper-go creates them (migrations
-- 1797177600000_catalog_taxonomy_and_sources, 1797177600003_external_id_gone
-- and 1797177600005_field_precedence, copied) and the merged columns of anime
-- and work.
DROP TABLE IF EXISTS field_precedence, field_provenance, source_record, external_id, anime, work CASCADE;

CREATE TABLE anime (
    id             uuid PRIMARY KEY,
    title_en       varchar,
    title_jp       varchar,
    title_romaji   varchar,
    type           varchar NOT NULL DEFAULT 'anime',
    image_url      varchar,
    synopsis       varchar,
    episodes       integer,
    status         varchar,
    duration       varchar,
    created_at     timestamp NOT NULL DEFAULT now(),
    updated_at     timestamp NOT NULL DEFAULT now(),
    start_date     timestamptz,
    end_date       timestamptz,
    mal_id         integer UNIQUE,
    source_work_id uuid
);

CREATE TABLE work (
    id             uuid PRIMARY KEY,
    mal_id         integer UNIQUE,
    type           varchar(32) NOT NULL DEFAULT 'MANGA',
    title_en       text,
    title_jp       text,
    synopsis       text,
    image_url      varchar(512),
    status         varchar(64),
    volumes        integer,
    chapters       integer,
    published_from timestamptz,
    published_to   timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    title_romaji   text
);

CREATE TABLE "external_id" (
    "media_kind" varchar(10)  NOT NULL,
    "source"     varchar(40)  NOT NULL,
    "source_id"  varchar(100) NOT NULL,
    "media_id"   uuid         NOT NULL,
    "url"        text,
    "matched_by" varchar(20)  NOT NULL DEFAULT 'source',
    "created_at" timestamptz  NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "checked_at" timestamptz,
    "gone_count" integer      NOT NULL DEFAULT 0,
    "gone_at"    timestamptz,
    "retired_at" timestamptz,
    PRIMARY KEY ("media_kind", "source", "source_id")
);

CREATE TABLE "source_record" (
    "media_kind" varchar(10)  NOT NULL,
    "source"     varchar(40)  NOT NULL,
    "source_id"  varchar(100) NOT NULL,
    "payload"    jsonb        NOT NULL DEFAULT '{}',
    "record"     jsonb        NOT NULL,
    "hash"       varchar(64)  NOT NULL DEFAULT '',
    "fetched_at" timestamptz  NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY ("media_kind", "source", "source_id")
);

CREATE TABLE "field_provenance" (
    "media_kind" varchar(10)  NOT NULL,
    "media_id"   uuid         NOT NULL,
    "field"      varchar(60)  NOT NULL,
    "source"     varchar(40)  NOT NULL,
    "locked"     boolean      NOT NULL DEFAULT false,
    "updated_at" timestamptz  NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "locked_by"  varchar(200),
    PRIMARY KEY ("media_kind", "media_id", "field")
);

CREATE TABLE "field_precedence" (
    "media_kind" varchar(10)  NOT NULL,
    "field"      varchar(60)  NOT NULL,
    "sources"    text[]       NOT NULL,
    "default_sources" text[]  NOT NULL,
    "updated_at" timestamptz  NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_by" varchar(200) NOT NULL DEFAULT 'seed',
    PRIMARY KEY ("media_kind", "field"),
    CONSTRAINT "field_precedence_sources" CHECK (cardinality("sources") > 0)
);

INSERT INTO "field_precedence" ("media_kind", "field", "sources", "default_sources")
SELECT d.kind, d.field, d.sources::text[], d.sources::text[] FROM (VALUES
    ('anime', 'title_romaji', '{anilist,myanimelist,kitsu}'),
    ('anime', 'title_en',     '{anilist,myanimelist,kitsu}'),
    ('anime', 'title_native', '{anilist,myanimelist,kitsu}'),
    ('anime', 'synopsis',     '{anilist,myanimelist,kitsu}'),
    ('anime', 'start_date',   '{anilist,myanimelist}'),
    ('anime', 'end_date',     '{anilist,myanimelist}'),
    ('anime', 'status',       '{anilist,myanimelist}'),
    ('anime', 'episodes',     '{myanimelist,anilist}'),
    ('anime', 'duration',     '{myanimelist,anilist}'),
    ('anime', 'source_work',  '{anilist,myanimelist}'),
    ('work',  'title_romaji', '{anilist,myanimelist,kitsu}'),
    ('work',  'title_en',     '{anilist,myanimelist,kitsu}'),
    ('work',  'title_native', '{anilist,myanimelist,kitsu}'),
    ('work',  'synopsis',     '{anilist,myanimelist,kitsu}'),
    ('work',  'start_date',   '{anilist,myanimelist}'),
    ('work',  'end_date',     '{anilist,myanimelist}'),
    ('work',  'status',       '{mangaupdates,myanimelist,anilist}'),
    ('work',  'chapters',     '{mangaupdates,myanimelist,anilist}'),
    ('work',  'volumes',      '{mangaupdates,myanimelist,anilist}')
) AS d (kind, field, sources);
