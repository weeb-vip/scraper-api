package scrape_progress

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/scrape_progress"
)

// summaryRepo answers what Summary asks; the rest is not called.
type summaryRepo struct {
	repo.ScrapeProgressRepositoryImpl
	run         *repo.ScrapeRun
	counts      []repo.StateCount
	bucketStart time.Time
	step        int
	windowSince time.Time
	queued      int
	finished    int
}

func (r *summaryRepo) GetRun(context.Context, string) (*repo.ScrapeRun, error) { return r.run, nil }
func (r *summaryRepo) StateCounts(context.Context, []string) ([]repo.StateCount, error) {
	return r.counts, nil
}
func (r *summaryRepo) Buckets(_ context.Context, _ string, start time.Time, step int) ([]repo.Bucket, error) {
	r.bucketStart, r.step = start, step
	return nil, nil
}
func (r *summaryRepo) WindowCounts(_ context.Context, _ string, since time.Time) (int, int, error) {
	r.windowSince = since
	return r.queued, r.finished, nil
}

// The live AniList run: the anime pass (an hour and a quarter) ended, its
// summary still on the row, and the manga pass is half an hour in.
func multiPassRun() (*summaryRepo, time.Time) {
	start := t0
	now := start.Add(107 * time.Minute)
	r := &summaryRepo{
		run: &repo.ScrapeRun{
			Name: "r", StartedAt: &start, LastEventAt: ptr(now.Add(-time.Second)),
			EndedAt: ptr(start.Add(78 * time.Minute)), LastSeq: 68285, Workers: 1,
			PassesStarted: 2, PassesEnded: 1,
		},
		counts:   []repo.StateCount{{RunName: "r", Kind: "anilist", State: repo.StateOK, N: 26178}, {RunName: "r", Kind: "anilist", State: repo.StateRunning, N: 2}, {RunName: "r", Kind: "anilist", State: repo.StateQueued, N: 1000}},
		queued:   250,
		finished: 240,
	}
	return r, now
}

func TestSummaryOfARunningMultiPassRun(t *testing.T) {
	r, now := multiPassRun()
	svc := &ScrapeProgressService{Repository: r, now: func() time.Time { return now }}
	sum, err := svc.Summary(context.Background(), "r", JobState{Running: true, CreatedAt: t0.Add(-10 * time.Second)})
	require.NoError(t, err)

	assert.True(t, sum.Live, "the Job runs: so does the run, whatever a pass's summary said")
	assert.Nil(t, sum.EndedAt)
	assert.NotEqual(t, EtaFinished, sum.Eta.State)
	assert.Equal(t, EtaEstimate, sum.Eta.State)
	assert.Equal(t, t0, *sum.StartedAt)
	assert.Equal(t, t0, r.bucketStart, "the chart runs from the first pass's start")
	assert.Equal(t, now, sum.Series[len(sum.Series)-1].T, "to now")
	assert.Greater(t, len(sum.Series), 100)
	assert.Equal(t, now.Add(-WindowLength), r.windowSince, "the rate is the last two minutes'")
	assert.InDelta(t, 120, sum.ThroughputPerMin, 0.01)
	assert.Equal(t, 2, sum.PassesStarted)
	assert.Equal(t, 1, sum.PassesEnded)
}

func TestSummaryOfAFinishedMultiPassRun(t *testing.T) {
	r, now := multiPassRun()
	r.run.EndedAt = r.run.LastEventAt
	svc := &ScrapeProgressService{Repository: r, now: func() time.Time { return now.Add(time.Hour) }}
	sum, err := svc.Summary(context.Background(), "r", JobState{FinishedAt: ptr(now)})
	require.NoError(t, err)
	assert.False(t, sum.Live)
	assert.Equal(t, EtaFinished, sum.Eta.State)
	assert.Equal(t, "took 1h 46m", sum.Eta.Note)
	assert.Equal(t, r.run.LastEventAt.UTC(), *sum.EndedAt)
}

// A run whose summary came but whose Job has not been seen to finish (it
// is between passes, or Kubernetes has not caught up): not finished yet.
func TestSummaryWaitsForTheJob(t *testing.T) {
	r, now := multiPassRun()
	r.run.EndedAt = r.run.LastEventAt
	svc := &ScrapeProgressService{Repository: r, now: func() time.Time { return now }}
	sum, err := svc.Summary(context.Background(), "r", JobState{Running: true})
	require.NoError(t, err)
	assert.True(t, sum.Live)
	assert.NotEqual(t, EtaFinished, sum.Eta.State)

	// Without a Job to ask (pending is still running), the events decide.
	sum, err = svc.Summary(context.Background(), "r", JobState{})
	require.NoError(t, err)
	assert.Equal(t, EtaFinished, sum.Eta.State)
}

func TestSummaryStartsAtTheJobWithoutAStart(t *testing.T) {
	r, now := multiPassRun()
	r.run.StartedAt = nil
	created := t0.Add(-time.Minute)
	svc := &ScrapeProgressService{Repository: r, now: func() time.Time { return now }}
	sum, err := svc.Summary(context.Background(), "r", JobState{Running: true, CreatedAt: created})
	require.NoError(t, err)
	assert.Equal(t, created, *sum.StartedAt)
	assert.Equal(t, created, r.bucketStart)
}

func (r *summaryRepo) ItemsSince(context.Context, string, int64, int) ([]repo.ItemRow, error) {
	return nil, nil
}
