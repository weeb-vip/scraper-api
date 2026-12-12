package scrape_progress

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/scrape_progress"
	"github.com/weeb-vip/scraper-api/internal/services/scrape_jobs"
)

func TestSeriesStepKeepsTheChartSmall(t *testing.T) {
	assert.Equal(t, 5, SeriesStep(5*time.Minute))
	assert.Equal(t, 60, SeriesStep(90*time.Minute))
	assert.Equal(t, 300, SeriesStep(8*time.Hour))
	assert.LessOrEqual(t, (72*time.Hour).Seconds()/float64(SeriesStep(72*time.Hour)), float64(maxPoints))
}

func TestBuildSeriesIsCumulative(t *testing.T) {
	end := t0.Add(35 * time.Second)
	points := BuildSeries(t0, end, 10, []repo.Bucket{
		{B: 0, Queued: 1},
		{B: 1, Queued: 64, Finished: 1},
		{B: 3, Queued: 10, Finished: 5, Failed: 2},
	})
	assert.Equal(t, []Point{
		{T: t0, Known: 0},
		{T: t0.Add(10 * time.Second), Known: 1},
		{T: t0.Add(20 * time.Second), Known: 65, Finished: 1},
		{T: t0.Add(30 * time.Second), Known: 65, Finished: 1},
		{T: end, Known: 75, Finished: 6, Failed: 2},
	}, points)
}

func TestBuildSeriesToleratesClockSkew(t *testing.T) {
	points := BuildSeries(t0, t0.Add(10*time.Second), 10, []repo.Bucket{{B: -1, Queued: 1}, {B: 5, Queued: 2}})
	assert.Equal(t, 1, points[0].Known)
	assert.Equal(t, 3, points[len(points)-1].Known)
}

func counts(known, finished, failed int) Counts {
	c := Counts{}
	c.Add(repo.StateOK, finished-failed)
	c.Add(repo.StateFailed, failed)
	c.Add(repo.StateQueued, known-finished)
	return c
}

func TestEstimate(t *testing.T) {
	// 339 known, 79 finished, 174 queued in the last 2 minutes at 14/min:
	// the list is still growing, so "not yet", with a floor.
	eta := Estimate(counts(339, 79, 0), Window{Seconds: 120, Queued: 174, Finished: 28}, 14, false, 7*time.Minute)
	assert.Equal(t, EtaNotYet, eta.State)
	assert.True(t, eta.Growing)
	assert.Equal(t, 1115, *eta.Seconds)
	assert.Contains(t, eta.Note, "list grew 174 in 2 min")

	// Stable list: an estimate.
	eta = Estimate(counts(1000, 900, 3), Window{Seconds: 120, Queued: 10, Finished: 40}, 20, false, time.Hour)
	assert.Equal(t, EtaEstimate, eta.State)
	assert.Equal(t, 300, *eta.Seconds)
	assert.Equal(t, "list stable for 2 min · at 20/min", eta.Note)

	eta = Estimate(counts(1, 0, 0), Window{Seconds: 120, Queued: 1}, 0, false, 5*time.Second)
	assert.Equal(t, EtaUnknown, eta.State)
	assert.Equal(t, "no items finished yet", eta.Note)

	eta = Estimate(counts(10, 10, 0), Window{}, 0, true, 3725*time.Second)
	assert.Equal(t, EtaFinished, eta.State)
	assert.Equal(t, "took 1h 2m", eta.Note)
}

func TestThroughputOverAYoungRun(t *testing.T) {
	assert.InDelta(t, 30.0, Throughput(Window{Seconds: 120, Finished: 30}, 60*time.Second), 0.001)
	assert.InDelta(t, 15.0, Throughput(Window{Seconds: 120, Finished: 30}, 10*time.Minute), 0.001)
	assert.Equal(t, 0.0, Throughput(Window{Seconds: 120}, 0))
}

func TestOutcomeSaysWhatTheJobStatusCannot(t *testing.T) {
	o, text := OutcomeOf(scrape_jobs.StatusSucceeded, "", counts(100, 100, 6))
	assert.Equal(t, scrape_jobs.OutcomeSucceededWithFailures, o)
	assert.Equal(t, "Succeeded with 6 failed", text)

	o, _ = OutcomeOf(scrape_jobs.StatusSucceeded, "", counts(100, 100, 0))
	assert.Equal(t, scrape_jobs.OutcomeSucceeded, o)

	o, text = OutcomeOf(scrape_jobs.StatusFailed, "", counts(100, 40, 1))
	assert.Equal(t, scrape_jobs.OutcomeFailed, o)
	assert.Equal(t, "Failed · 40 of 100 items finished", text)

	o, _ = OutcomeOf(scrape_jobs.StatusCancelled, "cancelled", counts(100, 40, 1))
	assert.Equal(t, scrape_jobs.OutcomeCancelled, o)

	o, _ = OutcomeOf(scrape_jobs.StatusRunning, "", counts(100, 40, 1))
	assert.Equal(t, scrape_jobs.Outcome(""), o)
}
