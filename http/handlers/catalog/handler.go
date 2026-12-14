// Package catalog serves the admin panel's catalog merge controls: the
// source order per merged field, and per title which source supplied each
// field, every source's value, locks, and "use this source's value".
//
// Mounted at /api/scrapes/catalog: like the scrape routes these have no auth
// of their own and are reached only through the admin panel's oauth2-proxy,
// whose upstream for scraper-api is /api/scrapes/ (the public gateway
// forwards nothing but /graphql here). The signed-in admin the proxy
// forwards is recorded on every write (field_precedence.updated_by,
// field_provenance.locked_by) and logged.
package catalog

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi"
	"github.com/weeb-vip/scraper-api/internal/logger"
	svc "github.com/weeb-vip/scraper-api/internal/services/catalog_fields"
	"go.uber.org/zap"
)

const maxBody = 64 << 10

// Router returns the routes, to be mounted at /api/scrapes/catalog.
func Router(s svc.CatalogFieldsServiceImpl) http.Handler {
	h := &handler{svc: s}
	r := chi.NewRouter()
	r.Get("/precedence", h.precedence)
	r.Put("/precedence/{kind}", h.savePrecedence)
	r.Post("/precedence/{kind}/{field}/reset", h.resetPrecedence)
	r.Get("/titles", h.search)
	r.Get("/titles/{kind}/{id}", h.title)
	r.Post("/titles/{kind}/{id}/fields/{field}/lock", h.lock)
	r.Post("/titles/{kind}/{id}/fields/{field}/use", h.use)
	return r
}

type handler struct {
	svc svc.CatalogFieldsServiceImpl
}

func (h *handler) precedence(w http.ResponseWriter, r *http.Request) {
	view, err := h.svc.Precedence(r.Context())
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

type saveRequest struct {
	// Fields is field to its new source order; fields left out keep theirs.
	Fields map[string][]string `json:"fields"`
}

func (h *handler) savePrecedence(w http.ResponseWriter, r *http.Request) {
	var req saveRequest
	if !decode(w, r, &req) {
		return
	}
	view, changed, err := h.svc.SavePrecedence(r.Context(), chi.URLParam(r, "kind"), req.Fields, actor(r))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"precedence": view, "changed": changed})
}

func (h *handler) resetPrecedence(w http.ResponseWriter, r *http.Request) {
	view, err := h.svc.ResetPrecedence(r.Context(), chi.URLParam(r, "kind"), chi.URLParam(r, "field"), actor(r))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h *handler) search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	titles, err := h.svc.Search(r.Context(), q.Get("kind"), q.Get("q"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"titles": titles})
}

func (h *handler) title(w http.ResponseWriter, r *http.Request) {
	view, err := h.svc.TitleFields(r.Context(), chi.URLParam(r, "kind"), chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

type lockRequest struct {
	Locked *bool `json:"locked"`
}

func (h *handler) lock(w http.ResponseWriter, r *http.Request) {
	var req lockRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Locked == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "locked is required"})
		return
	}
	view, err := h.svc.SetLock(r.Context(), chi.URLParam(r, "kind"), chi.URLParam(r, "id"), chi.URLParam(r, "field"), *req.Locked, actor(r))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

type useRequest struct {
	Source string `json:"source"`
}

func (h *handler) use(w http.ResponseWriter, r *http.Request) {
	var req useRequest
	if !decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Source) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "source is required"})
		return
	}
	view, err := h.svc.UseSource(r.Context(), chi.URLParam(r, "kind"), chi.URLParam(r, "id"), chi.URLParam(r, "field"), req.Source, actor(r))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return false
	}
	return true
}

// actor is the signed-in admin oauth2-proxy forwards.
func actor(r *http.Request) string {
	for _, h := range []string{"X-Forwarded-Email", "X-Forwarded-User", "X-Auth-Request-Email"} {
		if v := strings.TrimSpace(r.Header.Get(h)); v != "" {
			return v
		}
	}
	return "unknown"
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, svc.ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, svc.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	default:
		logger.FromCtx(r.Context()).Error("catalog request failed", zap.Error(err))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
