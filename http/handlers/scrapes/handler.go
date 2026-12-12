// Package scrapes serves the admin panel's scrape controls: start a scrape,
// list runs, cancel one, and stream its logs.
//
// These routes have no auth of their own. They are mounted only when
// SCRAPE_TRIGGERS_ENABLED is set and are reached through the admin panel's
// oauth2-proxy; the public gateway forwards nothing but /graphql here.
package scrapes

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi"
	"github.com/weeb-vip/scraper-api/internal/logger"
	"github.com/weeb-vip/scraper-api/internal/services/scrape_jobs"
	"go.uber.org/zap"
)

const (
	maxBody           = 64 << 10
	heartbeatInterval = 15 * time.Second
)

// Router returns the routes, to be mounted at /api/scrapes.
func Router(svc scrape_jobs.ScrapeJobServiceImpl) http.Handler {
	h := &handler{svc: svc, heartbeat: heartbeatInterval}
	r := chi.NewRouter()
	r.Get("/", h.list)
	r.Post("/", h.trigger)
	r.Get("/{name}", h.get)
	r.Delete("/{name}", h.cancel)
	r.Get("/{name}/logs", h.logs)
	return r
}

type handler struct {
	svc       scrape_jobs.ScrapeJobServiceImpl
	heartbeat time.Duration
}

func (h *handler) list(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := h.svc.List(r.Context(), limit)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if runs == nil {
		runs = []scrape_jobs.Run{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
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
	logger.FromCtx(r.Context()).Info("scrape triggered",
		zap.String("run", run.Name), zap.String("summary", run.Summary), zap.String("by", run.TriggeredBy))
	writeJSON(w, http.StatusCreated, run)
}

func (h *handler) get(w http.ResponseWriter, r *http.Request) {
	run, err := h.svc.Get(r.Context(), chi.URLParam(r, "name"))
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
	if _, err := h.svc.Get(r.Context(), name); err != nil {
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

	err := h.svc.StreamLogs(r.Context(), name, opts, func(ev scrape_jobs.Event) error {
		data := ev.Data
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
	switch {
	case errors.Is(err, scrape_jobs.ErrInvalidTrigger):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, scrape_jobs.ErrBusy):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, scrape_jobs.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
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
