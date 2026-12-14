package scrapes

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/go-chi/chi"
	"github.com/weeb-vip/scraper-api/internal/logger"
	"github.com/weeb-vip/scraper-api/internal/services/scrape_jobs"
	"github.com/weeb-vip/scraper-api/internal/services/scrape_progress"
	"go.uber.org/zap"
)

var errProgressOff = errors.New("scrape progress is not enabled")

func (h *handler) requireProgress(w http.ResponseWriter) bool {
	if h.progress == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": errProgressOff.Error()})
		return false
	}
	return true
}

// jobState is what the run's Job says, for the progress service to weigh
// against the run's events.
func jobState(run *scrape_jobs.Run) scrape_progress.JobState {
	job := scrape_progress.JobState{
		FinishedAt: run.FinishedAt,
		Running:    run.Status == scrape_jobs.StatusRunning || run.Status == scrape_jobs.StatusPending,
		CreatedAt:  run.CreatedAt,
	}
	if job.FinishedAt == nil && run.Archived {
		// The Job is gone without a recorded end: it is not coming back.
		job.FinishedAt = &run.CreatedAt
		job.Running = false
	}
	return job
}

// summary: GET /{name}/summary -- counts by state and kind, the
// known-against-finished series, throughput and the ETA.
func (h *handler) summary(w http.ResponseWriter, r *http.Request) {
	if !h.requireProgress(w) {
		return
	}
	run, err := h.run(r, chi.URLParam(r, "name"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	summary, err := h.progress.Summary(r.Context(), run.Name, jobState(run))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

// items: GET /{name}/items?kind=&state=&q=&parent=&sort=&cursor=&limit=
func (h *handler) items(w http.ResponseWriter, r *http.Request) {
	if !h.requireProgress(w) {
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	req := scrape_progress.ItemsRequest{
		Kind:      q.Get("kind"),
		State:     q.Get("state"),
		Q:         q.Get("q"),
		Parent:    q.Get("parent"),
		HasParent: q.Has("parent"),
		Sort:      q.Get("sort"),
		Cursor:    q.Get("cursor"),
		Limit:     limit,
	}
	page, err := h.progress.Items(r.Context(), chi.URLParam(r, "name"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// item: GET /{name}/items/{id} -- one item with its attempts and its path.
func (h *handler) item(w http.ResponseWriter, r *http.Request) {
	if !h.requireProgress(w) {
		return
	}
	// Item ids carry a colon (anime:1). The admin panel percent-encodes them,
	// and chi matches on the raw path, so the param arrives as anime%3A1.
	id, err := url.PathUnescape(chi.URLParam(r, "id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad item id"})
		return
	}
	detail, err := h.progress.Item(r.Context(), chi.URLParam(r, "name"), id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

type retryRequest struct {
	// IDs limits the retry to these failed items; empty means all of them.
	IDs []string `json:"ids,omitempty"`
	// DryRun returns the plan without starting anything.
	DryRun bool `json:"dryRun,omitempty"`
	// Force starts even when another scrape is running.
	Force bool `json:"force,omitempty"`
}

// retry: POST /{name}/retry -- start a run that re-runs the failed items.
func (h *handler) retry(w http.ResponseWriter, r *http.Request) {
	if !h.requireProgress(w) {
		return
	}
	var req retryRequest
	if r.ContentLength != 0 {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
			return
		}
	}
	name := chi.URLParam(r, "name")
	plan, err := h.progress.PlanRetry(r.Context(), name, req.IDs)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if req.DryRun {
		writeJSON(w, http.StatusOK, map[string]any{"plan": plan})
		return
	}
	if plan.Retrying == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "nothing to retry", "plan": plan})
		return
	}
	trigger := plan.Request
	trigger.Force = req.Force
	run, err := h.svc.Trigger(r.Context(), trigger, triggeredBy(r))
	if err != nil {
		writeError(w, r, err)
		return
	}
	h.decorate(r, []scrape_jobs.Run{*run})
	logger.FromCtx(r.Context()).Info("scrape retry triggered",
		zap.String("of", name), zap.String("run", run.Name), zap.Int("items", plan.Retrying), zap.String("by", run.TriggeredBy))
	writeJSON(w, http.StatusCreated, map[string]any{"run": run, "plan": plan})
}
