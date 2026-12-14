package catalog

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/catalog_fields"
	svc "github.com/weeb-vip/scraper-api/internal/services/catalog_fields"
)

type stubService struct {
	calls []string
	err   error
}

func (s *stubService) record(format string, args ...any) {
	s.calls = append(s.calls, fmt.Sprintf(format, args...))
}

func (s *stubService) Precedence(context.Context) (*svc.PrecedenceView, error) {
	s.record("precedence")
	return &svc.PrecedenceView{StaleAfterDays: 90}, s.err
}

func (s *stubService) SavePrecedence(_ context.Context, kind string, lists map[string][]string, by string) (*svc.SaveResult, error) {
	s.record("save %s %v %s", kind, lists, by)
	return &svc.SaveResult{Precedence: &svc.PrecedenceView{}, Changed: []string{"title_en"}, Saved: lists}, s.err
}

func (s *stubService) ResetPrecedence(_ context.Context, kind, field, by string) (*svc.PrecedenceView, error) {
	s.record("reset %s %s %s", kind, field, by)
	return &svc.PrecedenceView{}, s.err
}

func (s *stubService) Search(_ context.Context, kind, q string) ([]repo.TitleRef, error) {
	s.record("search %s %s", kind, q)
	return []repo.TitleRef{}, s.err
}

func (s *stubService) TitleFields(_ context.Context, kind, id string) (*svc.TitleView, error) {
	s.record("title %s %s", kind, id)
	return &svc.TitleView{Kind: kind, ID: id}, s.err
}

func (s *stubService) SetLock(_ context.Context, kind, id, field string, locked bool, by string) (*svc.TitleView, error) {
	s.record("lock %s %s %s %v %s", kind, id, field, locked, by)
	return &svc.TitleView{}, s.err
}

func (s *stubService) UseSource(_ context.Context, kind, id, field, source, by string) (*svc.TitleView, error) {
	s.record("use %s %s %s %s %s", kind, id, field, source, by)
	return &svc.TitleView{}, s.err
}

func do(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Forwarded-Email", "me@weeb.vip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRoutes(t *testing.T) {
	s := &stubService{}
	h := Router(s)
	for _, c := range []struct {
		method, path, body string
		want               int
		call               string
	}{
		{"GET", "/precedence", "", 200, "precedence"},
		{"PUT", "/precedence/anime", `{"fields":{"title_en":["myanimelist","anilist"]}}`, 200, "save anime map[title_en:[myanimelist anilist]] me@weeb.vip"},
		{"POST", "/precedence/work/status/reset", "", 200, "reset work status me@weeb.vip"},
		{"GET", "/titles?kind=work&q=berserk", "", 200, "search work berserk"},
		{"GET", "/titles/anime/abc", "", 200, "title anime abc"},
		{"POST", "/titles/anime/abc/fields/synopsis/lock", `{"locked":true}`, 200, "lock anime abc synopsis true me@weeb.vip"},
		{"POST", "/titles/anime/abc/fields/synopsis/use", `{"source":"anilist"}`, 200, "use anime abc synopsis anilist me@weeb.vip"},
	} {
		s.calls = nil
		rec := do(h, c.method, c.path, c.body)
		assert.Equal(t, c.want, rec.Code, c.path)
		assert.Equal(t, []string{c.call}, s.calls, c.path)
	}
}

func TestBadBodies(t *testing.T) {
	s := &stubService{}
	h := Router(s)
	assert.Equal(t, 400, do(h, "PUT", "/precedence/anime", `{"bogus":1}`).Code)
	assert.Equal(t, 400, do(h, "POST", "/titles/anime/abc/fields/synopsis/lock", `{}`).Code)
	assert.Equal(t, 400, do(h, "POST", "/titles/anime/abc/fields/synopsis/use", `{"source":" "}`).Code)
	assert.Empty(t, s.calls)
}

func TestErrors(t *testing.T) {
	for err, want := range map[error]int{
		fmt.Errorf("%w: x", svc.ErrInvalid):  400,
		fmt.Errorf("%w: x", svc.ErrNotFound): 404,
		fmt.Errorf("boom"):                   500,
	} {
		rec := do(Router(&stubService{err: err}), "GET", "/titles/anime/abc", "")
		assert.Equal(t, want, rec.Code)
		if want == 500 {
			assert.Contains(t, rec.Body.String(), "internal error", "no detail leaks")
		}
	}
}

// Mounted beside /api/scrapes (the only prefix the admin panel's proxy
// forwards), the more specific mount answers.
func TestMountedUnderScrapes(t *testing.T) {
	s := &stubService{}
	r := chi.NewRouter()
	r.Mount("/api/scrapes/catalog", Router(s))
	r.Mount("/api/scrapes", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(418) }))
	assert.Equal(t, 200, do(r, "GET", "/api/scrapes/catalog/precedence", "").Code)
	assert.Equal(t, 418, do(r, "GET", "/api/scrapes/catalog-run-1", "").Code)
	assert.Equal(t, []string{"precedence"}, s.calls)
}

func TestSaveResponseShape(t *testing.T) {
	rec := do(Router(&stubService{}), "PUT", "/precedence/anime", `{"fields":{"title_en":["kitsu"]}}`)
	require.Equal(t, 200, rec.Code)
	assert.JSONEq(t, `{"precedence":{"staleAfterDays":0,"kinds":null},"changed":["title_en"],"saved":{"title_en":["kitsu"]}}`, rec.Body.String())
}
