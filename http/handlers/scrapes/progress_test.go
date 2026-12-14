package scrapes

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/weeb-vip/scraper-api/internal/services/scrape_jobs"
	"github.com/weeb-vip/scraper-api/internal/services/scrape_progress"
)

// stubProgress is a ScrapeProgressServiceImpl with canned answers.
type stubProgress struct {
	mu          sync.Mutex
	itemsReq    scrape_progress.ItemsRequest
	summaryJob  scrape_progress.JobState
	changesJob  []scrape_progress.JobState
	plan        scrape_progress.RetryPlan
	changes     []scrape_progress.Changes
	cancelled   string
	decorated   []string
	archived    []scrape_jobs.Run
	archivedRun *scrape_jobs.Run
}

func (s *stubProgress) Apply(context.Context, []scrape_progress.Event) error { return nil }
func (s *stubProgress) Summary(_ context.Context, name string, job scrape_progress.JobState) (*scrape_progress.Summary, error) {
	s.summaryJob = job
	return &scrape_progress.Summary{Run: name, HasEvents: true, Live: job.FinishedAt == nil, Counts: scrape_progress.Counts{Known: 3}}, nil
}
func (s *stubProgress) Items(_ context.Context, _ string, req scrape_progress.ItemsRequest) (*scrape_progress.ItemsPage, error) {
	s.itemsReq = req
	if req.State == "bogus" {
		return nil, scrape_progress.ErrInvalid
	}
	return &scrape_progress.ItemsPage{Items: []scrape_progress.ItemView{{ID: "anime:1", Kind: "anime", State: "ok"}}, Total: 1}, nil
}
func (s *stubProgress) Item(_ context.Context, _, id string) (*scrape_progress.ItemDetail, error) {
	if id != "anime:1" {
		return nil, scrape_progress.ErrNotFound
	}
	return &scrape_progress.ItemDetail{Item: scrape_progress.ItemView{ID: id}}, nil
}
func (s *stubProgress) Changes(_ context.Context, _ string, since int64, _ int, job scrape_progress.JobState) (*scrape_progress.Changes, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.changesJob = append(s.changesJob, job)
	if len(s.changes) == 0 {
		return &scrape_progress.Changes{Cursor: since}, nil
	}
	c := s.changes[0]
	s.changes = s.changes[1:]
	return &c, nil
}
func (s *stubProgress) Decorate(_ context.Context, runs []scrape_jobs.Run) error {
	for i := range runs {
		s.decorated = append(s.decorated, runs[i].Name)
		runs[i].Progress = &scrape_jobs.RunProgress{Known: 10, Done: 7, Failed: 1}
	}
	return nil
}
func (s *stubProgress) Archived(context.Context, []string, time.Time, int) ([]scrape_jobs.Run, error) {
	return s.archived, nil
}
func (s *stubProgress) ArchivedRun(context.Context, string) (*scrape_jobs.Run, error) {
	if s.archivedRun == nil {
		return nil, scrape_progress.ErrNotFound
	}
	return s.archivedRun, nil
}
func (s *stubProgress) MarkCancelled(_ context.Context, name string) error {
	s.cancelled = name
	return nil
}
func (s *stubProgress) PlanRetry(context.Context, string, []string) (*scrape_progress.RetryPlan, error) {
	p := s.plan
	return &p, nil
}
func (s *stubProgress) Prune(context.Context, time.Duration) (int64, error) { return 0, nil }

type listService struct {
	stubService
	runs []scrape_jobs.Run
}

func (l *listService) List(context.Context, int) ([]scrape_jobs.Run, error) { return l.runs, nil }

func TestProgressRoutesAre404WhenOff(t *testing.T) {
	for _, path := range []string{"/r/summary", "/r/items", "/r/items/anime:1"} {
		rec := do(t, Router(&stubService{}, nil), "GET", path, "")
		assert.Equal(t, http.StatusNotFound, rec.Code, path)
	}
	rec := do(t, Router(&stubService{}, nil), "POST", "/r/retry", "")
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestListAddsProgressAndArchivedRuns(t *testing.T) {
	now := time.Now()
	svc := &listService{runs: []scrape_jobs.Run{{Name: "new", CreatedAt: now}}}
	progress := &stubProgress{archived: []scrape_jobs.Run{{Name: "old", CreatedAt: now.Add(-72 * time.Hour), Archived: true}}}
	rec := do(t, Router(svc, progress), "GET", "/", "")
	require.Equal(t, http.StatusOK, rec.Code)
	var body struct{ Runs []scrape_jobs.Run }
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Runs, 2)
	assert.Equal(t, "new", body.Runs[0].Name)
	assert.Equal(t, 10, body.Runs[0].Progress.Known)
	assert.True(t, body.Runs[1].Archived)
}

func TestGetFallsBackToTheArchive(t *testing.T) {
	progress := &stubProgress{archivedRun: &scrape_jobs.Run{Name: "old", Status: scrape_jobs.StatusSucceeded, Archived: true}}
	rec := do(t, Router(&stubService{getErr: scrape_jobs.ErrNotFound}, progress), "GET", "/old", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"archived":true`)

	rec = do(t, Router(&stubService{getErr: scrape_jobs.ErrNotFound}, &stubProgress{}), "GET", "/gone", "")
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestSummaryPassesTheRunsEnd(t *testing.T) {
	progress := &stubProgress{}
	rec := do(t, Router(&stubService{}, progress), "GET", "/r/summary", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Nil(t, progress.summaryJob.FinishedAt, "a running run has no end")
	assert.True(t, progress.summaryJob.Running, "and says so, so a pass's run.summary does not end it")
	assert.Contains(t, rec.Body.String(), `"live":true`)
}

func TestSummaryOfAnArchivedRunEnds(t *testing.T) {
	created := time.Date(2026, 12, 14, 3, 18, 18, 0, time.UTC)
	progress := &stubProgress{archivedRun: &scrape_jobs.Run{Name: "gone", Archived: true, Status: scrape_jobs.StatusUnknown, CreatedAt: created}}
	rec := do(t, Router(&stubService{getErr: scrape_jobs.ErrNotFound}, progress), "GET", "/gone/summary", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.False(t, progress.summaryJob.Running)
	assert.Equal(t, &created, progress.summaryJob.FinishedAt, "a Job gone without an end is not coming back")
	assert.Equal(t, created, progress.summaryJob.CreatedAt)
}

func TestItemsParsesTheQuery(t *testing.T) {
	progress := &stubProgress{}
	rec := do(t, Router(&stubService{}, progress), "GET", "/r/items?kind=anime&state=problems&q=bebop&parent=root&sort=az&cursor=50&limit=25", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, scrape_progress.ItemsRequest{Kind: "anime", State: "problems", Q: "bebop", Parent: "root", HasParent: true, Sort: "az", Cursor: "50", Limit: 25}, progress.itemsReq)

	do(t, Router(&stubService{}, progress), "GET", "/r/items", "")
	assert.False(t, progress.itemsReq.HasParent, "no parent: a flat list")

	rec = do(t, Router(&stubService{}, progress), "GET", "/r/items?state=bogus", "")
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	rec = do(t, Router(&stubService{}, progress), "GET", "/r/items/anime:1", "")
	assert.Equal(t, http.StatusOK, rec.Code)
	rec = do(t, Router(&stubService{}, progress), "GET", "/r/items/anime%3A1", "")
	assert.Equal(t, http.StatusOK, rec.Code, "the panel percent-encodes the colon")
	rec = do(t, Router(&stubService{}, progress), "GET", "/r/items/nope", "")
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestRetryDryRunStartsNothing(t *testing.T) {
	svc := &stubService{}
	progress := &stubProgress{plan: scrape_progress.RetryPlan{Retrying: 2, Mode: "items", Description: "Re-runs 2 voice actors"}}
	rec := do(t, Router(svc, progress), "POST", "/r/retry", `{"dryRun":true}`)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"description":"Re-runs 2 voice actors"`)
	assert.Equal(t, scrape_jobs.Kind(""), svc.triggered.Kind)
}

func TestRetryStartsTheRunTheyPlanned(t *testing.T) {
	svc := &stubService{}
	progress := &stubProgress{plan: scrape_progress.RetryPlan{
		Retrying: 1,
		Request:  scrape_jobs.TriggerRequest{Kind: scrape_jobs.KindItems, Items: []string{"https://myanimelist.net/people/1"}, RetryOf: "r"},
	}}
	rec := do(t, Router(svc, progress), "POST", "/r/retry", `{"force":true}`, "X-Forwarded-Email", "me@weeb.vip")
	require.Equal(t, http.StatusCreated, rec.Code)
	assert.Equal(t, scrape_jobs.KindItems, svc.triggered.Kind)
	assert.True(t, svc.triggered.Force)
	assert.Equal(t, "me@weeb.vip", svc.by)
	assert.Contains(t, progress.decorated, "scrape-manga-1", "the new run is recorded")

	rec = do(t, Router(&stubService{triggerErr: scrape_jobs.ErrBusy}, progress), "POST", "/r/retry", ``)
	assert.Equal(t, http.StatusConflict, rec.Code)

	rec = do(t, Router(&stubService{}, &stubProgress{}), "POST", "/r/retry", ``)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "nothing to retry")
}

func TestCancelIsRecorded(t *testing.T) {
	progress := &stubProgress{}
	rec := do(t, Router(&stubService{}, progress), "DELETE", "/r", "")
	assert.Equal(t, http.StatusNoContent, rec.Code)
	assert.Equal(t, "r", progress.cancelled)
}

func TestLogsCarryProgressEvents(t *testing.T) {
	block := make(chan struct{})
	svc := &blockingService{stubService: stubService{}, block: block}
	progress := &stubProgress{changes: []scrape_progress.Changes{
		{Cursor: 12, LastSeq: 3, Counts: scrape_progress.Counts{Known: 3}, Items: []scrape_progress.ItemView{{ID: "anime:1", State: "running", LastSeq: 3, Changed: 12}}},
	}}
	h := &handler{svc: svc, progress: progress, heartbeat: time.Hour, progressEvery: 5 * time.Millisecond}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.logs(w, r) }))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "?since=10")
	require.NoError(t, err)
	defer resp.Body.Close()
	buf := make([]byte, 0, 512)
	chunk := make([]byte, 512)
	for !strings.Contains(string(buf), "\n\n") {
		n, err := resp.Body.Read(chunk)
		buf = append(buf, chunk[:n]...)
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
	}
	close(block)
	assert.True(t, strings.HasPrefix(string(buf), "event: progress\ndata: {\"cursor\":12,"), string(buf))
	assert.Contains(t, string(buf), `"id":"anime:1"`)
	progress.mu.Lock()
	defer progress.mu.Unlock()
	require.NotEmpty(t, progress.changesJob)
	assert.True(t, progress.changesJob[0].Running, "the stream asks with the Job's state, as the summary does")
}
