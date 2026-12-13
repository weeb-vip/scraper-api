package scrape_progress

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/scrape_progress"
	"github.com/weeb-vip/scraper-api/internal/services/scrape_jobs"
)

func failedItem(id, kind, url, data string) repo.ScrapeRunItem {
	return repo.ScrapeRunItem{ID: id, Kind: kind, URL: url, Data: data, State: repo.StateFailed, Label: id}
}

func TestRetryOfAnimeUsesTheTitlesTrigger(t *testing.T) {
	plan := PlanRetry("scrape-seasonal-1", []repo.ScrapeRunItem{
		failedItem("anime:1", "anime", "https://myanimelist.net/anime/1/Cowboy_Bebop", `{"url":"https://myanimelist.net/anime/1/Cowboy_Bebop","seasonYear":"SPRING_1998"}`),
		failedItem("cast:1", "cast", "https://myanimelist.net/anime/1/Cowboy_Bebop", `{}`),
		failedItem("episodes:5", "episodes", "https://myanimelist.net/anime/5/Cowboy_Bebop_Movie", `{}`),
	}, 2)
	assert.Equal(t, "titles", plan.Mode)
	assert.Equal(t, scrape_jobs.TriggerRequest{
		Kind:        scrape_jobs.KindAnime,
		Scope:       scrape_jobs.ScopeTitles,
		Titles:      []string{"https://myanimelist.net/anime/1/Cowboy_Bebop", "https://myanimelist.net/anime/5/Cowboy_Bebop_Movie"},
		RetryOf:     "scrape-seasonal-1",
		Concurrency: 2,
	}, plan.Request)
	assert.Equal(t, 3, plan.Retrying)
	assert.Contains(t, plan.Description, "Anime · specific titles run for 2 anime pages")

	// The plan must be one the trigger accepts.
	_, err := (scrape_jobs.Catalogue{ScraperCronJob: "anime-scraper"}).Plan(plan.Request)
	assert.NoError(t, err)
}

func TestRetryOfListsAloneOnlyScrapesThoseLists(t *testing.T) {
	plan := PlanRetry("r", []repo.ScrapeRunItem{
		failedItem("episodes:5", "episodes", "https://myanimelist.net/anime/5", `{}`),
	}, 1)
	assert.Equal(t, []string{"main", "episodes"}, plan.Request.Data)
}

func TestRetryOfPeopleUsesTheItemsCommandWithTheirData(t *testing.T) {
	plan := PlanRetry("r", []repo.ScrapeRunItem{
		failedItem("person:118", "person", "https://myanimelist.net/people/118/Romi_Park", `{"url":"https://myanimelist.net/people/118/Romi_Park","givenName":"Romi","familyName":"Park","type":"voice_actor"}`),
		failedItem("character:11", "character", "https://myanimelist.net/character/11/Edward_Elric", `{"url":"https://myanimelist.net/character/11/Edward_Elric","animeId":"uuid","characterName":"Elric, Edward","malCharacterId":11,"type":"character"}`),
		failedItem("anime:1", "anime", "https://myanimelist.net/anime/1", `{"url":"https://myanimelist.net/anime/1"}`),
	}, 1)
	assert.Equal(t, "items", plan.Mode)
	assert.Equal(t, scrape_jobs.KindItems, plan.Request.Kind)
	require.Len(t, plan.Request.Items, 3)
	var spec map[string]any
	require.NoError(t, json.Unmarshal([]byte(plan.Request.Items[0]), &spec))
	assert.Equal(t, map[string]any{"kind": "person", "url": "https://myanimelist.net/people/118/Romi_Park", "givenName": "Romi", "familyName": "Park", "type": "voice_actor"}, spec)
	assert.Equal(t, map[string]int{"person": 1, "character": 1, "anime": 1}, plan.ByKind)

	jp, err := (scrape_jobs.Catalogue{ScraperCronJob: "anime-scraper"}).Plan(plan.Request)
	require.NoError(t, err)
	assert.Equal(t, "Retry of r: 1 anime, 1 character, 1 voice actor", jp.Summary)
	assert.Equal(t, []string{"items", "--headless", "--limit", "1"}, jp.Args[:4])
}

func TestRetrySkipsWhatCannotBeRerunAndCapsTheRun(t *testing.T) {
	var failed []repo.ScrapeRunItem
	failed = append(failed, failedItem("season:winter_2027", "season", "https://myanimelist.net/anime/season/2027/winter", `{}`))
	for i := 0; i < MaxRetryItems+5; i++ {
		failed = append(failed, failedItem(fmt.Sprintf("person:%d", i), "person", fmt.Sprintf("https://myanimelist.net/people/%d", i), `{}`))
	}
	plan := PlanRetry("r", failed, 1)
	assert.Equal(t, MaxRetryItems, plan.Retrying)
	assert.Equal(t, 5, plan.Remaining)
	require.Len(t, plan.Skipped, 1)
	assert.Equal(t, "season", plan.Skipped[0].Kind)
	assert.Contains(t, plan.Description, "5 more are over the 200-per-run limit")
}

func TestRetryWithNothingToRetry(t *testing.T) {
	plan := PlanRetry("r", nil, 1)
	assert.Equal(t, 0, plan.Retrying)
	assert.Equal(t, scrape_jobs.Kind(""), plan.Request.Kind)
}

func TestConcurrencyOf(t *testing.T) {
	assert.Equal(t, 3, concurrencyOf("/usr/src/app/main.js seasonal --season WINTER_2027 --headless --limit 3"))
	assert.Equal(t, 1, concurrencyOf("sh -c whatever"))
	assert.Equal(t, 1, concurrencyOf("main.js --limit 50"))
}

func TestRetrySkipsAniListTitles(t *testing.T) {
	plan := PlanRetry("scrape-anilist-1", []repo.ScrapeRunItem{
		failedItem("anilist:5114", "anilist", "https://anilist.co/anime/5114", `{"type":"anilist","id":"5114","kind":"anime"}`),
	}, 1)
	assert.Equal(t, 0, plan.Retrying)
	require.Len(t, plan.Skipped, 1)
	assert.Equal(t, "anilist", plan.Skipped[0].Kind)
	assert.Contains(t, plan.Skipped[0].Reason, "starting another AniList sync")
	assert.True(t, validKind("anilist"), "a sync's items can be filtered by kind")
}

func TestRetrySkipsMangaSyncTitles(t *testing.T) {
	assert.False(t, retryKinds["mangadex"], "a MangaDex sync item is never retried")
	assert.False(t, retryKinds["mangaupdates"], "a MangaUpdates sync item is never retried")

	plan := PlanRetry("scrape-manga-sync-1", []repo.ScrapeRunItem{
		failedItem("mangadex:a96676e5-8ae2-425e-b549-7f15dd34a6d8", "mangadex", "https://mangadex.org/title/a96676e5-8ae2-425e-b549-7f15dd34a6d8", `{"type":"mangadex","id":"a96676e5-8ae2-425e-b549-7f15dd34a6d8"}`),
		failedItem("mangaupdates:55099564912", "mangaupdates", "https://www.mangaupdates.com/series/55099564912", `{"type":"mangaupdates","id":"55099564912"}`),
	}, 1)
	assert.Equal(t, 0, plan.Retrying)
	require.Len(t, plan.Skipped, 2)
	assert.Equal(t, "mangadex", plan.Skipped[0].Kind)
	assert.Contains(t, plan.Skipped[0].Reason, "another MangaDex sync")
	assert.Equal(t, "mangaupdates", plan.Skipped[1].Kind)
	assert.Contains(t, plan.Skipped[1].Reason, "another MangaUpdates sync")

	assert.Equal(t, "MangaDex title", kindNoun("mangadex", 1))
	assert.Equal(t, "MangaDex titles", kindNoun("mangadex", 2))
	assert.Equal(t, "MangaUpdates series", kindNoun("mangaupdates", 1))
	assert.Equal(t, "MangaUpdates series", kindNoun("mangaupdates", 3))
	assert.True(t, validKind("mangadex"), "a sync's items can be filtered by kind")
	assert.True(t, validKind("mangaupdates"), "a sync's items can be filtered by kind")
}
