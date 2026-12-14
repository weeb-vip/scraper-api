# scraper-api

Anime metadata from [TheTVDB](https://thetvdb.com), and the links between their
records and weeb.vip's own.

A Go GraphQL service built with [gqlgen](https://gqlgen.com) with federation
support. PostgreSQL through GORM, [Chi](https://go-chi.io) for the HTTP layer,
and Cobra for the CLI around it.

Its endpoints are authenticated: this is an internal service for enriching the
catalogue, not something the site calls on a reader's behalf.

## What it links

The migrations tell the story — a TheTVDB link, then seasons, then creation and
name records against it. That mapping is what lets a series in the catalogue
pick up artwork, episode lists and air dates from TheTVDB without the two ever
sharing an id.

`internal/services/thetvdb_api` is the client; the resolvers around it expose
the results.

## Running it

Requires Go and PostgreSQL, and TheTVDB API credentials.

```sh
make migrate                  # bring the database up to date
go run cmd/main.go server     # the GraphQL server
```

`config/config.dev.json` is the local config; `config/config.go` has the shape,
and environment variables override it.

## Schema and generated code

```sh
make gql        # regenerate resolvers from graph/schema.graphqls
make mocks      # regenerate test mocks
make generate   # both
```

## Migrations

```sh
make create-migration name=add_something
make migrate
```

## Scrape triggers

With `SCRAPE_TRIGGERS_ENABLED=true`, `/api/scrapes` lets the admin panel start
scrapes and watch them. Each scrape is a Kubernetes Job copied from a CronJob
(image, env and resources stay in GitOps); only the command changes.

| Method | Path | |
|---|---|---|
| `GET` | `/api/scrapes/` | recent runs, manual and scheduled |
| `POST` | `/api/scrapes/` | start one (`kind`: `seasonal`, `year`, `anime`, `manga`, `collect`, `items`, `anilist`, `cronjob`) |
| `GET` | `/api/scrapes/sources` | the scrape request's choices and the source registry the admin panel's form is drawn from |
| `POST` | `/api/scrapes/requests` | start a scrape request: one run per source, labelled with one request id |
| `POST` | `/api/scrapes/requests/preview` | what that request would start (summary and command per run), starting nothing |
| `GET` | `/api/scrapes/{name}` | one run |
| `DELETE` | `/api/scrapes/{name}` | cancel (deletes the Job) |
| `GET` | `/api/scrapes/{name}/logs?follow=1&tail=1000` | logs as server-sent events: `status`, `log`, then `end` |

Only one MAL scrape runs at a time; a second gets `409` unless the request sets
`"force": true`. The same goes for AniList syncs (`kind: anilist`), which
share AniList's request budget but not MAL's, so a sync and a MAL scrape can
run together. An AniList sync runs the Go scraper's `sync anilist` (`mode`
`season` with `season`/`year`, `ids` with `titles`, or `updated` with
`updatedSince` such as `7d`, `year` with `year`, `all`, or `fromCatalog` with
`includeMatched`; `target` anime or manga; `dryRun`; `limit`). It
is refused with `400` while the scraper CronJob still runs the Node image,
which has no AniList sync. The routes have no auth of their own: they are reached only
through the admin panel's oauth2-proxy. The public gateway forwards nothing but
`/graphql`. In the cluster the pod's service account needs a Role allowing it to
get CronJobs, create/get/list/delete Jobs, and get/list pods and `pods/log`.
Locally it uses your kubeconfig's current context.

### Scrape requests

A scrape request asks the same three things whatever the source:

```json
{"media": "anime",
 "scope": {"type": "season", "season": "WINTER", "year": 2027},
 "sources": [{"id": "mal", "options": {"data": ["main", "characters"]}},
             {"id": "anilist", "options": {"dryRun": true}}]}
```

`scope.type` is `season` (with `season`, `year`), `year` (`year`), `ids`
(`titles`: URLs or ids of any picked source; a URL goes to the source it
names, a bare id to the one picked source it fits), `updated` (`since`:
`1d` to `365d`, or hours like `12h`; `all` for every new link where the
registry allows it, MyAnimeList only), `catalog` (the titles we have) or `all`. Each source is one
entry in `internal/services/scrape_jobs/registry.go`: for every media and
scope it says whether it can, with a reason when it cannot, which options
it takes, and how it builds its command. `GET /api/scrapes/sources` serves
the same entries, so the admin panel's form needs no change for a new
source, and a request the form would not offer gets `400` with the
registry's reason. MyAnimeList runs keep the one-MAL-scrape-at-a-time rule;
an API sync (AniList, TheTVDB, MangaDex, MangaUpdates) waits only for
another run of the same source, including a Job of that source's own
CronJob (`SCRAPE_TVDB_CRONJOB`, default `tvdb-sync`, which the TheTVDB
source runs with `--derive-all` when asked; `SCRAPE_ANILIST_CRONJOB`,
default `anime-scraper-anilist-sync`). Running one of those CronJobs as-is
waits for that source's runs the same way. A request starts all its runs or
none: busy checks are made once, after planning, right before the Jobs are
created, and if a create fails the Jobs already created are deleted and the
answer (`500`, or `409` for a name clash) names the source that failed;
the cluster's error is logged, not returned. An option left out takes its
default (MyAnimeList's `data` is every part the media has, sent as no
`--data`); `null` is refused. A missing CronJob is a `400` naming it, and
the preview shows it on that source's run (`error`) and still plans the
others.
