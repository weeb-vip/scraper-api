package scrape_jobs

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sampleTitle is a title each source takes, for building every scope.
var sampleTitle = map[string]string{
	"mal":          "https://myanimelist.net/%s/5114",
	"anilist":      "https://anilist.co/%s/21",
	"mangadex":     "https://mangadex.org/title/a1c7c817-4e59-43b7-9365-09675a149a6f/one-piece",
	"mangaupdates": "https://www.mangaupdates.com/series/pb8uwds/one-piece",
}

func scopeFor(t TitleScope, media Media, source string) ScopeRequest {
	s := ScopeRequest{Type: t}
	switch t {
	case TitlesSeason:
		s.Season, s.Year = "WINTER", 2027
	case TitlesYear:
		s.Year = 2026
	case TitlesIDs:
		s.Titles = []string{strings.ReplaceAll(sampleTitle[source], "%s", string(media))}
	case TitlesUpdated:
		s.Since = "7d"
	}
	return s
}

func opts(kv ...any) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for i := 0; i+1 < len(kv); i += 2 {
		b, _ := json.Marshal(kv[i+1])
		out[kv[i].(string)] = b
	}
	return out
}

// TestRegistryIsComplete: every source answers every media and scope, with
// a reason wherever it cannot and a note wherever it can, so the form can
// always say why a source is off.
func TestRegistryIsComplete(t *testing.T) {
	ids := map[string]bool{}
	for _, src := range registry {
		assert.NotEmpty(t, src.ID)
		assert.False(t, ids[src.ID], "source %s listed twice", src.ID)
		ids[src.ID] = true
		assert.NotEmpty(t, src.Label, src.ID)
		require.NotNil(t, src.title, src.ID)
		require.NotNil(t, src.build, src.ID)

		require.Len(t, src.Media, len(mediaDefs), "%s answers every media", src.ID)
		for i, ms := range src.Media {
			assert.Equal(t, mediaDefs[i].ID, ms.Media, "%s media in order", src.ID)
			if !ms.Supported {
				assert.NotEmpty(t, ms.Reason, "%s %s says why not", src.ID, ms.Media)
				assert.Empty(t, ms.Scopes)
				continue
			}
			require.Len(t, ms.Scopes, len(scopeDefs), "%s %s answers every scope", src.ID, ms.Media)
			for j, ss := range ms.Scopes {
				assert.Equal(t, scopeDefs[j].ID, ss.Scope, "%s %s scopes in order", src.ID, ms.Media)
				if ss.Supported {
					assert.NotEmpty(t, ss.Note, "%s %s %s says what it does", src.ID, ms.Media, ss.Scope)
					assert.Empty(t, ss.Reason)
				} else {
					assert.NotEmpty(t, ss.Reason, "%s %s %s says why not", src.ID, ms.Media, ss.Scope)
				}
			}
		}

		optIDs := map[string]bool{}
		for _, o := range src.Options {
			assert.False(t, optIDs[o.ID], "%s option %s twice", src.ID, o.ID)
			optIDs[o.ID] = true
			switch o.Type {
			case OptionBool:
				assert.IsType(t, false, o.Default, o.ID)
			case OptionInt:
				assert.IsType(t, 0, o.Default, o.ID)
				require.NotNil(t, o.Min, o.ID)
				require.NotNil(t, o.Max, o.ID)
			case OptionChoices:
				assert.IsType(t, []string{}, o.Default, o.ID)
				assert.NotEmpty(t, o.Choices, o.ID)
			default:
				t.Errorf("%s option %s: unknown type %q", src.ID, o.ID, o.Type)
			}
		}
	}
}

// The run page tells a run's source from its kind, or for a scheduled run
// (kind cronjob) from its items: each run kind and item kind belongs to one
// source at most, and every source that reports items says what they add.
func TestRegistryClaimsRunAndItemKinds(t *testing.T) {
	runKinds, itemKinds := map[Kind]string{}, map[string]string{}
	for _, src := range registry {
		assert.NotNil(t, src.RunKinds, src.ID)
		assert.NotNil(t, src.ItemKinds, "%s: an empty list, not null, in the JSON", src.ID)
		for _, k := range src.RunKinds {
			assert.Empty(t, runKinds[k], "run kind %s claimed by %s and %s", k, runKinds[k], src.ID)
			runKinds[k] = src.ID
		}
		for _, k := range src.ItemKinds {
			assert.Empty(t, itemKinds[k], "item kind %s claimed by %s and %s", k, itemKinds[k], src.ID)
			itemKinds[k] = src.ID
		}
		if len(src.ItemKinds) > 0 {
			assert.NotEmpty(t, src.RunCaption, "%s says what its items add", src.ID)
			assert.NotEmpty(t, src.ChartCaption, "%s says what its chart counts", src.ID)
			assert.NotEmpty(t, src.WorkListCaption, "%s says what a work list row is", src.ID)
		}
	}
	assert.NotContains(t, runKinds, KindCronJob, "a scheduled run is told by its items")
	// The item kinds anime-scraper-go reports (scrape_progress's kindOrder).
	for _, k := range []string{"season", "listing", "anime", "manga", "cast", "manga_cast", "episodes", "character", "person", "anilist", "mangadex", "mangaupdates"} {
		assert.NotEmpty(t, itemKinds[k], "item kind %s has a source", k)
	}
	assert.Equal(t, "anilist", itemKinds["anilist"])
	assert.Equal(t, "mal", itemKinds["cast"])
	assert.NotContains(t, Sources().Sources[1].RunCaption, "cast list", "AniList's caption is its own")
	assert.NotContains(t, Sources().Sources[1].ChartCaption, "queue more pages", "AniList's chart caption is its own")
	assert.Contains(t, malSource.WorkListCaption, "under the page that queued it")
}

// TestRegistryShareOptionLabels: the form shows one control per option id,
// so sources that share an id must agree on what it is.
func TestRegistryShareOptionLabels(t *testing.T) {
	seen := map[string]Option{}
	for _, src := range registry {
		for _, o := range src.Options {
			if first, ok := seen[o.ID]; ok {
				assert.Equal(t, first.Label, o.Label, "option %s label (%s)", o.ID, src.ID)
				assert.Equal(t, first.Type, o.Type, "option %s type (%s)", o.ID, src.ID)
			} else {
				seen[o.ID] = o
			}
		}
	}
}

// TestEverySupportedScopeBuilds: whatever the registry offers, it can plan.
func TestEverySupportedScopeBuilds(t *testing.T) {
	c := testCatalogue()
	c.TVDBCronJob = "tvdb-sync"
	for _, src := range registry {
		for _, ms := range src.Media {
			for _, ss := range ms.Scopes {
				req := ScrapeRequest{Media: ms.Media, Scope: scopeFor(ss.Scope, ms.Media, src.ID), Sources: []SourceSelection{{ID: src.ID}}}
				plans, err := c.PlanRequest(req)
				if !ss.Supported {
					require.Error(t, err, "%s %s %s", src.ID, ms.Media, ss.Scope)
					assert.True(t, errors.Is(err, ErrInvalidTrigger))
					assert.Contains(t, err.Error(), ss.Reason, "the reason the registry gives")
					continue
				}
				require.NoError(t, err, "%s %s %s", src.ID, ms.Media, ss.Scope)
				require.Len(t, plans, 1)
				assert.Equal(t, src.ID, plans[0].Source)
				assert.Equal(t, ss.Note, plans[0].Note)
				assert.NotEmpty(t, plans[0].BaseCronJob)
				assert.True(t, strings.HasSuffix(plans[0].Summary, " · "+src.Label) || strings.Contains(plans[0].Summary, " · "+src.Label+" ("), plans[0].Summary)
			}
			if !ms.Supported {
				_, err := c.PlanRequest(ScrapeRequest{Media: ms.Media, Scope: ScopeRequest{Type: TitlesCatalog}, Sources: []SourceSelection{{ID: src.ID}}})
				require.Error(t, err)
				assert.Contains(t, err.Error(), ms.Reason)
			}
		}
	}
}

// TestRequestCommands is the scope x source -> command table.
func TestRequestCommands(t *testing.T) {
	c := testCatalogue()
	c.TVDBCronJob = "tvdb-sync"
	tests := []struct {
		source  string
		media   Media
		scope   TitleScope
		options map[string]json.RawMessage
		args    []string
		steps   [][]string
		extra   []string
		summary string
	}{
		{source: "mal", media: MediaAnime, scope: TitlesSeason,
			args:    []string{"seasonal", "--season", "WINTER_2027", "--headless", "--limit", "1"},
			summary: "Anime · Winter 2027 · MyAnimeList"},
		{source: "mal", media: MediaAnime, scope: TitlesYear, options: opts("data", []string{"main"}, "concurrency", 3),
			args:    []string{"year", "2026", "--headless", "--limit", "3", "--data", "main"},
			summary: "Anime · 2026 · MyAnimeList (main; 3 at once)"},
		{source: "mal", media: MediaAnime, scope: TitlesUpdated, options: opts("data", []string{"main", "characters"}),
			args:    []string{"scrape", "--site", "myanimelist", "--headless", "--limit", "1", "--new", "--days", "7", "--data", "main,characters"},
			summary: "Anime · Added in the last 7 days · MyAnimeList (main, characters)"},
		{source: "mal", media: MediaAnime, scope: TitlesIDs,
			args:    []string{"scrape", "--site", "myanimelist", "--headless", "--limit", "1", "https://myanimelist.net/anime/5114"},
			summary: "Anime · 1 title · MyAnimeList"},
		{source: "mal", media: MediaAnime, scope: TitlesCatalog, options: opts("data", []string{"main", "characters", "episodes"}),
			args:    []string{"scrape", "--site", "myanimelist", "--headless", "--limit", "1"},
			summary: "Anime · Titles we have · MyAnimeList"},
		{source: "mal", media: MediaAnime, scope: TitlesAll,
			steps: [][]string{
				{"collect", "--site", "myanimelist", "--headless", "--limit", "1"},
				{"scrape", "--site", "myanimelist", "--headless", "--limit", "1"},
			},
			summary: "Anime · Everything · MyAnimeList"},
		{source: "mal", media: MediaManga, scope: TitlesIDs,
			args:    []string{"scrape", "manga", "--headless", "--limit", "1", "https://myanimelist.net/manga/5114"},
			summary: "Manga · 1 title · MyAnimeList"},
		{source: "mal", media: MediaManga, scope: TitlesCatalog, options: opts("data", []string{"main"}),
			args:    []string{"scrape", "manga", "--headless", "--limit", "1", "--data", "main"},
			summary: "Manga · Titles we have · MyAnimeList (main)"},
		{source: "mal", media: MediaManga, scope: TitlesAll,
			steps: [][]string{
				{"collect", "manga", "--headless", "--limit", "1"},
				{"scrape", "manga", "--headless", "--limit", "1"},
			},
			summary: "Manga · Everything · MyAnimeList"},

		{source: "anilist", media: MediaAnime, scope: TitlesSeason,
			args:    []string{"sync", "anilist", "--kind", "anime", "--season", "WINTER_2027"},
			summary: "Anime · Winter 2027 · AniList"},
		{source: "anilist", media: MediaManga, scope: TitlesYear, options: opts("dryRun", true),
			args:    []string{"sync", "anilist", "--kind", "manga", "--year", "2026", "--dry-run"},
			summary: "Manga · 2026 · AniList (dry run)"},
		{source: "anilist", media: MediaAnime, scope: TitlesIDs,
			args:    []string{"sync", "anilist", "--kind", "anime", "--ids", "21"},
			summary: "Anime · 1 title · AniList"},
		{source: "anilist", media: MediaManga, scope: TitlesUpdated, options: opts("limit", 500),
			args:    []string{"sync", "anilist", "--kind", "manga", "--updated-since", "7d", "--limit", "500"},
			summary: "Manga · Updated in the last 7 days · AniList (at most 500)"},
		{source: "anilist", media: MediaAnime, scope: TitlesCatalog,
			args:    []string{"sync", "anilist", "--kind", "anime", "--from-catalog"},
			summary: "Anime · Titles we have · AniList"},
		{source: "anilist", media: MediaManga, scope: TitlesCatalog, options: opts("includeMatched", true),
			args:    []string{"sync", "anilist", "--kind", "manga", "--from-catalog", "--include-matched"},
			summary: "Manga · Titles we have · AniList (matched ones too)"},
		{source: "anilist", media: MediaAnime, scope: TitlesAll,
			args:    []string{"sync", "anilist", "--kind", "anime", "--all"},
			summary: "Anime · Everything · AniList"},

		{source: "tvdb", media: MediaAnime, scope: TitlesCatalog,
			extra:   []string{},
			summary: "Anime · Titles we have · TheTVDB"},
		{source: "tvdb", media: MediaAnime, scope: TitlesCatalog, options: opts("deriveAll", true),
			extra:   []string{"--derive-all"},
			summary: "Anime · Titles we have · TheTVDB (re-derive linked)"},

		{source: "mangadex", media: MediaManga, scope: TitlesIDs,
			args:    []string{"sync", "mangadex", "--ids", "a1c7c817-4e59-43b7-9365-09675a149a6f"},
			summary: "Manga · 1 title · MangaDex"},
		{source: "mangadex", media: MediaManga, scope: TitlesUpdated, options: opts("maxRead", 2000, "dryRun", true),
			args:    []string{"sync", "mangadex", "--updated-since", "7d", "--max-read", "2000", "--dry-run"},
			summary: "Manga · Updated in the last 7 days · MangaDex (read at most 2000; dry run)"},
		{source: "mangadex", media: MediaManga, scope: TitlesCatalog, options: opts("limit", 10),
			args:    []string{"sync", "mangadex", "--updated-since", "2018-01-01", "--limit", "10"},
			summary: "Manga · Titles we have · MangaDex (at most 10)"},

		{source: "mangaupdates", media: MediaManga, scope: TitlesIDs,
			args:    []string{"sync", "mangaupdates", "--ids", "pb8uwds"},
			summary: "Manga · 1 title · MangaUpdates"},
		{source: "mangaupdates", media: MediaManga, scope: TitlesCatalog, options: opts("limit", 500),
			args:    []string{"sync", "mangaupdates", "--limit", "500"},
			summary: "Manga · Titles we have · MangaUpdates (at most 500)"},
	}
	for _, tt := range tests {
		t.Run(tt.source+"/"+string(tt.media)+"/"+string(tt.scope), func(t *testing.T) {
			plans, err := c.PlanRequest(ScrapeRequest{
				Media: tt.media, Scope: scopeFor(tt.scope, tt.media, tt.source),
				Sources: []SourceSelection{{ID: tt.source, Options: tt.options}},
			})
			require.NoError(t, err)
			require.Len(t, plans, 1)
			p := plans[0]
			assert.Equal(t, tt.args, p.Args)
			assert.Equal(t, tt.steps, p.Steps)
			assert.Equal(t, tt.extra, p.ExtraArgs)
			assert.Equal(t, tt.summary, p.Summary)
			switch tt.source {
			case "mal":
				assert.True(t, p.Scraper, "MAL keeps its one-at-a-time rule")
				assert.True(t, p.ScraperCLI)
				assert.Equal(t, "anime-scraper", p.BaseCronJob)
			case "tvdb":
				assert.False(t, p.Scraper)
				assert.Equal(t, KindTVDB, p.Kind)
				assert.Equal(t, "tvdb-sync", p.BaseCronJob)
			default:
				assert.False(t, p.Scraper, "API syncs do not wait for MAL")
				assert.True(t, p.GoOnly)
				assert.Equal(t, "anime-scraper", p.BaseCronJob)
			}
		})
	}
}

func TestRequestManySourcesOnePlanEach(t *testing.T) {
	plans, err := testCatalogue().PlanRequest(ScrapeRequest{
		Media: MediaManga,
		Scope: ScopeRequest{Type: TitlesIDs, Titles: []string{
			"https://myanimelist.net/manga/2",
			"https://anilist.co/manga/30002",
			"a1c7c817-4e59-43b7-9365-09675a149a6f",
			"https://mangadex.org/title/a1c7c817-4e59-43b7-9365-09675a149a6f",
			"https://myanimelist.net/manga/13",
		}},
		Sources: []SourceSelection{{ID: "mal"}, {ID: "anilist", Options: opts("dryRun", true)}, {ID: "mangadex"}},
	})
	require.NoError(t, err)
	require.Len(t, plans, 3)
	assert.Equal(t, []string{"scrape", "manga", "--headless", "--limit", "1",
		"https://myanimelist.net/manga/2", "https://myanimelist.net/manga/13"}, plans[0].Args)
	assert.Equal(t, []string{"sync", "anilist", "--kind", "manga", "--ids", "30002", "--dry-run"}, plans[1].Args)
	assert.Equal(t, []string{"sync", "mangadex", "--ids", "a1c7c817-4e59-43b7-9365-09675a149a6f"}, plans[2].Args, "the same manga twice is one id")
	assert.Equal(t, "Manga · 2 titles · MyAnimeList", plans[0].Summary)
}

func TestRequestRejects(t *testing.T) {
	season := ScopeRequest{Type: TitlesSeason, Season: "WINTER", Year: 2027}
	src := func(ids ...string) []SourceSelection {
		out := make([]SourceSelection, len(ids))
		for i, id := range ids {
			out[i] = SourceSelection{ID: id}
		}
		return out
	}
	tests := []struct {
		name string
		req  ScrapeRequest
		want string
	}{
		{"no media", ScrapeRequest{Scope: season, Sources: src("anilist")}, "media must be"},
		{"bad scope", ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: "decade"}, Sources: src("anilist")}, "scope.type"},
		{"no sources", ScrapeRequest{Media: MediaAnime, Scope: season}, "at least one source"},
		{"unknown source", ScrapeRequest{Media: MediaAnime, Scope: season, Sources: src("kitsu")}, `unknown source "kitsu"`},
		{"source twice", ScrapeRequest{Media: MediaAnime, Scope: season, Sources: src("anilist", "anilist")}, "twice"},
		{"season of manga", ScrapeRequest{Media: MediaManga, Scope: season, Sources: src("anilist")}, "AniList: Seasons are anime only"},
		{"manga source for anime", ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesCatalog}, Sources: src("mangadex")}, "MangaDex has no anime"},
		{"one of several cannot", ScrapeRequest{Media: MediaManga, Scope: ScopeRequest{Type: TitlesUpdated, Since: "7d"}, Sources: src("anilist", "mal")}, "MyAnimeList: MyAnimeList has no change feed"},
		{"bad season", ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesSeason, Season: "AUTUMN", Year: 2027}, Sources: src("anilist")}, "season must be"},
		{"year out of range", ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesYear, Year: 1800}, Sources: src("anilist")}, "year must be"},
		{"bad window", ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesUpdated, Since: "2w"}, Sources: src("anilist")}, "since must be"},
		{"no titles", ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesIDs, Titles: []string{" "}}, Sources: src("anilist")}, "at least one title"},
		{"ambiguous bare id", ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesIDs, Titles: []string{"5114"}}, Sources: src("mal", "anilist")}, "could be a MyAnimeList or AniList id"},
		{"a source gets none", ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesIDs, Titles: []string{"https://anilist.co/anime/21"}}, Sources: src("mal", "anilist")}, "none of the titles is a MyAnimeList anime"},
		{"title of no source", ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesIDs, Titles: []string{"https://kitsu.io/anime/1"}}, Sources: src("anilist")}, "is not a AniList URL or id"},
		{"wrong media URL", ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesIDs, Titles: []string{"https://anilist.co/manga/21"}}, Sources: src("anilist")}, "is not a AniList URL or id"},
		{"option smuggled as id", ScrapeRequest{Media: MediaManga, Scope: ScopeRequest{Type: TitlesIDs, Titles: []string{"--endpoint=http://x"}}, Sources: src("mangaupdates")}, "is not a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := testCatalogue().PlanRequest(tt.req)
			require.Error(t, err)
			assert.True(t, errors.Is(err, ErrInvalidTrigger), "got %v", err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}

func TestRequestRejectsBadOptions(t *testing.T) {
	season := ScopeRequest{Type: TitlesSeason, Season: "WINTER", Year: 2027}
	tests := []struct {
		name    string
		source  string
		options map[string]json.RawMessage
		want    string
	}{
		{"unknown option", "anilist", opts("perMinute", 60), `AniList has no option "perMinute"`},
		{"option of another source", "anilist", opts("data", []string{"main"}), `has no option "data"`},
		{"not for this scope", "anilist", opts("includeMatched", true), "does not apply here"},
		{"bool as string", "anilist", opts("dryRun", "yes"), "must be true or false"},
		{"int too big", "anilist", opts("limit", maxSyncLimit+1), "must be between 0 and"},
		{"negative int", "anilist", opts("limit", -1), "must be between"},
		{"fraction", "anilist", opts("limit", 1.5), "whole number"},
		{"concurrency too high", "mal", opts("concurrency", 9), "must be between 1 and 5"},
		{"unknown data part", "mal", opts("data", []string{"pictures"}), "must be any of main, characters, episodes"},
		{"data without main", "mal", opts("data", []string{"characters"}), "Data to fetch: must include main page"},
		{"empty data", "mal", opts("data", []string{}), "must include main page"},
		{"null list", "mal", opts("data", nil), "Data to fetch: must not be null"},
		{"null int", "anilist", opts("limit", nil), "must not be null"},
		{"null bool", "anilist", opts("dryRun", nil), "must not be null"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := testCatalogue().PlanRequest(ScrapeRequest{Media: MediaAnime, Scope: season,
				Sources: []SourceSelection{{ID: tt.source, Options: tt.options}}})
			require.Error(t, err)
			assert.True(t, errors.Is(err, ErrInvalidTrigger))
			assert.Contains(t, err.Error(), tt.want)
		})
	}

	_, err := testCatalogue().PlanRequest(ScrapeRequest{Media: MediaManga, Scope: ScopeRequest{Type: TitlesCatalog},
		Sources: []SourceSelection{{ID: "mal", Options: opts("data", []string{"episodes"})}}})
	require.Error(t, err, "manga have no episodes")
	assert.Contains(t, err.Error(), "must be any of main, characters")
}

func TestMALUpdatedRoundsHoursUpToDays(t *testing.T) {
	plans, err := testCatalogue().PlanRequest(ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesUpdated, Since: "30h"},
		Sources: []SourceSelection{{ID: "mal", Options: opts("data", []string{"main"})}}})
	require.NoError(t, err)
	assert.Contains(t, strings.Join(plans[0].Args, " "), "--new --days 2")
}

func TestMALUpdatedWindows(t *testing.T) {
	tests := []struct {
		since, args, summary string
	}{
		{"1d", "--new --days 1", "Anime · Added in the last day · MyAnimeList"},
		{"90d", "--new --days 90", "Anime · Added in the last 90 days · MyAnimeList"},
		{"365d", "--new --days 365", "Anime · Added in the last 365 days · MyAnimeList"},
		{"all", "--new", "Anime · All new links · MyAnimeList"},
		{"ALL", "--new", "Anime · All new links · MyAnimeList"},
	}
	for _, tt := range tests {
		plans, err := testCatalogue().PlanRequest(ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesUpdated, Since: tt.since},
			Sources: []SourceSelection{{ID: "mal"}}})
		require.NoError(t, err, tt.since)
		assert.True(t, strings.HasSuffix(strings.Join(plans[0].Args, " "), tt.args), "%s: %v", tt.since, plans[0].Args)
		assert.Equal(t, tt.summary, plans[0].Summary)
	}

	_, err := testCatalogue().PlanRequest(ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesUpdated, Since: "all"},
		Sources: []SourceSelection{{ID: "mal"}, {ID: "anilist"}}})
	require.ErrorIs(t, err, ErrInvalidTrigger)
	assert.Contains(t, err.Error(), "AniList needs a window of days, not all new")
	_, err = testCatalogue().PlanRequest(ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesUpdated, Since: "366d"},
		Sources: []SourceSelection{{ID: "mal"}}})
	require.ErrorIs(t, err, ErrInvalidTrigger)
}

func TestMALDataDefaultsToAllForTheMedia(t *testing.T) {
	for _, media := range []Media{MediaAnime, MediaManga} {
		plans, err := testCatalogue().PlanRequest(ScrapeRequest{Media: media, Scope: ScopeRequest{Type: TitlesCatalog},
			Sources: []SourceSelection{{ID: "mal"}}})
		require.NoError(t, err)
		assert.NotContains(t, plans[0].Args, "--data", "%s: the full set is the scraper's default", media)
		assert.NotContains(t, plans[0].Summary, "(")
	}
	plans, err := testCatalogue().PlanRequest(ScrapeRequest{Media: MediaManga, Scope: ScopeRequest{Type: TitlesCatalog},
		Sources: []SourceSelection{{ID: "mal", Options: opts("data", []string{"characters", "main"})}}})
	require.NoError(t, err)
	assert.NotContains(t, plans[0].Args, "--data", "all of manga's, in any order")
}

func TestMangaUpdatesNotesMangaDexAlongside(t *testing.T) {
	plans, err := testCatalogue().PlanRequest(ScrapeRequest{Media: MediaManga, Scope: ScopeRequest{Type: TitlesCatalog},
		Sources: []SourceSelection{{ID: "mangaupdates"}, {ID: "mangadex"}}})
	require.NoError(t, err)
	assert.Contains(t, plans[0].Note, "Runs alongside MangaDex: ties MangaDex makes in this run are refreshed next time.")
	assert.NotContains(t, plans[1].Note, "alongside")
	plans, err = testCatalogue().PlanRequest(ScrapeRequest{Media: MediaManga, Scope: ScopeRequest{Type: TitlesCatalog},
		Sources: []SourceSelection{{ID: "mangaupdates"}}})
	require.NoError(t, err)
	assert.NotContains(t, plans[0].Note, "alongside")
}

func TestSourcesCatalog(t *testing.T) {
	cat := Sources()
	assert.Equal(t, minYear, cat.Years.Min)
	assert.Equal(t, time.Now().UTC().Year()+maxYearsAhead, cat.Years.Max)
	assert.Equal(t, []Media{MediaAnime, MediaManga}, []Media{cat.Media[0].ID, cat.Media[1].ID})
	var scopes []TitleScope
	for _, s := range cat.Scopes {
		scopes = append(scopes, s.ID)
	}
	assert.Equal(t, []TitleScope{TitlesSeason, TitlesYear, TitlesIDs, TitlesUpdated, TitlesCatalog, TitlesAll}, scopes)
	b, err := json.Marshal(cat)
	require.NoError(t, err)
	assert.NotContains(t, string(b), `"title"`, "funcs are not served")
	assert.True(t, slices.ContainsFunc(cat.Sources, func(s Source) bool { return s.ID == "mal" && s.Exclusive }))
	assert.Equal(t, SinceRange{MinDays: 1, MaxDays: 365, Presets: []int{1, 7, 30, 90}}, cat.Since)
	assert.True(t, malSource.scopeSupport(MediaAnime, TitlesUpdated).AllNew)
	assert.False(t, aniListSource.scopeSupport(MediaAnime, TitlesUpdated).AllNew)
}

func TestOptionErrorsAreDeterministic(t *testing.T) {
	req := ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesCatalog}, Sources: []SourceSelection{{ID: "anilist",
		Options: opts("zeta", 1, "alpha", 1, "dryRun", "no", "limit", -1)}}}
	for range 50 {
		_, err := testCatalogue().PlanRequest(req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "At most", "registry order: limit comes before dryRun")
	}
	req.Sources[0].Options = opts("zeta", 1, "alpha", 1, "limit", 5)
	for range 50 {
		_, err := testCatalogue().PlanRequest(req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `AniList has no option "alpha"`, "then unknown keys, sorted")
	}
}
