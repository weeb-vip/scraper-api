package scrapes

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/weeb-vip/scraper-api/internal/services/scrape_jobs"
)

// stubService is a ScrapeJobServiceImpl that returns canned results.
type stubService struct {
	triggerErr error
	triggered  scrape_jobs.TriggerRequest
	by         string
	cancelled  string
	events     []scrape_jobs.Event
	getErr     error
}

func (s *stubService) Trigger(_ context.Context, req scrape_jobs.TriggerRequest, by string) (*scrape_jobs.Run, error) {
	s.triggered, s.by = req, by
	if s.triggerErr != nil {
		return nil, s.triggerErr
	}
	return &scrape_jobs.Run{Name: "scrape-manga-1", Summary: "All manga", TriggeredBy: by, Status: scrape_jobs.StatusPending}, nil
}

func (s *stubService) List(context.Context, int) ([]scrape_jobs.Run, error) {
	return nil, nil
}

func (s *stubService) Get(_ context.Context, name string) (*scrape_jobs.Run, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	return &scrape_jobs.Run{Name: name, Status: scrape_jobs.StatusRunning}, nil
}

func (s *stubService) Cancel(_ context.Context, name string) error {
	s.cancelled = name
	return nil
}

func (s *stubService) StreamLogs(_ context.Context, _ string, _ scrape_jobs.LogOptions, emit func(scrape_jobs.Event) error) error {
	for _, e := range s.events {
		if err := emit(e); err != nil {
			return err
		}
	}
	return nil
}

func do(t *testing.T, h http.Handler, method, path, body string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestTriggerPassesTheSignedInUser(t *testing.T) {
	svc := &stubService{}
	rec := do(t, Router(svc, nil), "POST", "/", `{"kind":"manga","scope":"all"}`, "X-Forwarded-Email", "me@weeb.vip")
	assert.Equal(t, http.StatusCreated, rec.Code)
	assert.Equal(t, "me@weeb.vip", svc.by)
	assert.Equal(t, scrape_jobs.KindManga, svc.triggered.Kind)

	var run scrape_jobs.Run
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &run))
	assert.Equal(t, "scrape-manga-1", run.Name)
}

func TestTriggerErrorsMapToStatusCodes(t *testing.T) {
	tests := []struct {
		err  error
		code int
	}{
		{scrape_jobs.ErrInvalidTrigger, http.StatusBadRequest},
		{scrape_jobs.ErrBusy, http.StatusConflict},
		{io.ErrUnexpectedEOF, http.StatusInternalServerError},
	}
	for _, tt := range tests {
		rec := do(t, Router(&stubService{triggerErr: tt.err}, nil), "POST", "/", `{"kind":"manga"}`)
		assert.Equal(t, tt.code, rec.Code, tt.err.Error())
	}
	rec := do(t, Router(&stubService{triggerErr: io.ErrUnexpectedEOF}, nil), "POST", "/", `{"kind":"manga"}`)
	assert.NotContains(t, rec.Body.String(), "unexpected EOF", "internal errors are not echoed")
}

func TestTriggerRejectsUnknownFields(t *testing.T) {
	rec := do(t, Router(&stubService{}, nil), "POST", "/", `{"kind":"manga","image":"evil:latest"}`)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestListReturnsAnEmptyArray(t *testing.T) {
	rec := do(t, Router(&stubService{}, nil), "GET", "/", "")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"runs":[]}`, rec.Body.String())
}

func TestCancel(t *testing.T) {
	svc := &stubService{}
	rec := do(t, Router(svc, nil), "DELETE", "/scrape-manga-1", "")
	assert.Equal(t, http.StatusNoContent, rec.Code)
	assert.Equal(t, "scrape-manga-1", svc.cancelled)
}

func TestLogsUnknownRunIs404(t *testing.T) {
	rec := do(t, Router(&stubService{getErr: scrape_jobs.ErrNotFound}, nil), "GET", "/nope/logs", "")
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
}

func TestLogsStreamsServerSentEvents(t *testing.T) {
	svc := &stubService{events: []scrape_jobs.Event{
		{Type: scrape_jobs.EventStatus, Data: "waiting for the pod to start"},
		{Type: scrape_jobs.EventLog, Data: `{"level":"info","message":"scraping https://myanimelist.net/anime/1"}`},
		{Type: scrape_jobs.EventEnd, Run: &scrape_jobs.Run{Name: "r", Status: scrape_jobs.StatusSucceeded}},
	}}
	srv := httptest.NewServer(Router(svc, nil))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/r/logs?follow=1")
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	assert.Equal(t, "no", resp.Header.Get("X-Accel-Buffering"))

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, "event: status\ndata: waiting for the pod to start\n\n"+
		"event: log\ndata: {\"level\":\"info\",\"message\":\"scraping https://myanimelist.net/anime/1\"}\n\n"+
		"event: end\ndata: {\"name\":\"r\",\"kind\":\"\",\"summary\":\"\",\"cronJob\":\"\",\"scheduled\":false,\"status\":\"succeeded\",\"createdAt\":\"0001-01-01T00:00:00Z\"}\n\n",
		string(body))
}

func TestSSEWriterSplitsMultilineData(t *testing.T) {
	rec := httptest.NewRecorder()
	w := &sseWriter{w: rec, f: rec}
	require.NoError(t, w.event("log", "a\nb\r"))
	assert.Equal(t, "event: log\ndata: a\ndata: b\n\n", rec.Body.String())
}

func TestHeartbeatKeepsIdleStreamsOpen(t *testing.T) {
	block := make(chan struct{})
	svc := &blockingService{stubService: stubService{}, block: block}
	h := &handler{svc: svc, heartbeat: 5 * time.Millisecond}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.logs(w, r) }))
	defer srv.Close()

	resp, err := http.Get(srv.URL)
	require.NoError(t, err)
	defer resp.Body.Close()
	buf := make([]byte, len(": keepalive\n\n"))
	_, err = io.ReadFull(resp.Body, buf)
	require.NoError(t, err)
	assert.Equal(t, ": keepalive\n\n", string(buf))
	close(block)
}

type blockingService struct {
	stubService
	block chan struct{}
}

func (b *blockingService) StreamLogs(ctx context.Context, _ string, _ scrape_jobs.LogOptions, _ func(scrape_jobs.Event) error) error {
	select {
	case <-b.block:
	case <-ctx.Done():
	}
	return nil
}
