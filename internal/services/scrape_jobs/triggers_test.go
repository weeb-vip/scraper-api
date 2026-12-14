package scrape_jobs

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testCatalogue() Catalogue {
	return Catalogue{
		ScraperCronJob:     "anime-scraper",
		TVDBCronJob:        "tvdb-sync",
		AniListCronJob:     "anime-scraper-anilist-sync",
		RunnableCronJobs:   []string{"anime-scraper", "anime-scraper-yearly", "tvdb-sync", "anime-scraper-anilist-sync"},
		ScraperCronJobs:    []string{"anime-scraper", "anime-scraper-yearly"},
		ProgressConfigMaps: []string{"anime-scraper-configmap", "anime-scraper-yearly-configmap", "anime-scraper-anilist-sync-configmap"},
		Now:                func() time.Time { return time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC) },
	}
}

func TestPlanBuildsScraperCommands(t *testing.T) {
	tests := []struct {
		name    string
		req     TriggerRequest
		args    []string
		summary string
	}{
		{
			name:    "seasonal, lowercase season accepted",
			req:     TriggerRequest{Kind: KindSeasonal, Season: "winter", Year: 2027},
			args:    []string{"seasonal", "--season", "WINTER_2027", "--headless", "--limit", "1"},
			summary: "Season WINTER_2027",
		},
		{
			name:    "seasonal with data and concurrency",
			req:     TriggerRequest{Kind: KindSeasonal, Season: "FALL", Year: 2026, Data: []string{"main", "Episodes", "main"}, Concurrency: 3},
			args:    []string{"seasonal", "--season", "FALL_2026", "--headless", "--limit", "3", "--data", "main,episodes"},
			summary: "Season FALL_2026 (main, episodes)",
		},
		{
			name:    "year",
			req:     TriggerRequest{Kind: KindYear, Year: 2025},
			args:    []string{"year", "2025", "--headless", "--limit", "1"},
			summary: "Year 2025",
		},
		{
			name:    "all anime, titles only",
			req:     TriggerRequest{Kind: KindAnime, Scope: ScopeAll, Data: []string{"main"}},
			args:    []string{"scrape", "--site", "myanimelist", "--headless", "--limit", "1", "--data", "main"},
			summary: "All anime (main)",
		},
		{
			name:    "new anime",
			req:     TriggerRequest{Kind: KindAnime, Scope: ScopeNew},
			args:    []string{"scrape", "--site", "myanimelist", "--headless", "--limit", "1", "--new"},
			summary: "New anime",
		},
		{
			name:    "anime added recently",
			req:     TriggerRequest{Kind: KindAnime, Scope: ScopeNew, Days: 7},
			args:    []string{"scrape", "--site", "myanimelist", "--headless", "--limit", "1", "--new", "--days", "7"},
			summary: "Anime added in the last 7 days",
		},
		{
			name: "chosen anime: URLs and IDs normalised, options before URLs",
			req: TriggerRequest{Kind: KindAnime, Scope: ScopeTitles, Data: []string{"characters"}, Titles: []string{
				"https://myanimelist.net/anime/1/Cowboy_Bebop", " 5114 ", "", "https://www.myanimelist.net/anime/1",
			}},
			args: []string{"scrape", "--site", "myanimelist", "--headless", "--limit", "1", "--data", "characters",
				"https://myanimelist.net/anime/1", "https://myanimelist.net/anime/5114"},
			summary: "2 anime titles (characters)",
		},
		{
			name:    "all manga",
			req:     TriggerRequest{Kind: KindManga, Scope: ScopeAll},
			args:    []string{"scrape", "manga", "--headless", "--limit", "1"},
			summary: "All manga",
		},
		{
			name:    "one manga",
			req:     TriggerRequest{Kind: KindManga, Scope: ScopeTitles, Titles: []string{"https://myanimelist.net/manga/2/Berserk"}},
			args:    []string{"scrape", "manga", "--headless", "--limit", "1", "https://myanimelist.net/manga/2"},
			summary: "1 manga title",
		},
		{
			name:    "all manga, metadata only",
			req:     TriggerRequest{Kind: KindManga, Scope: ScopeAll, Data: []string{"main"}},
			args:    []string{"scrape", "manga", "--headless", "--limit", "1", "--data", "main"},
			summary: "All manga (main)",
		},
		{
			name: "chosen manga with characters: options before URLs",
			req: TriggerRequest{Kind: KindManga, Scope: ScopeTitles, Data: []string{"Main", "characters", "main"}, Concurrency: 2,
				Titles: []string{"2", "https://myanimelist.net/manga/13/One_Piece"}},
			args: []string{"scrape", "manga", "--headless", "--limit", "2", "--data", "main,characters",
				"https://myanimelist.net/manga/2", "https://myanimelist.net/manga/13"},
			summary: "2 manga titles (main, characters)",
		},
		{
			name:    "collect anime links",
			req:     TriggerRequest{Kind: KindCollect, Target: "anime"},
			args:    []string{"collect", "--site", "myanimelist", "--headless", "--limit", "1"},
			summary: "Collect anime links",
		},
		{
			name:    "collect manga links",
			req:     TriggerRequest{Kind: KindCollect, Target: "manga", Pages: 20},
			args:    []string{"collect", "manga", "--headless", "--limit", "1", "--pages", "20"},
			summary: "Collect manga links (20 pages)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan, err := testCatalogue().Plan(tt.req)
			require.NoError(t, err)
			assert.Equal(t, "anime-scraper", plan.BaseCronJob)
			assert.Nil(t, plan.Command, "the command comes from the CronJob's image")
			assert.True(t, plan.ScraperCLI)
			assert.Equal(t, tt.args, plan.Args)
			assert.Equal(t, tt.summary, plan.Summary)
			assert.True(t, plan.Scraper)
		})
	}
}

func TestPlanCronJob(t *testing.T) {
	plan, err := testCatalogue().Plan(TriggerRequest{Kind: KindCronJob, CronJob: "tvdb-sync"})
	require.NoError(t, err)
	assert.Equal(t, "tvdb-sync", plan.BaseCronJob)
	assert.Nil(t, plan.Command, "keeps the CronJob's own command")
	assert.Nil(t, plan.Args)
	assert.False(t, plan.Scraper, "tvdb-sync does not crawl MAL")

	plan, err = testCatalogue().Plan(TriggerRequest{Kind: KindCronJob, CronJob: "anime-scraper-yearly"})
	require.NoError(t, err)
	assert.True(t, plan.Scraper)
}

func TestPlanRejectsBadInput(t *testing.T) {
	tests := []struct {
		name string
		req  TriggerRequest
	}{
		{"unknown kind", TriggerRequest{Kind: "rm -rf"}},
		{"bad season", TriggerRequest{Kind: KindSeasonal, Season: "AUTUMN", Year: 2027}},
		{"year too far ahead", TriggerRequest{Kind: KindSeasonal, Season: "WINTER", Year: 2029}},
		{"year too early", TriggerRequest{Kind: KindYear, Year: 1900}},
		{"missing scope", TriggerRequest{Kind: KindAnime}},
		{"bad data", TriggerRequest{Kind: KindAnime, Scope: ScopeAll, Data: []string{"images"}}},
		{"days out of range", TriggerRequest{Kind: KindAnime, Scope: ScopeNew, Days: 1000}},
		{"concurrency too high", TriggerRequest{Kind: KindAnime, Scope: ScopeAll, Concurrency: 50}},
		{"no titles", TriggerRequest{Kind: KindAnime, Scope: ScopeTitles, Titles: []string{" "}}},
		{"not MAL", TriggerRequest{Kind: KindAnime, Scope: ScopeTitles, Titles: []string{"https://anilist.co/anime/1"}}},
		{"manga URL for anime", TriggerRequest{Kind: KindAnime, Scope: ScopeTitles, Titles: []string{"https://myanimelist.net/manga/2"}}},
		{"option smuggled as title", TriggerRequest{Kind: KindManga, Scope: ScopeTitles, Titles: []string{"--file=/etc/passwd"}}},
		{"manga has no new scope", TriggerRequest{Kind: KindManga, Scope: ScopeNew}},
		{"manga has no episodes", TriggerRequest{Kind: KindManga, Scope: ScopeAll, Data: []string{"main", "episodes"}}},
		{"bad manga data", TriggerRequest{Kind: KindManga, Scope: ScopeAll, Data: []string{"images"}}},
		{"bad collect target", TriggerRequest{Kind: KindCollect, Target: "users"}},
		{"cronjob not allowed", TriggerRequest{Kind: KindCronJob, CronJob: "debezium"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := testCatalogue().Plan(tt.req)
			assert.True(t, errors.Is(err, ErrInvalidTrigger), "got %v", err)
		})
	}
}

func TestPlanCapsTitles(t *testing.T) {
	titles := make([]string, maxTitles+1)
	for i := range titles {
		titles[i] = strconv.Itoa(i + 1)
	}
	_, err := testCatalogue().Plan(TriggerRequest{Kind: KindAnime, Scope: ScopeTitles, Titles: titles})
	assert.ErrorIs(t, err, ErrInvalidTrigger)
}

func TestPlanItems(t *testing.T) {
	c := Catalogue{ScraperCronJob: "anime-scraper"}
	person := `{"kind":"person","url":"https://myanimelist.net/people/118/Romi_Park","givenName":"Romi","familyName":"Park","type":"voice_actor"}`
	plan, err := c.Plan(TriggerRequest{
		Kind:        KindItems,
		Items:       []string{person, "https://myanimelist.net/character/11/Edward_Elric", "https://myanimelist.net/anime/1"},
		Data:        []string{"main"},
		Concurrency: 2,
		RetryOf:     "scrape-seasonal-20270104-140200-ab12",
	})
	require.NoError(t, err)
	assert.Equal(t, KindItems, plan.Kind)
	assert.True(t, plan.Scraper)
	assert.Equal(t, []string{"items", "--headless", "--limit", "2", "--data", "main", person,
		"https://myanimelist.net/character/11/Edward_Elric", "https://myanimelist.net/anime/1"}, plan.Args)
	assert.Equal(t, "Retry of scrape-seasonal-20270104-140200-ab12: 1 anime, 1 character, 1 voice actor", plan.Summary)
}

func TestPlanItemsRejectsBadInput(t *testing.T) {
	c := Catalogue{ScraperCronJob: "anime-scraper"}
	many := make([]string, maxTitles+1)
	for i := range many {
		many[i] = "https://myanimelist.net/anime/1"
	}
	for name, req := range map[string]TriggerRequest{
		"none":        {Kind: KindItems},
		"too many":    {Kind: KindItems, Items: many},
		"not MAL":     {Kind: KindItems, Items: []string{"https://example.com/anime/1"}},
		"bad JSON":    {Kind: KindItems, Items: []string{"{nope"}},
		"season page": {Kind: KindItems, Items: []string{"https://myanimelist.net/anime/season/2027/winter"}},
		"bad kind":    {Kind: KindItems, Items: []string{`{"kind":"season","url":"https://myanimelist.net/anime/1"}`}},
		"bad retryOf": {Kind: KindItems, Items: []string{"https://myanimelist.net/anime/1"}, RetryOf: "Not A Run; rm -rf"},
	} {
		_, err := c.Plan(req)
		assert.ErrorIs(t, err, ErrInvalidTrigger, name)
	}
}

func TestScraperCommandFollowsTheImage(t *testing.T) {
	args := []string{"seasonal", "--season", "WINTER_2027"}
	for _, image := range []string{
		"harbor.floret.dev/weeb-vip/anime-scraper-go:1.0.0",
		"harbor.floret.dev/weeb-vip/anime-scraper-go",
		"localhost:5000/anime-scraper-go:latest",
		"harbor.floret.dev/weeb-vip/anime-scraper-go@sha256:abc",
	} {
		cmd, full := scraperCommand(image, args)
		assert.Equal(t, []string{"/sbin/tini", "--", "anime-scraper"}, cmd, image)
		assert.Equal(t, args, full, image)
	}
	for _, image := range []string{
		"harbor.floret.dev/weeb-vip/anime_scraper:1.26.1",
		"localhost:5000/anime_scraper",
		"harbor.floret.dev/weeb-vip/not-anime-scraper-go:1.0.0",
	} {
		cmd, full := scraperCommand(image, args)
		assert.Equal(t, []string{"node"}, cmd, image)
		assert.Equal(t, append([]string{"/usr/src/app/main.js"}, args...), full, image)
	}
	assert.Len(t, args, 3, "the caller's slice is not modified")
}

func TestNodeScraperGetsNoMangaData(t *testing.T) {
	args := []string{"scrape", "manga", "--headless", "--limit", "1", "--data", "main", "https://myanimelist.net/manga/2"}

	// The Go scraper honours it.
	_, full := scraperCommand("harbor.floret.dev/weeb-vip/anime-scraper-go:1.0.0", args)
	assert.Equal(t, args, full)

	// The Node scraper's `scrape manga` has no --data: dropped, not refused.
	_, full = scraperCommand("harbor.floret.dev/weeb-vip/anime_scraper:1.26.1", args)
	assert.Equal(t, []string{"/usr/src/app/main.js", "scrape", "manga", "--headless", "--limit", "1", "https://myanimelist.net/manga/2"}, full)
	assert.Len(t, args, 8, "the caller's slice is not modified")

	// Anime commands keep theirs on Node, which supports it.
	anime := []string{"scrape", "--site", "myanimelist", "--headless", "--limit", "1", "--data", "main"}
	_, full = scraperCommand("harbor.floret.dev/weeb-vip/anime_scraper:1.26.1", anime)
	assert.Equal(t, append([]string{"/usr/src/app/main.js"}, anime...), full)
}

func TestPlanAniList(t *testing.T) {
	tests := []struct {
		name    string
		req     TriggerRequest
		args    []string
		summary string
	}{
		{
			name:    "a season's anime, target defaults to anime",
			req:     TriggerRequest{Kind: KindAniList, Mode: AniListSeason, Season: "winter", Year: 2027},
			args:    []string{"sync", "anilist", "--kind", "anime", "--season", "WINTER_2027"},
			summary: "AniList · Winter 2027 anime",
		},
		{
			name:    "a season, dry run, capped",
			req:     TriggerRequest{Kind: KindAniList, Mode: AniListSeason, Target: "anime", Season: "FALL", Year: 2026, DryRun: true, Limit: 20},
			args:    []string{"sync", "anilist", "--kind", "anime", "--season", "FALL_2026", "--limit", "20", "--dry-run"},
			summary: "AniList · Fall 2026 anime · at most 20 (dry run)",
		},
		{
			name: "chosen manga: ids and URLs, de-duplicated",
			req: TriggerRequest{Kind: KindAniList, Mode: AniListIDs, Target: "manga", Titles: []string{
				"30002", " https://anilist.co/manga/30013/One-Piece/ ", "", "30002", "https://anilist.co/manga/30013",
			}},
			args:    []string{"sync", "anilist", "--kind", "manga", "--ids", "30002,30013"},
			summary: "AniList · 2 manga titles",
		},
		{
			name:    "one anime",
			req:     TriggerRequest{Kind: KindAniList, Mode: AniListIDs, Titles: []string{"5114"}},
			args:    []string{"sync", "anilist", "--kind", "anime", "--ids", "5114"},
			summary: "AniList · 1 anime title",
		},
		{
			name:    "updated recently, manga",
			req:     TriggerRequest{Kind: KindAniList, Mode: AniListUpdated, Target: "manga", UpdatedSince: "7D"},
			args:    []string{"sync", "anilist", "--kind", "manga", "--updated-since", "7d"},
			summary: "AniList · updated in the last 7 days · manga",
		},
		{
			name:    "updated in hours",
			req:     TriggerRequest{Kind: KindAniList, Mode: AniListUpdated, UpdatedSince: "1h", DryRun: true},
			args:    []string{"sync", "anilist", "--kind", "anime", "--updated-since", "1h", "--dry-run"},
			summary: "AniList · updated in the last 1 hour · anime (dry run)",
		},
		{
			name:    "whole catalogue, manga",
			req:     TriggerRequest{Kind: KindAniList, Mode: AniListAll, Target: "manga", Limit: 10},
			args:    []string{"sync", "anilist", "--kind", "manga", "--all", "--limit", "10"},
			summary: "AniList · all manga · at most 10",
		},
		{
			name:    "our titles not yet matched",
			req:     TriggerRequest{Kind: KindAniList, Mode: AniListFromCatalog},
			args:    []string{"sync", "anilist", "--kind", "anime", "--from-catalog"},
			summary: "AniList · our anime, not yet matched",
		},
		{
			name:    "all our titles",
			req:     TriggerRequest{Kind: KindAniList, Mode: AniListFromCatalog, Target: "manga", IncludeMatched: true, DryRun: true},
			args:    []string{"sync", "anilist", "--kind", "manga", "--from-catalog", "--include-matched", "--dry-run"},
			summary: "AniList · all our manga (dry run)",
		},
		{
			name:    "concurrency and data are ignored",
			req:     TriggerRequest{Kind: KindAniList, Mode: AniListUpdated, UpdatedSince: "1d", Concurrency: 3, Data: []string{"main"}},
			args:    []string{"sync", "anilist", "--kind", "anime", "--updated-since", "1d"},
			summary: "AniList · updated in the last 1 day · anime",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan, err := testCatalogue().Plan(tt.req)
			require.NoError(t, err)
			assert.Equal(t, KindAniList, plan.Kind)
			assert.Equal(t, "anime-scraper", plan.BaseCronJob)
			assert.True(t, plan.ScraperCLI)
			assert.True(t, plan.GoOnly)
			assert.False(t, plan.Scraper, "an AniList sync does not crawl MAL")
			assert.Equal(t, tt.args, plan.Args)
			assert.Equal(t, tt.summary, plan.Summary)
		})
	}
}

func TestPlanAniListRejectsBadInput(t *testing.T) {
	ids := make([]string, maxTitles+1)
	for i := range ids {
		ids[i] = strconv.Itoa(i + 1)
	}
	tests := []struct {
		name string
		req  TriggerRequest
	}{
		{"no mode", TriggerRequest{Kind: KindAniList}},
		{"bad mode", TriggerRequest{Kind: KindAniList, Mode: "everything"}},
		{"bad target", TriggerRequest{Kind: KindAniList, Mode: AniListIDs, Target: "novel", Titles: []string{"1"}}},
		{"manga season", TriggerRequest{Kind: KindAniList, Mode: AniListSeason, Target: "manga", Season: "WINTER", Year: 2027}},
		{"bad season", TriggerRequest{Kind: KindAniList, Mode: AniListSeason, Season: "AUTUMN", Year: 2027}},
		{"season as WINTER_2027", TriggerRequest{Kind: KindAniList, Mode: AniListSeason, Season: "WINTER_2027"}},
		{"year too far ahead", TriggerRequest{Kind: KindAniList, Mode: AniListSeason, Season: "WINTER", Year: 2029}},
		{"no ids", TriggerRequest{Kind: KindAniList, Mode: AniListIDs, Titles: []string{" ", ""}}},
		{"id zero", TriggerRequest{Kind: KindAniList, Mode: AniListIDs, Titles: []string{"000"}}},
		{"id not a number", TriggerRequest{Kind: KindAniList, Mode: AniListIDs, Titles: []string{"12a"}}},
		{"negative id", TriggerRequest{Kind: KindAniList, Mode: AniListIDs, Titles: []string{"-5"}}},
		{"id too long", TriggerRequest{Kind: KindAniList, Mode: AniListIDs, Titles: []string{"1234567890"}}},
		{"MAL URL", TriggerRequest{Kind: KindAniList, Mode: AniListIDs, Titles: []string{"https://myanimelist.net/anime/1"}}},
		{"manga URL for anime", TriggerRequest{Kind: KindAniList, Mode: AniListIDs, Titles: []string{"https://anilist.co/manga/2"}}},
		{"look-alike host", TriggerRequest{Kind: KindAniList, Mode: AniListIDs, Titles: []string{"https://anilist.co.evil/anime/2"}}},
		{"option smuggled as id", TriggerRequest{Kind: KindAniList, Mode: AniListIDs, Titles: []string{"--endpoint=http://x"}}},
		{"too many ids", TriggerRequest{Kind: KindAniList, Mode: AniListIDs, Titles: ids}},
		{"no window", TriggerRequest{Kind: KindAniList, Mode: AniListUpdated}},
		{"season of manga", TriggerRequest{Kind: KindAniList, Mode: AniListSeason, Target: "manga", Season: "WINTER", Year: 2027}},
		{"includeMatched outside fromCatalog", TriggerRequest{Kind: KindAniList, Mode: AniListAll, IncludeMatched: true}},
		{"window without unit", TriggerRequest{Kind: KindAniList, Mode: AniListUpdated, UpdatedSince: "7"}},
		{"window in weeks", TriggerRequest{Kind: KindAniList, Mode: AniListUpdated, UpdatedSince: "2w"}},
		{"window zero", TriggerRequest{Kind: KindAniList, Mode: AniListUpdated, UpdatedSince: "0d"}},
		{"window too long", TriggerRequest{Kind: KindAniList, Mode: AniListUpdated, UpdatedSince: "366d"}},
		{"window too many hours", TriggerRequest{Kind: KindAniList, Mode: AniListUpdated, UpdatedSince: "8761h"}},
		{"window as a date", TriggerRequest{Kind: KindAniList, Mode: AniListUpdated, UpdatedSince: "2026-12-01"}},
		{"negative limit", TriggerRequest{Kind: KindAniList, Mode: AniListUpdated, UpdatedSince: "7d", Limit: -1}},
		{"limit too high", TriggerRequest{Kind: KindAniList, Mode: AniListUpdated, UpdatedSince: "7d", Limit: maxSyncLimit + 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := testCatalogue().Plan(tt.req)
			assert.True(t, errors.Is(err, ErrInvalidTrigger), "got %v", err)
		})
	}
}

func TestIsGoScraper(t *testing.T) {
	assert.True(t, isGoScraper("harbor.floret.dev/weeb-vip/anime-scraper-go:1.0.0"))
	assert.True(t, isGoScraper("anime-scraper-go@sha256:abc"))
	assert.True(t, isGoScraper("localhost:5000/anime-scraper-go"))
	assert.False(t, isGoScraper("harbor.floret.dev/weeb-vip/anime_scraper:1.25.0"))
	assert.False(t, isGoScraper("harbor.floret.dev/anime-scraper-go/anime_scraper:1"))
}
