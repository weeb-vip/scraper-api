package scrape_progress

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/scrape_progress"
	"github.com/weeb-vip/scraper-api/internal/services/scrape_jobs"
)

func TestRunMetaFollowsARelabelledRun(t *testing.T) {
	created := time.Date(2026, 12, 13, 1, 0, 0, 0, time.UTC)
	// What an older scraper-api recorded for a kubectl run of a CronJob.
	stored := repo.ScrapeRun{
		Name: "anime-scraper-anilist-all-20261213", Kind: "cronjob",
		Summary: "Scheduled run of anime-scraper-anilist-sync", CronJob: "anime-scraper-anilist-sync",
		Scheduled: true, CreatedAt: created,
	}
	run := scrape_jobs.Run{
		Name: stored.Name, Kind: "cronjob", CronJob: stored.CronJob,
		Summary: "Manual run of anime-scraper-anilist-sync", TriggeredBy: "kubectl",
		Scheduled: false, ReportsProgress: false, CreatedAt: created,
	}
	meta := metaOf(run)
	assert.False(t, meta.Scheduled)
	if assert.NotNil(t, meta.ReportsProgress, "metaOf always says") {
		assert.False(t, *meta.ReportsProgress)
	}
	assert.Equal(t, "kubectl", meta.TriggeredBy)
	assert.True(t, metaChanged(stored, meta))
	assert.False(t, metaChanged(meta, meta))

	// Scheduled alone is enough to rewrite the row.
	onlyScheduled := stored
	onlyScheduled.Scheduled = false
	assert.True(t, metaChanged(stored, onlyScheduled))
}

func TestProgressChanged(t *testing.T) {
	assert.True(t, progressChanged(nil, ptr(false)), "unknown to known")
	assert.True(t, progressChanged(ptr(true), ptr(false)))
	assert.False(t, progressChanged(ptr(false), ptr(false)))
	assert.False(t, progressChanged(ptr(false), nil), "nil says nothing")
	assert.False(t, progressChanged(nil, nil))
}

func TestArchivedRunKeepsTheLabels(t *testing.T) {
	svc := &ScrapeProgressService{now: time.Now}
	rec := repo.ScrapeRun{
		Name: "anime-scraper-anilist-all-20261213", Kind: "cronjob",
		Summary: "Manual run of anime-scraper-anilist-sync", TriggeredBy: "kubectl",
		Scheduled: false, ReportsProgress: ptr(false), Status: "succeeded",
	}
	run := svc.archivedRun(rec, nil)
	assert.True(t, run.Archived)
	assert.False(t, run.Scheduled)
	assert.False(t, run.ReportsProgress)
	assert.Equal(t, "kubectl", run.TriggeredBy)
	assert.Equal(t, "Manual run of anime-scraper-anilist-sync", run.Summary)

	rec.ReportsProgress = ptr(true)
	assert.True(t, svc.archivedRun(rec, nil).ReportsProgress)
	rec.ReportsProgress = nil
	assert.True(t, svc.archivedRun(rec, nil).ReportsProgress, "unknown reads as reporting")
}
