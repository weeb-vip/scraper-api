package scrape_progress

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/weeb-vip/scraper-api/internal/db"
	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/scrape_progress"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Times the run page's queries against a big seeded run. Set
// SCRAPE_PROGRESS_BENCH_DSN to a database already migrated and seeded, and
// SCRAPE_PROGRESS_BENCH_RUNS to the runs to time (comma-separated).
func TestScaleTimings(t *testing.T) {
	dsn := os.Getenv("SCRAPE_PROGRESS_BENCH_DSN")
	if dsn == "" {
		t.Skip("SCRAPE_PROGRESS_BENCH_DSN not set")
	}
	gdb, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	svc := NewScrapeProgressService(repo.NewScrapeProgressRepository(&db.DB{DB: gdb})).(*ScrapeProgressService)
	ctx := context.Background()
	timeIt := func(label string, fn func() error) {
		best := time.Hour
		for i := 0; i < 3; i++ {
			start := time.Now()
			require.NoError(t, fn(), label)
			best = min(best, time.Since(start))
		}
		t.Logf("%-40s %8.1fms", label, float64(best.Microseconds())/1000)
	}
	for _, run := range strings.Split(os.Getenv("SCRAPE_PROGRESS_BENCH_RUNS"), ",") {
		for _, sort := range []string{"problems", "queue", "recent", "az", "active", "finished", "slowest"} {
			if !validSort(sort) {
				continue
			}
			timeIt(run+" root sort="+sort, func() error {
				_, err := svc.Items(ctx, run, ItemsRequest{HasParent: true, Parent: "root", Sort: sort, Limit: 50})
				return err
			})
		}
		timeIt(run+" root sort=queue page 400", func() error {
			_, err := svc.Items(ctx, run, ItemsRequest{HasParent: true, Parent: "root", Sort: "queue", Limit: 50, Cursor: "20000"})
			return err
		})
		timeIt(run+" flat sort=recent", func() error {
			_, err := svc.Items(ctx, run, ItemsRequest{Sort: "recent", Limit: 50})
			return err
		})
		timeIt(run+" flat state=failed", func() error {
			_, err := svc.Items(ctx, run, ItemsRequest{State: "failed", Limit: 50})
			return err
		})
		timeIt(run+" root state=problems", func() error {
			_, err := svc.Items(ctx, run, ItemsRequest{HasParent: true, Parent: "root", State: "problems", Limit: 50})
			return err
		})
		timeIt(run+" root q=title number 77", func() error {
			_, err := svc.Items(ctx, run, ItemsRequest{HasParent: true, Parent: "root", Q: "title number 77", Limit: 50})
			return err
		})
		timeIt(run+" children of manga:61", func() error {
			_, err := svc.Items(ctx, run, ItemsRequest{HasParent: true, Parent: "manga:61", Limit: 50})
			return err
		})
		timeIt(run+" item detail", func() error {
			_, err := svc.Item(ctx, run, "manga:61")
			return err
		})
		timeIt(run+" summary", func() error {
			_, err := svc.Summary(ctx, run, JobState{})
			return err
		})
		timeIt(run+" changes (sse)", func() error {
			r, err := svc.Repository.GetRun(ctx, run)
			if err != nil {
				return err
			}
			_, err = svc.Changes(ctx, run, r.Events-100, 300, JobState{})
			return err
		})
	}
}

// burst is a manga run's startup: n items queued at once, then the first
// 5000 started and finished, every other one queueing a cast list with
// three characters below it.
func burst(run string, n int) []Event {
	seq := int64(0)
	ev := func(e Event) Event {
		seq++
		e.Run, e.Seq, e.Ts = run, seq, t0.UnixMilli()+seq
		return e
	}
	out := []Event{ev(Event{Ev: EvRunStarted, Workers: 8})}
	for i := 1; i <= n; i++ {
		out = append(out, ev(Event{Ev: EvItemQueued, ID: fmt.Sprintf("manga:%d", i), Kind: "manga", Label: fmt.Sprintf("Manga %d", i),
			URL: fmt.Sprintf("https://myanimelist.net/manga/%d", i), MaxAttempts: 4, Data: json.RawMessage(fmt.Sprintf(`{"url":"https://myanimelist.net/manga/%d","type":"manga"}`, i))}))
	}
	for i := 1; i <= 5000; i++ {
		id := fmt.Sprintf("manga:%d", i)
		out = append(out, ev(Event{Ev: EvItemStarted, ID: id, Worker: i % 8, Attempt: 1}))
		if i%2 == 0 {
			cast := fmt.Sprintf("manga_cast:%d", i)
			out = append(out, ev(Event{Ev: EvItemQueued, ID: cast, Kind: "manga_cast", Parent: sp(id), MaxAttempts: 4}))
			for c := 1; c <= 3; c++ {
				out = append(out, ev(Event{Ev: EvItemQueued, ID: fmt.Sprintf("character:%d_%d", i, c), Kind: "character", Parent: sp(cast), MaxAttempts: 4}))
			}
			if i%20 == 0 {
				out = append(out, ev(Event{Ev: EvItemFailed, ID: fmt.Sprintf("character:%d_1", i), Attempt: 4, Error: "gone"}))
			}
		}
		if i%50 == 0 {
			out = append(out, ev(Event{Ev: EvItemFailed, ID: id, Attempt: 1, WillRetry: true, Error: "Timeout", ErrorClass: "timeout", Ms: 30000}))
		} else {
			out = append(out, ev(Event{Ev: EvItemFinished, ID: id, Attempt: 1, Outcome: "ok", Ms: 1500}))
		}
	}
	return out
}

// Times folding a burst through Apply, batch by batch as the consumer would.
// Needs SCRAPE_PROGRESS_TEST_DSN and SCRAPE_PROGRESS_BENCH_FOLD=<items>.
func TestFoldThroughput(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("SCRAPE_PROGRESS_BENCH_FOLD"))
	if n == 0 {
		t.Skip("SCRAPE_PROGRESS_BENCH_FOLD not set")
	}
	for _, batch := range []int{250, 1000} {
		var svc *ScrapeProgressService
		var gdb *gorm.DB
		if dsn := os.Getenv("SCRAPE_PROGRESS_BENCH_DSN"); dsn != "" {
			// Into a database with other runs in it, as in production.
			var err error
			gdb, err = gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
			require.NoError(t, err)
			require.NoError(t, gdb.Exec(`DELETE FROM scrape_run WHERE name = 'scrape-manga-burst'`).Error)
			svc = NewScrapeProgressService(repo.NewScrapeProgressRepository(&db.DB{DB: gdb})).(*ScrapeProgressService)
		} else {
			svc, gdb = testService(t)
		}
		events := burst("scrape-manga-burst", n)
		ctx := context.Background()
		start := time.Now()
		for i := 0; i < len(events); i += batch {
			require.NoError(t, svc.Apply(ctx, events[i:min(i+batch, len(events))]))
		}
		took := time.Since(start)
		t.Logf("batch %4d: %d events in %s = %.0f events/s", batch, len(events), took.Round(time.Millisecond), float64(len(events))/took.Seconds())
		checkCounters(t, gdb, "scrape-manga-burst")
	}
}
