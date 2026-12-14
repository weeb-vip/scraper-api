package scrape_progress

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/scrape_progress"
	"github.com/weeb-vip/scraper-api/internal/logger"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// A row folded before passes were kept: its summary, redelivered, replaces
// the mark made from the row rather than counting twice.
func TestLegacySummaryRedeliveredReplacesTheRow(t *testing.T) {
	legacy := func() *repo.ScrapeRun {
		return &repo.ScrapeRun{Name: "r", StartedAt: ptr(t0), EndedAt: ptr(t0.Add(40 * time.Second)), LastEventAt: ptr(t0.Add(40 * time.Second)), LastSeq: 13, Deduped: 7}
	}
	for _, seq := range []int64{13, 12} {
		run := legacy()
		FoldRun(run, Event{Ev: EvRunSummary, Run: "r", Seq: seq, Ts: at(40), Deduped: 7})
		assert.Equal(t, 7, run.Deduped, "seq %d", seq)
		assert.Equal(t, 1, run.PassesEnded, "seq %d", seq)
		assert.Equal(t, t0.Add(40*time.Second), *run.EndedAt)
	}
}

// A row's run.expected stands against a stale one folded late, as its
// expected_seq made it.
func TestLegacyExpectedKeepsItsSeq(t *testing.T) {
	run := &repo.ScrapeRun{Name: "r", StartedAt: ptr(t0), LastEventAt: ptr(t0.Add(50 * time.Second)), LastSeq: 20, Expected: ptr(300), ExpectedMore: true, ExpectedSeq: 20}
	FoldRun(run, Event{Ev: EvRunExpected, Run: "r", Seq: 15, Ts: at(45), Expected: 100})
	assert.Equal(t, ptr(300), run.Expected, "an older estimate is stale")
	assert.True(t, run.ExpectedMore)
	FoldRun(run, Event{Ev: EvRunExpected, Run: "r", Seq: 21, Ts: at(51), Expected: 320})
	assert.Equal(t, ptr(320), run.Expected)
}

// Only a later run.started, or a restarted seq, reopens an ended run: not
// an event of the same process a millisecond after its summary.
func TestEndedIsNotReopenedByALateEvent(t *testing.T) {
	anime, _ := twoPasses()
	run, items := fold(anime)
	require.NotNil(t, run.EndedAt)
	FoldBatch(run, items, []Event{{Ev: EvItemFinished, Run: "r", Seq: 9, Ts: at(4) + 1, ID: "anilist:2", Attempt: 1, Outcome: "ok"}})
	require.NotNil(t, run.EndedAt, "a clock a millisecond off")
	assert.Equal(t, t0.Add(4*time.Second), *run.EndedAt)

	// A new process of an old scraper, its run.started lost: seq restarts.
	FoldBatch(run, items, []Event{{Ev: EvItemQueued, Run: "r", Seq: 2, Ts: at(6), ID: "anilist:30001", Kind: "anilist"}})
	assert.Nil(t, run.EndedAt)
}

// The summary, the live stream and an archived run agree on whether a run
// has ended.
func TestOneEnded(t *testing.T) {
	r, now := multiPassRun()
	r.run.EndedAt = r.run.LastEventAt
	r.run.Events = 70000
	svc := &ScrapeProgressService{Repository: r, now: func() time.Time { return now }}
	for _, c := range []struct {
		job   JobState
		ended bool
	}{
		{JobState{Running: true}, false},
		{JobState{}, true},
		{JobState{FinishedAt: ptr(now)}, true},
	} {
		sum, err := svc.Summary(context.Background(), "r", c.job)
		require.NoError(t, err)
		changes, err := svc.Changes(context.Background(), "r", 0, 10, c.job)
		require.NoError(t, err)
		assert.Equal(t, c.ended, !sum.Live, "%+v", c.job)
		assert.Equal(t, c.ended, changes.Ended, "%+v", c.job)
		ended, _ := Ended(r.run, c.job)
		assert.Equal(t, c.ended, ended)
	}

	// No summary: only the Job ends it, at the last event.
	r.run.EndedAt = nil
	ended, at := Ended(r.run, JobState{FinishedAt: ptr(now)})
	assert.True(t, ended)
	assert.Equal(t, r.run.LastEventAt.UTC(), *at)
	ended, _ = Ended(r.run, JobState{})
	assert.False(t, ended)
}

func TestSummaryStartWithoutStartOrJob(t *testing.T) {
	r, now := multiPassRun()
	r.run.StartedAt = nil
	svc := &ScrapeProgressService{Repository: r, now: func() time.Time { return now }}
	sum, err := svc.Summary(context.Background(), "r", JobState{Running: true})
	require.NoError(t, err)
	assert.Equal(t, r.run.LastEventAt.UTC(), *sum.StartedAt, "not the zero time")
}

func TestUnreadablePassesAreLogged(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	ctx := logger.WithCtx(context.Background(), zap.New(core))
	run := &repo.ScrapeRun{Name: "r", Passes: ptr("{nope"), EndedAt: ptr(t0), LastEventAt: ptr(t0), LastSeq: 3, Deduped: 2}
	FoldBatchCtx(ctx, run, map[string]*repo.ScrapeRunItem{}, []Event{{Ev: EvItemQueued, Run: "r", Seq: 4, Ts: at(0), ID: "a:1"}})
	require.Equal(t, 1, logs.Len())
	assert.Contains(t, logs.All()[0].Message, "scrape_run.passes")
	assert.Equal(t, 2, run.Deduped, "it folds on from the row")
}

// The live stream pages by the run's event count: a second pass of an old
// scraper, its seqs below the first's, still streams.
func TestChangedFollowsTheEventCount(t *testing.T) {
	anime, manga := twoPasses()
	run, items := fold(anime)
	cursor := run.Events
	FoldBatch(run, items, manga[:3])
	m := items["anilist:30001"]
	assert.Greater(t, m.Changed, cursor)
	assert.Less(t, m.LastSeq, run.LastSeq, "its seq alone would look old")
	before := items["anilist:1"].Changed
	FoldBatch(run, items, anime[:4])
	assert.Equal(t, before, items["anilist:1"].Changed, "a redelivery that changes nothing is not news")
}
