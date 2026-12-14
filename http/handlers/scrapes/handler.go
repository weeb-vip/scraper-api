// Package scrapes serves the admin panel's scrape controls: start a scrape,
// list runs, cancel one, stream its logs, and -- when progress events are on --
// follow its items, chart it and retry what failed.
//
// These routes have no auth of their own. They are mounted only when
// SCRAPE_TRIGGERS_ENABLED is set and are reached through the admin panel's
// oauth2-proxy; the public gateway forwards nothing but /graphql here.
package scrapes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi"
	"github.com/weeb-vip/scraper-api/internal/logger"
	"github.com/weeb-vip/scraper-api/internal/services/scrape_jobs"
	"github.com/weeb-vip/scraper-api/internal/services/scrape_progress"
	"go.uber.org/zap"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

const (
	maxBody           = 64 << 10
	heartbeatInterval = 15 * time.Second
	// progressInterval is how often a live log stream checks for item changes.
	progressInterval = 2 * time.Second
	// progressBatch caps the items one progress event carries.
	progressBatch = 300
	// archiveWindow is how far back the run list reaches for runs whose Jobs
	// are gone.
	archiveWindow = 14 * 24 * time.Hour
)

// Router returns the routes, to be mounted at /api/scrapes. progress may be
// nil: the run list, logs and triggers work as before, and the progress
// routes answer 404.
func Router(svc scrape_jobs.ScrapeJobServiceImpl, progress scrape_progress.ScrapeProgressServiceImpl) http.Handler {
	h := &handler{svc: svc, progress: progress, heartbeat: heartbeatInterval, progressEvery: progressInterval}
	r := chi.NewRouter()
	r.Get("/", h.list)
	r.Post("/", h.trigger)
	r.Get("/sources", h.sources)
	r.Post("/requests", h.request)
	r.Post("/requests/preview", h.preview)
	r.Get("/{name}", h.get)
	r.Delete("/{name}", h.cancel)
	r.Get("/{name}/logs", h.logs)
	r.Get("/{name}/summary", h.summary)
	r.Get("/{name}/items", h.items)
	r.Get("/{name}/items/{id}", h.item)
	r.Post("/{name}/retry", h.retry)
	return r
}

type handler struct {
	svc           scrape_jobs.ScrapeJobServiceImpl
	progress      scrape_progress.ScrapeProgressServiceImpl
	heartbeat     time.Duration
	progressEvery time.Duration
}

// decorate adds item counts to runs and records them. Progress is extra:
// a failure is logged, never the request's failure.
func (h *handler) decorate(r *http.Request, runs []scrape_jobs.Run) {
	if h.progress == nil || len(runs) == 0 {
		return
	}
	if err := h.progress.Decorate(r.Context(), runs); err != nil {
		logger.FromCtx(r.Context()).Warn("scrape progress unavailable", zap.Error(err))
	}
}

func (h *handler) list(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	runs, err := h.svc.List(r.Context(), limit)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if runs == nil {
		runs = []scrape_jobs.Run{}
	}
	h.decorate(r, runs)
	// Runs whose Jobs are gone (48h after finishing) stay listed from what
	// was recorded about them.
	if h.progress != nil && len(runs) < limit {
		names := make([]string, len(runs))
		for i, run := range runs {
			names[i] = run.Name
		}
		archived, err := h.progress.Archived(r.Context(), names, time.Now().Add(-archiveWindow), limit-len(runs))
		if err != nil {
			logger.FromCtx(r.Context()).Warn("archived scrape runs unavailable", zap.Error(err))
		}
		runs = append(runs, archived...)
		sort.SliceStable(runs, func(i, j int) bool { return runs[i].CreatedAt.After(runs[j].CreatedAt) })
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

// run finds a run, live or archived.
func (h *handler) run(r *http.Request, name string) (*scrape_jobs.Run, error) {
	run, err := h.svc.Get(r.Context(), name)
	if errors.Is(err, scrape_jobs.ErrNotFound) && h.progress != nil {
		archived, aerr := h.progress.ArchivedRun(r.Context(), name)
		if aerr == nil {
			return archived, nil
		}
		if !errors.Is(aerr, scrape_progress.ErrNotFound) {
			return nil, aerr
		}
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	runs := []scrape_jobs.Run{*run}
	h.decorate(r, runs)
	return &runs[0], nil
}

func (h *handler) trigger(w http.ResponseWriter, r *http.Request) {
	var req scrape_jobs.TriggerRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}
	run, err := h.svc.Trigger(r.Context(), req, triggeredBy(r))
	if err != nil {
		writeError(w, r, err)
		return
	}
	h.decorate(r, []scrape_jobs.Run{*run})
	logger.FromCtx(r.Context()).Info("scrape triggered",
		zap.String("run", run.Name), zap.String("summary", run.Summary), zap.String("by", run.TriggeredBy))
	writeJSON(w, http.StatusCreated, run)
}

// sources serves the scrape request's choices and the source registry the
// admin panel draws its form from.
func (h *handler) sources(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, scrape_jobs.Sources())
}

// decodeRequest reads a scrape request body, refusing unknown fields.
func decodeRequest(w http.ResponseWriter, r *http.Request) (scrape_jobs.ScrapeRequest, bool) {
	var req scrape_jobs.ScrapeRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return req, false
	}
	return req, true
}

// preview says what a scrape request would start, starting nothing: the
// form's "What this starts", so the panel never builds a command itself.
func (h *handler) preview(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeRequest(w, r)
	if !ok {
		return
	}
	runs, err := h.svc.Preview(r.Context(), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

// request starts a uniform scrape request: one run per source.
func (h *handler) request(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeRequest(w, r)
	if !ok {
		return
	}
	result, err := h.svc.Request(r.Context(), req, triggeredBy(r))
	if err != nil {
		writeError(w, r, err)
		return
	}
	h.decorate(r, result.Runs)
	for _, run := range result.Runs {
		logger.FromCtx(r.Context()).Info("scrape triggered",
			zap.String("request", result.ID), zap.String("run", run.Name),
			zap.String("summary", run.Summary), zap.String("by", run.TriggeredBy))
	}
	writeJSON(w, http.StatusCreated, result)
}

func (h *handler) get(w http.ResponseWriter, r *http.Request) {
	run, err := h.run(r, chi.URLParam(r, "name"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (h *handler) cancel(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if err := h.svc.Cancel(r.Context(), name); err != nil {
		writeError(w, r, err)
		return
	}
	if h.progress != nil {
		if err := h.progress.MarkCancelled(r.Context(), name); err != nil {
			logger.FromCtx(r.Context()).Warn("could not record the cancel", zap.String("run", name), zap.Error(err))
		}
	}
	logger.FromCtx(r.Context()).Info("scrape cancelled", zap.String("run", name), zap.String("by", triggeredBy(r)))
	w.WriteHeader(http.StatusNoContent)
}

// logs streams a run's output as server-sent events: "status" while the pod
// starts, "log" per line, and a final "end" whose data is the run as JSON.
func (h *handler) logs(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming unsupported"})
		return
	}
	q := r.URL.Query()
	tail, _ := strconv.Atoi(q.Get("tail"))
	opts := scrape_jobs.LogOptions{Follow: q.Get("follow") == "1" || q.Get("follow") == "true", Tail: tail}
	name := chi.URLParam(r, "name")

	// Check the run exists first, so a bad name is a 404 rather than an
	// event stream that ends at once.
	run, err := h.svc.Get(r.Context(), name)
	if err != nil {
		writeError(w, r, err)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	// nginx and similar proxies buffer responses unless told not to.
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	sse := &sseWriter{w: w, f: flusher}
	// The heartbeat must stop writing before this handler returns: the
	// ResponseWriter is not usable after that.
	done := make(chan struct{})
	var wg sync.WaitGroup
	defer func() {
		close(done)
		wg.Wait()
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(h.heartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-r.Context().Done():
				return
			case <-ticker.C:
				_ = sse.comment("keepalive")
			}
		}
	}()

	// Item changes ride on the same stream as "progress" events, checked
	// every couple of seconds. Every replica reads the same table, so this
	// works whichever replica consumed the events.
	var progress *progressFeed
	if h.progress != nil {
		since, _ := strconv.ParseInt(q.Get("since"), 10, 64)
		progress = &progressFeed{svc: h.progress, name: name, since: since, sse: sse, job: jobState(run)}
		wg.Add(1)
		go func() {
			defer wg.Done()
			ticker := time.NewTicker(h.progressEvery)
			defer ticker.Stop()
			for {
				select {
				case <-done:
					return
				case <-r.Context().Done():
					return
				case <-ticker.C:
					progress.send(r.Context())
				}
			}
		}()
	}

	err = h.svc.StreamLogs(r.Context(), name, opts, func(ev scrape_jobs.Event) error {
		data := ev.Data
		if ev.Type == scrape_jobs.EventEnd && progress != nil {
			// The last items before the end, so the page settles on them.
			if ev.Run != nil {
				progress.setJob(jobState(ev.Run))
			}
			progress.send(r.Context())
		}
		if ev.Type == scrape_jobs.EventEnd {
			b, err := json.Marshal(ev.Run)
			if err != nil {
				return err
			}
			data = string(b)
		}
		return sse.event(string(ev.Type), data)
	})
	if err != nil && r.Context().Err() == nil {
		logger.FromCtx(r.Context()).Warn("scrape log stream failed", zap.String("run", name), zap.Error(err))
		_ = sse.event("error", err.Error())
	}
}

// progressFeed sends what changed since the last progress event.
type progressFeed struct {
	mu   sync.Mutex
	svc  scrape_progress.ScrapeProgressServiceImpl
	name string
	// since is the cursor sent last (Changes.Cursor).
	since int64
	sse   *sseWriter
	// job is what the run's Job said last, so the stream's "ended" is the
	// summary's.
	job scrape_progress.JobState
}

func (p *progressFeed) setJob(job scrape_progress.JobState) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.job = job
}

func (p *progressFeed) send(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	changes, err := p.svc.Changes(ctx, p.name, p.since, progressBatch, p.job)
	if err != nil {
		if ctx.Err() == nil {
			logger.FromCtx(ctx).Warn("scrape progress check failed", zap.String("run", p.name), zap.Error(err))
		}
		return
	}
	if changes.Cursor <= p.since {
		return
	}
	b, err := json.Marshal(changes)
	if err != nil {
		return
	}
	if p.sse.event("progress", string(b)) == nil {
		p.since = changes.Cursor
		if changes.More && len(changes.Items) > 0 {
			// Not everything fitted: next time, carry on from the last sent.
			p.since = changes.Items[len(changes.Items)-1].Changed
		}
	}
}

// sseWriter serialises writes from the stream and the heartbeat.
type sseWriter struct {
	mu sync.Mutex
	w  http.ResponseWriter
	f  http.Flusher
}

func (s *sseWriter) event(name, data string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "event: %s\n", name)
	for _, line := range strings.Split(data, "\n") {
		fmt.Fprintf(&b, "data: %s\n", strings.TrimSuffix(line, "\r"))
	}
	b.WriteString("\n")
	if _, err := s.w.Write([]byte(b.String())); err != nil {
		return err
	}
	s.f.Flush()
	return nil
}

func (s *sseWriter) comment(text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := fmt.Fprintf(s.w, ": %s\n\n", text); err != nil {
		return err
	}
	s.f.Flush()
	return nil
}

// triggeredBy is the signed-in user oauth2-proxy forwards.
func triggeredBy(r *http.Request) string {
	for _, h := range []string{"X-Forwarded-Email", "X-Forwarded-User", "X-Auth-Request-Email"} {
		if v := strings.TrimSpace(r.Header.Get(h)); v != "" {
			return v
		}
	}
	return "unknown"
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var start *scrape_jobs.StartError
	switch {
	case errors.As(err, &start):
		// A request that failed part way: say which source, and that the
		// runs it had started were removed. A name clash or a stale read
		// is a conflict the panel can retry; anything else is ours.
		status := http.StatusInternalServerError
		if apierrors.IsAlreadyExists(start.Err) || apierrors.IsConflict(start.Err) {
			status = http.StatusConflict
		}
		logger.FromCtx(r.Context()).Error("scrape request failed part way", zap.Error(err))
		// The detail (cluster errors, Job names) stays in the log above.
		msg := fmt.Sprintf("could not start the %s run; started runs were removed", start.Source)
		if len(start.Kept) > 0 {
			msg = fmt.Sprintf("could not start the %s run; some started runs could not be removed", start.Source)
		}
		writeJSON(w, status, map[string]any{"error": msg, "source": start.Source, "kept": start.Kept})
	case errors.Is(err, scrape_jobs.ErrInvalidTrigger):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, scrape_jobs.ErrBusy):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, scrape_jobs.ErrNotFound), errors.Is(err, scrape_progress.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, scrape_progress.ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	default:
		logger.FromCtx(r.Context()).Error("scrape request failed", zap.Error(err))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
