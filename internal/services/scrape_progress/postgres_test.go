package scrape_progress

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/weeb-vip/scraper-api/internal/db"
	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/scrape_progress"
	"github.com/weeb-vip/scraper-api/internal/services/scrape_jobs"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Runs the repository's SQL against a real Postgres. Set
// SCRAPE_PROGRESS_TEST_DSN to a scratch database, e.g.
// "host=127.0.0.1 port=5432 user=postgres dbname=progress_test sslmode=disable".
// The test drops and recreates the two tables.
func testService(t *testing.T) (*ScrapeProgressService, *gorm.DB) {
	dsn := os.Getenv("SCRAPE_PROGRESS_TEST_DSN")
	if dsn == "" {
		t.Skip("SCRAPE_PROGRESS_TEST_DSN not set")
	}
	gdb, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	down, err := os.ReadFile("../../../db/migrations/20261212000000_scrape_progress.down.sql")
	require.NoError(t, err)
	up, err := os.ReadFile("../../../db/migrations/20261212000000_scrape_progress.up.sql")
	require.NoError(t, err)
	require.NoError(t, gdb.Exec(string(down)).Error)
	require.NoError(t, gdb.Exec(string(up)).Error)
	svc := NewScrapeProgressService(repo.NewScrapeProgressRepository(&db.DB{DB: gdb})).(*ScrapeProgressService)
	return svc, gdb
}

// bigRun: a season page with 6 anime, each with a cast list of 4 characters;
// anime 2 failed for good, a character under anime 4 failed, anime 5 is
// retrying, the rest finished or are queued.
func bigRun() []Event {
	seq := int64(0)
	ev := func(e Event) Event {
		seq++
		e.Run, e.Seq = "scrape-seasonal-1", seq
		if e.Ts == 0 {
			e.Ts = at(int(seq))
		}
		return e
	}
	var out []Event
	out = append(out, ev(Event{Ev: EvRunStarted, Workers: 2, Command: "/usr/src/app/main.js seasonal --season WINTER_2027 --headless --limit 2"}))
	out = append(out, ev(Event{Ev: EvItemQueued, ID: "season:w", Kind: "season", Label: "Winter 2027 season page", URL: "https://myanimelist.net/anime/season/2027/winter", MaxAttempts: 4}))
	out = append(out, ev(Event{Ev: EvItemStarted, ID: "season:w", Worker: 1, Attempt: 1}))
	for a := 1; a <= 6; a++ {
		out = append(out, ev(Event{Ev: EvItemQueued, ID: fmt.Sprintf("anime:%d", a), Kind: "anime", Parent: sp("season:w"), Label: fmt.Sprintf("Anime %d", a), URL: fmt.Sprintf("https://myanimelist.net/anime/%d", a), MaxAttempts: 4, Data: json.RawMessage(fmt.Sprintf(`{"url":"https://myanimelist.net/anime/%d"}`, a))}))
	}
	out = append(out, ev(Event{Ev: EvItemFinished, ID: "season:w", Attempt: 1, Outcome: "ok", Ms: 5000}))
	for a := 1; a <= 6; a++ {
		id := fmt.Sprintf("anime:%d", a)
		out = append(out, ev(Event{Ev: EvItemStarted, ID: id, Worker: 1, Attempt: 1}))
		switch a {
		case 2:
			out = append(out, ev(Event{Ev: EvItemFailed, ID: id, Attempt: 1, WillRetry: false, Error: "No english or japanese title, should retry", ErrorClass: "parse"}))
			continue
		case 5:
			out = append(out, ev(Event{Ev: EvItemFailed, ID: id, Attempt: 1, WillRetry: true, Error: "Timeout hit: 300000", ErrorClass: "timeout"}))
			continue
		case 6:
			continue // still running
		}
		cast := fmt.Sprintf("cast:%d", a)
		out = append(out, ev(Event{Ev: EvItemQueued, ID: cast, Kind: "cast", Parent: sp(id), Label: fmt.Sprintf("Anime %d", a), URL: fmt.Sprintf("https://myanimelist.net/anime/%d", a), MaxAttempts: 4}))
		out = append(out, ev(Event{Ev: EvItemFinished, ID: id, Attempt: 1, Outcome: "ok", Ms: 9000}))
		if a == 3 {
			continue // cast list still queued
		}
		out = append(out, ev(Event{Ev: EvItemStarted, ID: cast, Worker: 2, Attempt: 1}))
		for c := 1; c <= 4; c++ {
			out = append(out, ev(Event{Ev: EvItemQueued, ID: fmt.Sprintf("character:%d%d", a, c), Kind: "character", Parent: sp(cast), Label: fmt.Sprintf("Name_%d%d", a, c), URL: fmt.Sprintf("https://myanimelist.net/character/%d%d", a, c), MaxAttempts: 4, Data: json.RawMessage(fmt.Sprintf(`{"url":"https://myanimelist.net/character/%d%d","animeId":"uuid-%d","type":"character"}`, a, c, a))}))
		}
		out = append(out, ev(Event{Ev: EvItemFinished, ID: cast, Attempt: 1, Outcome: "ok", Ms: 4000}))
		if a == 4 {
			out = append(out, ev(Event{Ev: EvItemStarted, ID: "character:41", Worker: 1, Attempt: 4}))
			out = append(out, ev(Event{Ev: EvItemFailed, ID: "character:41", Attempt: 4, WillRetry: false, Error: "Navigation timeout of 30000 ms exceeded", ErrorClass: "timeout"}))
		}
	}
	return out
}

func TestPostgresFoldAndQueries(t *testing.T) {
	svc, gdb := testService(t)
	ctx := context.Background()
	events := bigRun()
	// In two batches, as the consumer would.
	require.NoError(t, svc.Apply(ctx, events[:20]))
	require.NoError(t, svc.Apply(ctx, events[20:]))
	// Redelivery changes nothing.
	require.NoError(t, svc.Apply(ctx, events[10:30]))

	svc.now = func() time.Time { return t0.Add(time.Duration(len(events)+5) * time.Second) }
	sum, err := svc.Summary(ctx, "scrape-seasonal-1", nil)
	require.NoError(t, err)
	assert.True(t, sum.HasEvents)
	assert.True(t, sum.Live)
	assert.Equal(t, 2, sum.Workers)
	// 1 season + 6 anime + 3 cast lists (anime 1, 3, 4) + 8 characters (1, 4)
	assert.Equal(t, 18, sum.Counts.Known)
	assert.Equal(t, 2, sum.Counts.Failed)
	assert.Equal(t, 1, sum.Counts.Retrying)
	assert.Equal(t, 1, sum.Counts.Running)
	assert.Equal(t, 1+3+2, sum.Counts.Done, "the season page, anime 1, 3, 4 and cast lists 1, 4")
	last := sum.Series[len(sum.Series)-1]
	assert.Equal(t, 18, last.Known)
	assert.Equal(t, sum.Counts.Finished, last.Finished)
	assert.Equal(t, 2, last.Failed)
	assert.Equal(t, sum.Counts.Known, func() int {
		n := 0
		for _, k := range sum.ByKind {
			n += k.Known
		}
		return n
	}())
	assert.Equal(t, "season", sum.ByKind[0].Kind)

	// Top level: just the season page, with everything below it counted.
	page, err := svc.Items(ctx, "scrape-seasonal-1", ItemsRequest{HasParent: true, Parent: "root"})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	season := page.Items[0]
	assert.Equal(t, "season:w", season.ID)
	assert.Equal(t, 6, season.Children)
	require.NotNil(t, season.Below)
	assert.Equal(t, 17, season.Below.Total)
	assert.Equal(t, 2, season.Below.Failed)

	// Its children, problems first: one problem each for the failed anime,
	// the retrying one and the one whose character failed, ordered by their
	// own state; then running, then done in queue order.
	page, err = svc.Items(ctx, "scrape-seasonal-1", ItemsRequest{HasParent: true, Parent: "season:w"})
	require.NoError(t, err)
	ids := []string{}
	for _, it := range page.Items {
		ids = append(ids, it.ID)
	}
	assert.Equal(t, []string{"anime:2", "anime:5", "anime:4", "anime:6", "anime:1", "anime:3"}, ids)
	assert.Equal(t, 6, page.Total)
	retrying := page.Items[1]
	require.NotNil(t, retrying.QueuePosition)
	assert.Equal(t, "Timeout hit: 300000", retrying.Error)
	assert.True(t, page.Items[0].Retryable)

	// Paging.
	page, err = svc.Items(ctx, "scrape-seasonal-1", ItemsRequest{HasParent: true, Parent: "season:w", Sort: "az", Limit: 4})
	require.NoError(t, err)
	assert.Equal(t, "4", page.NextCursor)
	page, err = svc.Items(ctx, "scrape-seasonal-1", ItemsRequest{HasParent: true, Parent: "season:w", Sort: "az", Limit: 4, Cursor: "4"})
	require.NoError(t, err)
	assert.Len(t, page.Items, 2)
	assert.Empty(t, page.NextCursor)

	// Filtered tree: failed items, shown with the items they hang under.
	page, err = svc.Items(ctx, "scrape-seasonal-1", ItemsRequest{HasParent: true, Parent: "season:w", State: "failed"})
	require.NoError(t, err)
	assert.True(t, page.Filtered)
	require.Len(t, page.Items, 2)
	assert.Equal(t, "anime:2", page.Items[0].ID)
	assert.True(t, *page.Items[0].Matches)
	assert.Equal(t, "anime:4", page.Items[1].ID)
	assert.False(t, *page.Items[1].Matches, "listed for the failed character below it")
	assert.Equal(t, 1, page.Items[1].Below.Matching)

	// Search, flat, with an underscore that must not act as a wildcard.
	page, err = svc.Items(ctx, "scrape-seasonal-1", ItemsRequest{Q: "name_4"})
	require.NoError(t, err)
	assert.Equal(t, 4, page.Total)
	page, err = svc.Items(ctx, "scrape-seasonal-1", ItemsRequest{Q: "namex4"})
	require.NoError(t, err)
	assert.Equal(t, 0, page.Total)
	page, err = svc.Items(ctx, "scrape-seasonal-1", ItemsRequest{Kind: "character", State: "problems"})
	require.NoError(t, err)
	assert.Equal(t, 1, page.Total)

	_, err = svc.Items(ctx, "scrape-seasonal-1", ItemsRequest{State: "nonsense"})
	assert.ErrorIs(t, err, ErrInvalid)
	_, err = svc.Items(ctx, "scrape-seasonal-1", ItemsRequest{Sort: "x"})
	assert.ErrorIs(t, err, ErrInvalid)

	// Item detail.
	detail, err := svc.Item(ctx, "scrape-seasonal-1", "character:41")
	require.NoError(t, err)
	assert.Equal(t, []string{"season:w", "anime:4", "cast:4"}, func() []string {
		var p []string
		for _, a := range detail.Path {
			p = append(p, a.ID)
		}
		return p
	}())
	require.Len(t, detail.Item.Attempts, 1)
	assert.Equal(t, "Navigation timeout of 30000 ms exceeded", detail.Item.Attempts[0].Error)
	detail, err = svc.Item(ctx, "scrape-seasonal-1", "cast:4")
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"character": 4}, detail.ChildrenByKind)
	_, err = svc.Item(ctx, "scrape-seasonal-1", "nope")
	assert.ErrorIs(t, err, ErrNotFound)

	// Changes since a seq: only what moved after it.
	changes, err := svc.Changes(ctx, "scrape-seasonal-1", int64(len(events)-1), 100)
	require.NoError(t, err)
	assert.Equal(t, int64(len(events)), changes.LastSeq)
	require.Len(t, changes.Items, 1)
	assert.Equal(t, "anime:6", changes.Items[0].ID)
	assert.Equal(t, "running", changes.Items[0].State)
	assert.Equal(t, time.UTC, changes.Items[0].StartedAt.Location())
	changes, err = svc.Changes(ctx, "scrape-seasonal-1", 0, 5)
	require.NoError(t, err)
	assert.True(t, changes.More)
	assert.Len(t, changes.Items, 5)

	// Retry: the failed anime and the failed character, through the items command.
	plan, err := svc.PlanRetry(ctx, "scrape-seasonal-1", nil)
	require.NoError(t, err)
	assert.Equal(t, "items", plan.Mode)
	assert.Equal(t, 2, plan.Retrying)
	assert.Equal(t, 2, plan.Request.Concurrency)
	assert.Contains(t, strings.Join(plan.Request.Items, " "), `"animeId":"uuid-4"`)
	plan, err = svc.PlanRetry(ctx, "scrape-seasonal-1", []string{"anime:2"})
	require.NoError(t, err)
	assert.Equal(t, "titles", plan.Mode)

	// The run list: counts and outcome, and a record that outlives the Job.
	runs := []scrape_jobs.Run{{Name: "scrape-seasonal-1", Kind: "seasonal", Summary: "Season WINTER_2027", TriggeredBy: "me", Status: scrape_jobs.StatusSucceeded, CreatedAt: t0, Pod: "scrape-seasonal-1-abcde"}}
	require.NoError(t, svc.Decorate(ctx, runs))
	require.NotNil(t, runs[0].Progress)
	assert.Equal(t, 18, runs[0].Progress.Known)
	assert.Equal(t, scrape_jobs.OutcomeSucceededWithFailures, runs[0].Progress.Outcome)
	assert.Equal(t, "Succeeded with 2 failed", runs[0].Progress.OutcomeText)

	archived, err := svc.ArchivedRun(ctx, "scrape-seasonal-1")
	require.NoError(t, err)
	assert.True(t, archived.Archived)
	assert.Equal(t, scrape_jobs.StatusSucceeded, archived.Status)
	assert.Equal(t, "Season WINTER_2027", archived.Summary)
	assert.Equal(t, "scrape-seasonal-1-abcde", archived.Pod)
	assert.Equal(t, []string{"/usr/src/app/main.js", "seasonal", "--season", "WINTER_2027", "--headless", "--limit", "2"}, archived.Command)

	list, err := svc.Archived(ctx, nil, t0.Add(-time.Hour), 10)
	require.NoError(t, err)
	require.Len(t, list, 1)
	list, err = svc.Archived(ctx, []string{"scrape-seasonal-1"}, t0.Add(-time.Hour), 10)
	require.NoError(t, err)
	assert.Empty(t, list)

	require.NoError(t, svc.MarkCancelled(ctx, "scrape-seasonal-1"))
	archived, err = svc.ArchivedRun(ctx, "scrape-seasonal-1")
	require.NoError(t, err)
	assert.Equal(t, scrape_jobs.StatusCancelled, archived.Status)

	// Ended run: the summary stops being live and the ETA says how long it took.
	require.NoError(t, svc.Apply(ctx, []Event{{Ev: EvRunSummary, Run: "scrape-seasonal-1", Seq: int64(len(events) + 1), Ts: at(len(events) + 1)}}))
	sum, err = svc.Summary(ctx, "scrape-seasonal-1", nil)
	require.NoError(t, err)
	assert.False(t, sum.Live)
	assert.Equal(t, EtaFinished, sum.Eta.State)

	// A run without events.
	sum, err = svc.Summary(ctx, "nothing", nil)
	require.NoError(t, err)
	assert.False(t, sum.HasEvents)

	// Pruning removes the run and its items.
	svc.now = func() time.Time { return time.Now().Add(48 * time.Hour) }
	n, err := svc.Prune(ctx, 24*time.Hour)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
	var left int64
	require.NoError(t, gdb.Table("scrape_run_item").Count(&left).Error)
	assert.Equal(t, int64(0), left)
}
