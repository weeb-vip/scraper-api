package scrape_progress

import (
	"fmt"
	"math"
	"sort"
	"time"

	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/scrape_progress"
	"github.com/weeb-vip/scraper-api/internal/services/scrape_jobs"
)

// Counts is how many of a run's items are in each state.
type Counts struct {
	Queued   int `json:"queued"`
	Running  int `json:"running"`
	Retrying int `json:"retrying"`
	OK       int `json:"ok"`
	Partial  int `json:"partial"`
	Failed   int `json:"failed"`
	// Known is every item the run has queued so far. It grows as pages
	// queue follow-ups, so it is a floor on the run's size, not its size.
	Known int `json:"known"`
	// Finished is done (ok + partial) and failed: every item that will not
	// run again.
	Finished int `json:"finished"`
	// Done is ok + partial.
	Done int `json:"done"`
}

// Add counts n items in state.
func (c *Counts) Add(state string, n int) {
	switch state {
	case repo.StateQueued:
		c.Queued += n
	case repo.StateRunning:
		c.Running += n
	case repo.StateRetrying:
		c.Retrying += n
	case repo.StateOK:
		c.OK += n
	case repo.StatePartial:
		c.Partial += n
	case repo.StateFailed:
		c.Failed += n
	}
	c.Known += n
	c.Done = c.OK + c.Partial
	c.Finished = c.Done + c.Failed
}

// Point is one step of the known-against-finished chart.
type Point struct {
	T        time.Time `json:"t"`
	Known    int       `json:"known"`
	Finished int       `json:"finished"`
	Failed   int       `json:"failed"`
}

// maxPoints keeps the chart's series small whatever the run's length.
const maxPoints = 120

// SeriesStep picks a bucket width that gives at most maxPoints buckets over
// span, in whole seconds, rounded up to a readable step.
func SeriesStep(span time.Duration) int {
	steps := []int{5, 10, 15, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200, 21600}
	secs := span.Seconds()
	for _, s := range steps {
		if secs/float64(s) <= maxPoints {
			return s
		}
	}
	return int(math.Ceil(secs / maxPoints))
}

// BuildSeries turns per-bucket counts into running totals: how many items
// were known, finished and failed by the end of each bucket from start to
// end. Bucket b covers [start + b*step, start + (b+1)*step).
func BuildSeries(start, end time.Time, step int, buckets []repo.Bucket) []Point {
	if step < 1 || end.Before(start) {
		return nil
	}
	sort.Slice(buckets, func(i, j int) bool { return buckets[i].B < buckets[j].B })
	last := int(end.Sub(start).Seconds()) / step
	points := []Point{{T: start}}
	var known, finished, failed int
	i := 0
	// Anything stamped before start (clock skew) counts from the beginning.
	for i < len(buckets) && buckets[i].B < 0 {
		known += buckets[i].Queued
		finished += buckets[i].Finished
		failed += buckets[i].Failed
		i++
	}
	points[0].Known, points[0].Finished, points[0].Failed = known, finished, failed
	for b := 0; b <= last; b++ {
		for i < len(buckets) && buckets[i].B == b {
			known += buckets[i].Queued
			finished += buckets[i].Finished
			failed += buckets[i].Failed
			i++
		}
		t := start.Add(time.Duration((b+1)*step) * time.Second)
		if t.After(end) {
			t = end
		}
		points = append(points, Point{T: t, Known: known, Finished: finished, Failed: failed})
	}
	// Late stragglers (clock skew past end) land on the last point.
	for ; i < len(buckets); i++ {
		points[len(points)-1].Known += buckets[i].Queued
		points[len(points)-1].Finished += buckets[i].Finished
		points[len(points)-1].Failed += buckets[i].Failed
	}
	return points
}

// Window is what happened in the last WindowSeconds of a run.
type Window struct {
	Seconds  int `json:"seconds"`
	Queued   int `json:"queued"`
	Finished int `json:"finished"`
}

// WindowLength is the window the throughput and the list's growth are
// measured over.
const WindowLength = 2 * time.Minute

// growthThreshold: a list that grew by more than this share of itself in the
// window is still being discovered, and an ETA from it would mislead.
const growthThreshold = 0.05

// ETA states.
const (
	EtaFinished = "finished"
	EtaNotYet   = "not_yet"
	EtaEstimate = "estimate"
	EtaUnknown  = "unknown"
)

// Eta is when the run should finish, or why that cannot be said yet.
type Eta struct {
	State string `json:"state"`
	// Seconds to finish what is known now, at the current rate. With
	// not_yet it is a floor: the list is still growing.
	Seconds *int `json:"seconds,omitempty"`
	// Growing: the list grew by more than 5% in the window.
	Growing bool `json:"growing"`
	// Note says, in a few words, what the estimate rests on.
	Note string `json:"note"`
}

// Throughput is items finished per minute over the window, or over the run
// so far when it is younger than the window.
func Throughput(w Window, elapsed time.Duration) float64 {
	span := time.Duration(w.Seconds) * time.Second
	if elapsed < span {
		span = elapsed
	}
	if span <= 0 {
		return 0
	}
	return float64(w.Finished) / span.Minutes()
}

// Estimate works out the ETA the way the run page explains it: "Not yet"
// while the list is still growing quickly, otherwise what is left at the
// current rate.
func Estimate(c Counts, w Window, rate float64, ended bool, took time.Duration) Eta {
	if ended {
		return Eta{State: EtaFinished, Note: "took " + humanDuration(took)}
	}
	growing := c.Known > 0 && float64(w.Queued) > float64(c.Known)*growthThreshold
	remaining := c.Known - c.Finished
	if rate <= 0 {
		note := "no items finished yet"
		if c.Finished > 0 {
			note = "nothing finished in the last 2 min"
		}
		return Eta{State: EtaUnknown, Growing: growing, Note: note}
	}
	secs := int(math.Ceil(float64(remaining) / rate * 60))
	if growing {
		return Eta{
			State:   EtaNotYet,
			Seconds: &secs,
			Growing: true,
			Note:    fmt.Sprintf("list grew %d in 2 min · ≥ %s for what is known", w.Queued, humanDuration(time.Duration(secs)*time.Second)),
		}
	}
	return Eta{
		State:   EtaEstimate,
		Seconds: &secs,
		Note:    fmt.Sprintf("list stable for 2 min · at %d/min", int(math.Round(rate))),
	}
}

func humanDuration(d time.Duration) string {
	s := int(d.Round(time.Second).Seconds())
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm %ds", s/60, s%60)
	default:
		return fmt.Sprintf("%dh %dm", s/3600, (s/60)%60)
	}
}

// OutcomeOf is what a run achieved, from the Job's status and its items. The
// scraper exits 0 however many items failed inside it, so "succeeded" alone
// says little.
func OutcomeOf(status scrape_jobs.Status, stored string, c Counts) (scrape_jobs.Outcome, string) {
	if stored == string(scrape_jobs.OutcomeCancelled) {
		return scrape_jobs.OutcomeCancelled, fmt.Sprintf("Cancelled · %d of %d items finished", c.Finished, c.Known)
	}
	switch status {
	case scrape_jobs.StatusFailed:
		if c.Known == 0 {
			return scrape_jobs.OutcomeFailed, "Failed"
		}
		return scrape_jobs.OutcomeFailed, fmt.Sprintf("Failed · %d of %d items finished", c.Finished, c.Known)
	case scrape_jobs.StatusSucceeded:
		if c.Failed > 0 {
			return scrape_jobs.OutcomeSucceededWithFailures, fmt.Sprintf("Succeeded with %d failed", c.Failed)
		}
		return scrape_jobs.OutcomeSucceeded, "Succeeded"
	}
	return "", ""
}
