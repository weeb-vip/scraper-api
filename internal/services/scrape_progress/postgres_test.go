package scrape_progress

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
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

// migrations are the scrape progress migrations, oldest first.
var migrations = []string{"20261212000000_scrape_progress", "20261212120000_scrape_progress_scale", "20261213000000_scrape_run_reports_progress", "20261214000000_scrape_run_expected", "20261214120000_scrape_run_passes"}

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
	// The first migration's down drops both tables, and all that came after.
	down, err := os.ReadFile("../../../db/migrations/" + migrations[0] + ".down.sql")
	require.NoError(t, err)
	require.NoError(t, gdb.Exec(string(down)).Error)
	for _, m := range migrations {
		up, err := os.ReadFile("../../../db/migrations/" + m + ".up.sql")
		require.NoError(t, err)
		require.NoError(t, gdb.Exec(string(up)).Error)
	}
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
	sum, err := svc.Summary(ctx, "scrape-seasonal-1", JobState{})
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

	// Changes since a cursor: only what moved after it. The redelivery
	// changed nothing, so the cursor before the last event finds only its item.
	changes, err := svc.Changes(ctx, "scrape-seasonal-1", int64(len(events)-1), 100, JobState{})
	require.NoError(t, err)
	assert.Equal(t, int64(len(events)), changes.LastSeq)
	assert.Equal(t, int64(len(events)+20), changes.Cursor, "every event folded counts, the 20 redelivered too")
	require.Len(t, changes.Items, 1)
	assert.Equal(t, "anime:6", changes.Items[0].ID)
	assert.Equal(t, "running", changes.Items[0].State)
	assert.Equal(t, time.UTC, changes.Items[0].StartedAt.Location())
	changes, err = svc.Changes(ctx, "scrape-seasonal-1", 0, 5, JobState{})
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
	assert.False(t, archived.ReportsProgress)

	// A run relabelled while its Job is still there rewrites its record.
	runs[0].Scheduled, runs[0].ReportsProgress = true, true
	require.NoError(t, svc.Decorate(ctx, runs))
	archived, err = svc.ArchivedRun(ctx, "scrape-seasonal-1")
	require.NoError(t, err)
	assert.True(t, archived.Scheduled)
	assert.True(t, archived.ReportsProgress)

	// Saving meta without the flag keeps it.
	require.NoError(t, svc.Repository.SaveRunMeta(ctx, []repo.ScrapeRun{{Name: "scrape-seasonal-1", Kind: "seasonal", Summary: "Season WINTER_2027", CreatedAt: t0}}))
	archived, err = svc.ArchivedRun(ctx, "scrape-seasonal-1")
	require.NoError(t, err)
	assert.True(t, archived.ReportsProgress)
	runs[0].Scheduled, runs[0].ReportsProgress = false, false
	require.NoError(t, svc.Decorate(ctx, runs))
	require.NoError(t, svc.Repository.SaveRunMeta(ctx, []repo.ScrapeRun{{Name: "scrape-seasonal-1", Kind: "seasonal", Summary: "Season WINTER_2027", CreatedAt: t0}}))
	archived, err = svc.ArchivedRun(ctx, "scrape-seasonal-1")
	require.NoError(t, err)
	assert.False(t, archived.ReportsProgress, "a nil does not reset false either")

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
	sum, err = svc.Summary(ctx, "scrape-seasonal-1", JobState{})
	require.NoError(t, err)
	assert.False(t, sum.Live)
	assert.Equal(t, EtaFinished, sum.Eta.State)

	// A run without events.
	sum, err = svc.Summary(ctx, "nothing", JobState{})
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

func ids(page *ItemsPage) []string {
	out := []string{}
	for _, it := range page.Items {
		out = append(out, it.ID)
	}
	return out
}

func TestPostgresSorts(t *testing.T) {
	svc, _ := testService(t)
	ctx := context.Background()
	require.NoError(t, svc.Apply(ctx, bigRun()))

	children := func(sort string) []string {
		page, err := svc.Items(ctx, "scrape-seasonal-1", ItemsRequest{HasParent: true, Parent: "season:w", Sort: sort})
		require.NoError(t, err, sort)
		return ids(page)
	}
	// anime 1, 3, 4 finished in that order, 2 failed between 1 and 3, 5 is
	// retrying, 6 running.
	assert.Equal(t, []string{"anime:6", "anime:5", "anime:4", "anime:3", "anime:2", "anime:1"}, children("active"),
		"running, retrying, then latest finished first")
	assert.Equal(t, []string{"anime:4", "anime:3", "anime:2", "anime:1", "anime:6", "anime:5"}, children("finished"),
		"latest finished first, then the rest in queue order (a retry joins the back)")
	assert.Equal(t, []string{"anime:1", "anime:3", "anime:4", "anime:2", "anime:6", "anime:5"}, children("slowest"))
	assert.Equal(t, []string{"anime:6", "anime:5", "anime:1", "anime:2", "anime:3", "anime:4"}, children("queue"))

	// Every sort is accepted and pages without repeats.
	for sort := range repo.Sorts {
		seen := map[string]bool{}
		cursor := ""
		for {
			page, err := svc.Items(ctx, "scrape-seasonal-1", ItemsRequest{Sort: sort, Limit: 5, Cursor: cursor})
			require.NoError(t, err, sort)
			assert.Equal(t, 18, page.Total, sort)
			for _, it := range page.Items {
				assert.False(t, seen[it.ID], "%s repeats %s", sort, it.ID)
				seen[it.ID] = true
			}
			if page.NextCursor == "" {
				break
			}
			cursor = page.NextCursor
		}
		assert.Len(t, seen, 18, sort)
	}
}

// checkCounters compares the counters the fold kept with a count from scratch.
func checkCounters(t *testing.T, gdb *gorm.DB, run string) {
	t.Helper()
	var wrong []struct {
		ID            string
		Children      int
		ProblemsBelow int
		C             int
		P             int
	}
	require.NoError(t, gdb.Raw(`
		SELECT * FROM (
			SELECT p.id, p.children, p.problems_below,
				(SELECT count(*) FROM scrape_run_item c WHERE c.run_name = p.run_name AND c.parent_id = p.id) AS c,
				(SELECT count(*) FROM scrape_run_item d WHERE d.run_name = p.run_name AND d.path LIKE p.path || '/%'
					AND d.state IN ('failed', 'retrying')) AS p
			FROM scrape_run_item p WHERE p.run_name = ?
		) t WHERE children <> c OR problems_below <> p`, run).Scan(&wrong).Error)
	assert.Empty(t, wrong)
}

func TestPostgresCountersFollowTheFold(t *testing.T) {
	svc, gdb := testService(t)
	ctx := context.Background()
	events := bigRun()

	// One event at a time, checking as it goes.
	for i, ev := range events {
		require.NoError(t, svc.Apply(ctx, []Event{ev}))
		if i%10 == 0 {
			checkCounters(t, gdb, "scrape-seasonal-1")
		}
	}
	checkCounters(t, gdb, "scrape-seasonal-1")
	var season repo.ScrapeRunItem
	require.NoError(t, gdb.Where("run_name = ? AND id = ?", "scrape-seasonal-1", "season:w").First(&season).Error)
	assert.Equal(t, 6, season.Children)
	assert.Equal(t, 3, season.ProblemsBelow, "anime 2 failed, anime 5 retrying, a character of anime 4 failed")

	// Redelivered, the counters do not move.
	require.NoError(t, svc.Apply(ctx, events))
	checkCounters(t, gdb, "scrape-seasonal-1")

	// The retry succeeds: one problem fewer.
	require.NoError(t, svc.Apply(ctx, []Event{
		{Ev: EvItemStarted, Run: "scrape-seasonal-1", Seq: 1000, Ts: at(1000), ID: "anime:5", Worker: 1, Attempt: 2},
		{Ev: EvItemFinished, Run: "scrape-seasonal-1", Seq: 1001, Ts: at(1001), ID: "anime:5", Attempt: 2, Outcome: "ok", Ms: 100},
	}))
	checkCounters(t, gdb, "scrape-seasonal-1")
	require.NoError(t, gdb.Where("run_name = ? AND id = ?", "scrape-seasonal-1", "season:w").First(&season).Error)
	assert.Equal(t, 2, season.ProblemsBelow)
}

func TestPostgresCountersOutOfOrder(t *testing.T) {
	svc, gdb := testService(t)
	ctx := context.Background()
	events := bigRun()
	// Batches folded in reverse, as replicas racing each other might.
	for end := len(events); end > 0; end -= 7 {
		require.NoError(t, svc.Apply(ctx, events[max(end-7, 0):end]))
	}
	checkCounters(t, gdb, "scrape-seasonal-1")
	page, err := svc.Items(ctx, "scrape-seasonal-1", ItemsRequest{HasParent: true, Parent: "season:w", Sort: "active"})
	require.NoError(t, err)
	assert.Equal(t, []string{"anime:6", "anime:5", "anime:4", "anime:3", "anime:2", "anime:1"}, ids(page))

	// What was queued below an item before the item was placed moved with it.
	items, err := svc.Repository.GetItems(ctx, "scrape-seasonal-1", []string{"character:41"})
	require.NoError(t, err)
	assert.Equal(t, "season:w/anime:4/cast:4/character:41", items[0].Path)
	assert.Equal(t, 3, items[0].Depth)

	// Shuffled batches end where the in-order fold does.
	rng := rand.New(rand.NewSource(7))
	for round := 0; round < 5; round++ {
		svc, gdb = testService(t)
		var batches [][]Event
		for i := 0; i < len(events); i += 5 {
			batches = append(batches, events[i:min(i+5, len(events))])
		}
		rng.Shuffle(len(batches), func(i, j int) { batches[i], batches[j] = batches[j], batches[i] })
		for _, b := range batches {
			require.NoError(t, svc.Apply(ctx, b))
		}
		checkCounters(t, gdb, "scrape-seasonal-1")
		var paths []string
		require.NoError(t, gdb.Raw(`SELECT path || ' ' || depth FROM scrape_run_item WHERE run_name = ? ORDER BY id`, "scrape-seasonal-1").Scan(&paths).Error)
		var want []string
		inOrder, wantDB := testService(t)
		require.NoError(t, inOrder.Apply(ctx, events))
		require.NoError(t, wantDB.Raw(`SELECT path || ' ' || depth FROM scrape_run_item WHERE run_name = ? ORDER BY id`, "scrape-seasonal-1").Scan(&want).Error)
		assert.Equal(t, want, paths, "round %d", round)
	}
}

func TestPostgresItemsWithoutItemQueued(t *testing.T) {
	svc, gdb := testService(t)
	ctx := context.Background()
	run := "scrape-manga-1"
	ev := func(e Event) Event { e.Run = run; e.Ts = at(int(e.Seq)); return e }
	require.NoError(t, svc.Apply(ctx, []Event{
		ev(Event{Ev: EvRunStarted, Seq: 1, Workers: 2}),
		ev(Event{Ev: EvItemQueued, Seq: 2, ID: "manga:1", Kind: "manga", Label: "One", MaxAttempts: 4}),
		// The scraper dropped item.queued for these.
		ev(Event{Ev: EvItemStarted, Seq: 3, ID: "manga:2", Worker: 1, Attempt: 1}),
		ev(Event{Ev: EvItemFinished, Seq: 4, ID: "manga:2", Attempt: 1, Outcome: "ok", Ms: 1200, Label: "Two"}),
		ev(Event{Ev: EvItemFailed, Seq: 5, ID: "manga:3", Attempt: 2, WillRetry: true, Error: "Timeout", ErrorClass: "timeout"}),
		ev(Event{Ev: EvItemFailed, Seq: 6, ID: "character:9", Parent: sp("manga:1"), Attempt: 4, Error: "gone", ErrorClass: "other"}),
		ev(Event{Ev: EvItemStarted, Seq: 7, ID: "manga:4", Worker: 2, Attempt: 1}),
	}))
	items, err := svc.Repository.GetItems(ctx, run, []string{"manga:2", "manga:3", "character:9", "manga:4"})
	require.NoError(t, err)
	byID := map[string]repo.ScrapeRunItem{}
	for _, it := range items {
		byID[it.ID] = it
	}
	require.Len(t, byID, 4)
	assert.Equal(t, repo.StateOK, byID["manga:2"].State)
	assert.Equal(t, "manga", byID["manga:2"].Kind)
	assert.Equal(t, "Two", byID["manga:2"].Label)
	assert.Equal(t, int64(1200), byID["manga:2"].DurationMs)
	assert.Equal(t, repo.StateRetrying, byID["manga:3"].State)
	assert.Equal(t, 2, byID["manga:3"].MaxAttempts, "at least the attempt it reached")
	assert.Equal(t, repo.StateFailed, byID["character:9"].State)
	assert.Equal(t, "manga:1/character:9", byID["character:9"].Path, "placed under the parent the event names")
	assert.Equal(t, repo.StateRunning, byID["manga:4"].State)
	checkCounters(t, gdb, run)

	page, err := svc.Items(ctx, run, ItemsRequest{HasParent: true, Parent: "root", Sort: "active"})
	require.NoError(t, err)
	assert.Equal(t, []string{"manga:4", "manga:3", "manga:2", "manga:1"}, ids(page))
	assert.Equal(t, 1, page.Items[3].Children)
	assert.Equal(t, 1, page.Items[3].Below.Failed)

	// The item.queued turns up late: it fills in, without undoing the state.
	require.NoError(t, svc.Apply(ctx, []Event{ev(Event{Ev: EvItemQueued, Seq: 2, ID: "manga:2", Kind: "manga", Label: "Two", URL: "https://myanimelist.net/manga/2", MaxAttempts: 4})}))
	items, err = svc.Repository.GetItems(ctx, run, []string{"manga:2"})
	require.NoError(t, err)
	assert.Equal(t, repo.StateOK, items[0].State)
	assert.Equal(t, "https://myanimelist.net/manga/2", items[0].URL)
}

func TestPostgresQueuePositions(t *testing.T) {
	svc, _ := testService(t)
	ctx := context.Background()
	run := "scrape-manga-2"
	events := []Event{{Ev: EvRunStarted, Run: run, Seq: 1, Ts: at(0)}}
	for i := 1; i <= 40; i++ {
		events = append(events, Event{Ev: EvItemQueued, Run: run, Seq: int64(1 + i), Ts: at(i), ID: fmt.Sprintf("manga:%02d", i), Kind: "manga", Label: fmt.Sprintf("M%02d", 41-i)})
	}
	// manga:01..03 start; manga:04 fails and goes to the back.
	for i := 1; i <= 3; i++ {
		events = append(events, Event{Ev: EvItemStarted, Run: run, Seq: int64(100 + i), Ts: at(100 + i), ID: fmt.Sprintf("manga:%02d", i), Attempt: 1})
	}
	events = append(events,
		Event{Ev: EvItemStarted, Run: run, Seq: 110, Ts: at(110), ID: "manga:04", Attempt: 1},
		Event{Ev: EvItemFailed, Run: run, Seq: 111, Ts: at(111), ID: "manga:04", Attempt: 1, WillRetry: true})
	require.NoError(t, svc.Apply(ctx, events))

	want := map[string]int{"manga:40": 36, "manga:04": 37, "manga:05": 1, "manga:20": 16}
	for _, sort := range []string{"queue", "az", "recent", "active"} {
		for _, limit := range []int{3, 50} {
			page, err := svc.Items(ctx, run, ItemsRequest{Sort: sort, Limit: limit, Cursor: "2"})
			require.NoError(t, err)
			all, err := svc.Items(ctx, run, ItemsRequest{Sort: sort, Limit: 200})
			require.NoError(t, err)
			for _, it := range append(page.Items, all.Items...) {
				if it.State == repo.StateRunning {
					assert.Nil(t, it.QueuePosition)
					continue
				}
				require.NotNil(t, it.QueuePosition, it.ID)
				if p, ok := want[it.ID]; ok {
					assert.Equal(t, p, *it.QueuePosition, "%s sort=%s", it.ID, sort)
				}
			}
		}
	}
	changes, err := svc.Changes(ctx, run, 0, 100, JobState{})
	require.NoError(t, err)
	for _, it := range changes.Items {
		if p, ok := want[it.ID]; ok {
			require.NotNil(t, it.QueuePosition)
			assert.Equal(t, p, *it.QueuePosition, it.ID)
		}
	}
}

// The reports_progress migration fills the flag in for runs recorded before
// it, and relabels kubectl runs of a CronJob that were recorded as scheduled.
func TestPostgresReportsProgressBackfill(t *testing.T) {
	svc, gdb := testService(t)
	ctx := context.Background()
	m := "20261213000000_scrape_run_reports_progress"
	down, err := os.ReadFile("../../../db/migrations/" + m + ".down.sql")
	require.NoError(t, err)
	require.NoError(t, gdb.Exec(string(down)).Error)

	require.NoError(t, gdb.Exec(`INSERT INTO scrape_run (name, kind, summary, triggered_by, cron_job, scheduled, status, last_seq, started_at) VALUES
		('reported', 'seasonal', 'Season', 'me', 'anime-scraper', false, 'succeeded', 40, now()),
		('silent', 'cronjob', 'Scheduled run of anime-scraper-anilist-sync', '', 'anime-scraper-anilist-sync', true, 'succeeded', 0, NULL),
		('still-running', 'seasonal', 'Season', 'me', 'anime-scraper', false, '', 0, NULL),
		('anime-scraper-anilist-sync-29953440', 'cronjob', 'Scheduled run of anime-scraper-anilist-sync', '', 'anime-scraper-anilist-sync', true, 'succeeded', 0, NULL),
		('anime-scraper-anilist-all-20261213', 'cronjob', 'Scheduled run of anime-scraper-anilist-sync', '', 'anime-scraper-anilist-sync', true, 'failed', 0, NULL),
		('only-items', 'seasonal', 'Season', 'me', 'anime-scraper', false, 'failed', 0, NULL)`).Error)
	require.NoError(t, gdb.Exec(`INSERT INTO scrape_run_item (run_name, id, kind, path, state, queued_at) VALUES ('only-items', 'a', 'anime', 'a', 'queued', now())`).Error)

	up, err := os.ReadFile("../../../db/migrations/" + m + ".up.sql")
	require.NoError(t, err)
	require.NoError(t, gdb.Exec(string(up)).Error)

	get := func(name string) repo.ScrapeRun {
		runs, err := svc.Repository.GetRuns(ctx, []string{name})
		require.NoError(t, err)
		require.Contains(t, runs, name)
		return *runs[name]
	}
	flag := func(name string) *bool { return get(name).ReportsProgress }

	assert.Equal(t, ptr(true), flag("reported"))
	assert.Equal(t, ptr(false), flag("silent"))
	assert.Nil(t, flag("still-running"), "not finished: it may yet report")
	assert.Nil(t, flag("only-items"), "it has items, whatever last_seq says")
	assert.Equal(t, ptr(false), flag("anime-scraper-anilist-all-20261213"))

	sched := get("anime-scraper-anilist-sync-29953440")
	assert.True(t, sched.Scheduled, "a name the CronJob controller gives")
	assert.Equal(t, "Scheduled run of anime-scraper-anilist-sync", sched.Summary)

	manual := get("anime-scraper-anilist-all-20261213")
	assert.False(t, manual.Scheduled)
	assert.Equal(t, "Manual run of anime-scraper-anilist-sync", manual.Summary)
	assert.Equal(t, "kubectl", manual.TriggeredBy)

	silent := get("silent")
	assert.False(t, silent.Scheduled, "silent is not a controller name either")
}

// run.expected is kept on the run, the newest by seq standing, and the run
// page's summary carries it; saving the Job's side of the run keeps it.
func TestPostgresExpected(t *testing.T) {
	svc, _ := testService(t)
	ctx := context.Background()
	name := "scrape-anilist-all-1"
	ev := func(seq int64, e Event) Event {
		e.Run, e.Seq, e.Ts = name, seq, at(int(seq))
		return e
	}
	require.NoError(t, svc.Apply(ctx, []Event{
		ev(1, Event{Ev: EvRunStarted, Command: "sync anilist --all", Workers: 1}),
		ev(2, Event{Ev: EvRunExpected, Expected: 120, More: true}),
		ev(3, Event{Ev: EvItemQueued, ID: "anilist:1", Kind: "anilist", Label: "One"}),
	}))
	sum, err := svc.Summary(ctx, name, JobState{})
	require.NoError(t, err)
	assert.Equal(t, ptr(120), sum.Expected)
	assert.True(t, sum.ExpectedMore)

	// A later estimate, then an older one redelivered late: the later stands.
	require.NoError(t, svc.Apply(ctx, []Event{ev(5, Event{Ev: EvRunExpected, Expected: 4870, More: false})}))
	require.NoError(t, svc.Apply(ctx, []Event{ev(4, Event{Ev: EvRunExpected, Expected: 900, More: true})}))
	require.NoError(t, svc.Repository.SaveRunMeta(ctx, []repo.ScrapeRun{{Name: name, Kind: "anilist", Summary: "AniList: every anime", CreatedAt: t0}}))
	sum, err = svc.Summary(ctx, name, JobState{})
	require.NoError(t, err)
	assert.Equal(t, ptr(4870), sum.Expected)
	assert.False(t, sum.ExpectedMore)

	// A run that sent none has none.
	require.NoError(t, svc.Apply(ctx, []Event{{Ev: EvRunStarted, Run: "seasonal-1", Seq: 1, Ts: at(0)}}))
	sum, err = svc.Summary(ctx, "seasonal-1", JobState{})
	require.NoError(t, err)
	assert.Nil(t, sum.Expected)
}

// Two passes under one run, folded by two "replicas" in no particular
// order: the passes survive the round trip through the row, and the run
// ends only with the last.
func TestPostgresTwoPasses(t *testing.T) {
	svc, _ := testService(t)
	ctx := context.Background()
	anime, manga := twoPasses()
	for _, evs := range [][]Event{anime[:4], manga[:2], anime[4:], manga[2:4]} {
		require.NoError(t, svc.Apply(ctx, evs))
	}
	rec, err := svc.Repository.GetRun(ctx, "r")
	require.NoError(t, err)
	assert.Nil(t, rec.EndedAt)
	assert.Equal(t, t0, rec.StartedAt.UTC())
	assert.Equal(t, 2, rec.PassesStarted)
	assert.EqualValues(t, 12, rec.Events)

	sum, err := svc.Summary(ctx, "r", JobState{Running: true})
	require.NoError(t, err)
	assert.True(t, sum.Live)
	assert.NotEqual(t, EtaFinished, sum.Eta.State)

	// The Job's side of the row leaves the passes alone.
	require.NoError(t, svc.Repository.SaveRunMeta(ctx, []repo.ScrapeRun{{Name: "r", Kind: "anilist", Summary: "AniList", CreatedAt: t0}}))
	require.NoError(t, svc.Apply(ctx, manga[4:]))
	rec, err = svc.Repository.GetRun(ctx, "r")
	require.NoError(t, err)
	require.NotNil(t, rec.EndedAt)
	assert.Equal(t, t0.Add(8*time.Second), rec.EndedAt.UTC())
	assert.Equal(t, 5, rec.Deduped)
	assert.Equal(t, 2, rec.PassesEnded)
}

// The migration repairs a run of two passes the old fold got wrong -- the
// anime pass's summary ended it while the manga pass (its seq restarted at
// 1) went on -- and leaves runs of one pass alone.
func TestPostgresPassesMigrationRepairs(t *testing.T) {
	svc, gdb := testService(t)
	ctx := context.Background()
	down, err := os.ReadFile("../../../db/migrations/20261214120000_scrape_run_passes.down.sql")
	require.NoError(t, err)
	require.NoError(t, gdb.Exec(string(down)).Error)

	first := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Millisecond)
	animeEnd := first.Add(78 * time.Minute)
	mangaFirst := animeEnd.Add(3 * time.Second)
	old := time.Now().UTC().Add(-5 * 24 * time.Hour).Truncate(time.Millisecond)
	// live: as the old fold left it. single: one pass, a late event a
	// second after its summary. stale: two passes, but a week old.
	require.NoError(t, gdb.Exec(`INSERT INTO scrape_run (name, created_at, updated_at, started_at, last_event_at, ended_at, last_seq, deduped)
		VALUES ('live', ?, now(), ?, ?, ?, 68285, 2), ('single', ?, now(), ?, ?, ?, 40, 0), ('stale', ?, now(), ?, ?, ?, 900, 0)`,
		first, animeEnd.Add(-400*time.Millisecond), first.Add(107*time.Minute), animeEnd,
		first, first.Add(time.Second), first.Add(2*time.Minute), first.Add(time.Minute),
		old, old.Add(time.Hour), old.Add(2*time.Hour), old.Add(time.Hour)).Error)
	require.NoError(t, gdb.Exec(`INSERT INTO scrape_run_item (run_name, id, kind, path, state, queued_at, queue_seq, last_seq, data, warnings, attempts)
		VALUES ('live', 'anilist:1', 'anilist', 'anilist:1', 'ok', ?, 2, 4, '{}', '[]', '[]'),
		       ('live', 'anilist:30001', 'anilist', 'anilist:30001', 'running', ?, 2, 3, '{}', '[]', '[]'),
		       ('single', 'anime:1', 'anime', 'anime:1', 'ok', ?, 38, 40, '{}', '[]', '[]'),
		       ('stale', 'anilist:2', 'anilist', 'anilist:2', 'ok', ?, 2, 3, '{}', '[]', '[]')`,
		first.Add(500*time.Millisecond), mangaFirst, first.Add(30*time.Second), old.Add(90*time.Minute)).Error)

	up, err := os.ReadFile("../../../db/migrations/20261214120000_scrape_run_passes.up.sql")
	require.NoError(t, err)
	require.NoError(t, gdb.Exec(string(up)).Error)

	live, err := svc.Repository.GetRun(ctx, "live")
	require.NoError(t, err)
	assert.Equal(t, first.Add(500*time.Millisecond), live.StartedAt.UTC(), "back to the first pass's first item")
	assert.Nil(t, live.EndedAt, "the second pass went on after the first's summary")
	assert.EqualValues(t, 68285, live.Events)
	assert.Equal(t, 2, live.PassesStarted)
	assert.Equal(t, 1, live.PassesEnded)
	require.NotNil(t, live.Passes)

	single, err := svc.Repository.GetRun(ctx, "single")
	require.NoError(t, err)
	require.NotNil(t, single.EndedAt, "a run of one pass keeps its end, a late event or not")
	assert.Equal(t, first.Add(time.Minute), single.EndedAt.UTC())
	assert.Equal(t, first.Add(time.Second), single.StartedAt.UTC())
	assert.Nil(t, single.Passes)

	stale, err := svc.Repository.GetRun(ctx, "stale")
	require.NoError(t, err)
	assert.NotNil(t, stale.EndedAt, "older than two days: left alone")
	assert.Nil(t, stale.Passes)

	// The live run folds on from its passes: the manga pass's items stream
	// although their seqs are below the anime pass's, and its summary ends
	// the run with both passes' deduped.
	cursor := live.Events
	ms := first.Add(107 * time.Minute).UnixMilli()
	require.NoError(t, svc.Apply(ctx, []Event{
		{Ev: EvItemFinished, Run: "live", Seq: 9000, Ts: ms + 1_000, ID: "anilist:30001", Attempt: 1, Outcome: "ok"},
	}))
	changes, err := svc.Changes(ctx, "live", cursor, 10, JobState{Running: true})
	require.NoError(t, err)
	require.Len(t, changes.Items, 1)
	assert.Equal(t, "anilist:30001", changes.Items[0].ID)
	assert.False(t, changes.Ended)
	live, err = svc.Repository.GetRun(ctx, "live")
	require.NoError(t, err)
	assert.Nil(t, live.EndedAt)

	require.NoError(t, svc.Apply(ctx, []Event{{Ev: EvRunSummary, Run: "live", Seq: 9001, Ts: ms + 2_000, Deduped: 3}}))
	live, err = svc.Repository.GetRun(ctx, "live")
	require.NoError(t, err)
	require.NotNil(t, live.EndedAt)
	assert.Equal(t, time.UnixMilli(ms+2_000).UTC(), live.EndedAt.UTC())
	assert.Equal(t, 5, live.Deduped, "the first pass's deduped is kept")
	assert.Equal(t, 2, live.PassesEnded)
	assert.Equal(t, first.Add(500*time.Millisecond), live.StartedAt.UTC())
	assert.EqualValues(t, 68285, live.LastSeq)

	// Its anime run.started, redelivered, takes the guessed start's place.
	require.NoError(t, svc.Apply(ctx, []Event{{Ev: EvRunStarted, Run: "live", Seq: 1, Ts: first.UnixMilli()}}))
	live, err = svc.Repository.GetRun(ctx, "live")
	require.NoError(t, err)
	assert.Equal(t, 2, live.PassesStarted)
	assert.NotNil(t, live.EndedAt)
	assert.Equal(t, first, live.StartedAt.UTC())
}
