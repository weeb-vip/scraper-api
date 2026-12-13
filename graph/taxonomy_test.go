package graph_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/weeb-vip/scraper-api/graph"
	"github.com/weeb-vip/scraper-api/graph/generated"
	"github.com/weeb-vip/scraper-api/http/handlers/requestinfo"
	"github.com/weeb-vip/scraper-api/internal/directives"
	"github.com/weeb-vip/scraper-api/internal/services/taxonomy"
)

// fakeTaxonomy records the calls it gets and answers with fixed data.
type fakeTaxonomy struct {
	calls  []string
	by     string
	update taxonomy.TagUpdate
	err    error
}

func (f *fakeTaxonomy) call(name string) { f.calls = append(f.calls, name) }

var action = taxonomy.Tag{ID: 1, Slug: "action", Name: "Action", Category: "genre", AliasCount: 2, TitleCount: 40}

func (f *fakeTaxonomy) ListTags(context.Context, string, string, int, int) (*taxonomy.TagPage, error) {
	f.call("ListTags")
	return &taxonomy.TagPage{Items: []taxonomy.Tag{action}, Total: 1, Page: 1, PerPage: 50}, nil
}

func (f *fakeTaxonomy) GetTag(context.Context, string) (*taxonomy.Tag, error) {
	f.call("GetTag")
	t := action
	return &t, nil
}

func (f *fakeTaxonomy) Aliases(context.Context, int64) ([]taxonomy.Alias, error) {
	f.call("Aliases")
	slug := "action"
	return []taxonomy.Alias{{Source: "anilist", SourceKey: "genre:action", TagSlug: &slug, CreatedBy: "seed", TitleCount: 12}}, nil
}

func (f *fakeTaxonomy) ListUnmapped(context.Context, string, string, int, int) (*taxonomy.UnmappedPage, error) {
	f.call("ListUnmapped")
	kind, id, title := "anime", "6c1d2d3e-0000-0000-0000-000000000001", "Frieren"
	return &taxonomy.UnmappedPage{Items: []taxonomy.Unmapped{
		{Source: "anilist", SourceKey: "tag:23", Name: "Isekai", SeenCount: 9, ExampleKind: &kind, ExampleID: &id, ExampleTitle: &title},
		{Source: "kitsu", SourceKey: "category:5", Name: "Magic", SeenCount: 2},
	}, Total: 2, Page: 1, PerPage: 50}, nil
}

func (f *fakeTaxonomy) UnmappedSources(context.Context) ([]string, error) {
	f.call("UnmappedSources")
	return nil, nil
}

func (f *fakeTaxonomy) change(by, source, key string, tag *taxonomy.Tag, ignored bool) (*taxonomy.AliasChange, error) {
	f.by = by
	if f.err != nil {
		return nil, f.err
	}
	return &taxonomy.AliasChange{Source: source, SourceKey: key, Tag: tag, Ignored: ignored, Retagged: 12}, nil
}

func (f *fakeTaxonomy) MapSourceTag(_ context.Context, by, source, key, _ string) (*taxonomy.AliasChange, error) {
	f.call("MapSourceTag")
	return f.change(by, source, key, &action, false)
}

func (f *fakeTaxonomy) CreateTagFromSource(_ context.Context, by, source, key string, _ taxonomy.NewTag) (*taxonomy.AliasChange, error) {
	f.call("CreateTagFromSource")
	return f.change(by, source, key, &action, false)
}

func (f *fakeTaxonomy) IgnoreSourceTag(_ context.Context, by, source, key string, _ *string) (*taxonomy.AliasChange, error) {
	f.call("IgnoreSourceTag")
	return f.change(by, source, key, nil, true)
}

func (f *fakeTaxonomy) RemapAlias(_ context.Context, by, source, key string, _ *string, ignore bool, _ *string) (*taxonomy.AliasChange, error) {
	f.call("RemapAlias")
	return f.change(by, source, key, nil, ignore)
}

func (f *fakeTaxonomy) UpdateTag(_ context.Context, _ string, u taxonomy.TagUpdate) (*taxonomy.Tag, error) {
	f.call("UpdateTag")
	f.update = u
	if f.err != nil {
		return nil, f.err
	}
	t := action
	return &t, nil
}

type gqlResponse struct {
	Data   map[string]json.RawMessage `json:"data"`
	Errors []struct {
		Message    string                 `json:"message"`
		Extensions map[string]interface{} `json:"extensions"`
	} `json:"errors"`
}

// do runs query through the real schema, directives and requestinfo
// middleware, as the gateway would send it.
func do(t *testing.T, svc taxonomy.TaxonomyServiceImpl, headers map[string]string, query string) gqlResponse {
	t.Helper()
	cfg := generated.Config{Resolvers: &graph.Resolver{TaxonomyService: svc}, Directives: directives.GetDirectives()}
	srv := requestinfo.Handler()(handler.NewDefaultServer(generated.NewExecutableSchema(cfg)))

	body, _ := json.Marshal(map[string]string{"query": query})
	req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var res gqlResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &res), rec.Body.String())
	return res
}

var adminHeaders = map[string]string{"x-user-id": "user_admin", "x-user-roles": "admin"}

// Every tag-review field, as the panel calls it.
var taxonomyOperations = map[string]string{
	"taxonomyTags":        `{ taxonomyTags { total items { slug } } }`,
	"taxonomyTag":         `{ taxonomyTag(slug: "action") { slug } }`,
	"unmappedTags":        `{ unmappedTags { total } }`,
	"unmappedTagSources":  `{ unmappedTagSources }`,
	"mapSourceTag":        `mutation { mapSourceTag(source: "anilist", sourceKey: "tag:23", tagSlug: "action") { retaggedTitles } }`,
	"createTagFromSource": `mutation { createTagFromSource(source: "anilist", sourceKey: "tag:23", input: {slug: "isekai", name: "Isekai", category: "theme"}) { retaggedTitles } }`,
	"ignoreSourceTag":     `mutation { ignoreSourceTag(source: "anilist", sourceKey: "tag:23", note: "x") { retaggedTitles } }`,
	"updateTag":           `mutation { updateTag(slug: "action", input: {name: "Action"}) { slug } }`,
	"remapAlias":          `mutation { remapAlias(source: "anilist", sourceKey: "tag:23", ignore: true) { retaggedTitles } }`,
}

func TestTaxonomyFieldsAreAdminOnly(t *testing.T) {
	denied := []struct {
		name    string
		headers map[string]string
		code    string
	}{
		{"signed out", map[string]string{}, directives.CodeUnauthorized},
		{"signed-in user", map[string]string{"x-user-id": "user_1"}, directives.CodeForbidden},
		{"another role", map[string]string{"x-user-id": "user_1", "x-user-roles": "moderator"}, directives.CodeForbidden},
	}
	for field, query := range taxonomyOperations {
		for _, who := range denied {
			t.Run(fmt.Sprintf("%s/%s", field, who.name), func(t *testing.T) {
				svc := &fakeTaxonomy{}
				res := do(t, svc, who.headers, query)
				require.NotEmpty(t, res.Errors)
				assert.Equal(t, who.code, res.Errors[0].Extensions["code"])
				assert.Empty(t, svc.calls, "the service must not be reached")
			})
		}
		t.Run(field+"/admin", func(t *testing.T) {
			svc := &fakeTaxonomy{}
			res := do(t, svc, adminHeaders, query)
			assert.Empty(t, res.Errors)
			assert.NotEmpty(t, svc.calls)
		})
	}
}

func TestAliasWritesRecordTheAdmin(t *testing.T) {
	svc := &fakeTaxonomy{}
	res := do(t, svc, adminHeaders, taxonomyOperations["mapSourceTag"])
	require.Empty(t, res.Errors)
	assert.Equal(t, "user_admin", svc.by)
	assert.JSONEq(t, `{"retaggedTitles": 12}`, string(res.Data["mapSourceTag"]))
}

func TestTaxonomyErrorCodes(t *testing.T) {
	cases := map[error]string{
		fmt.Errorf("%w: slug", taxonomy.ErrInvalid):   "BAD_USER_INPUT",
		fmt.Errorf("%w: tag", taxonomy.ErrNotFound):   "NOT_FOUND",
		fmt.Errorf("%w: taken", taxonomy.ErrConflict): "CONFLICT",
	}
	for err, code := range cases {
		svc := &fakeTaxonomy{err: err}
		res := do(t, svc, adminHeaders, taxonomyOperations["createTagFromSource"])
		require.Len(t, res.Errors, 1)
		assert.Equal(t, code, res.Errors[0].Extensions["code"])
		assert.Equal(t, err.Error(), res.Errors[0].Message)
	}
}

func TestUpdateTagTellsNullFromMissing(t *testing.T) {
	svc := &fakeTaxonomy{}
	do(t, svc, adminHeaders, `mutation { updateTag(slug: "action", input: {name: "Action"}) { slug } }`)
	assert.False(t, svc.update.SetParent)
	assert.False(t, svc.update.SetDescription)

	do(t, svc, adminHeaders, `mutation { updateTag(slug: "action", input: {parentSlug: null, description: "Fights"}) { slug } }`)
	assert.True(t, svc.update.SetParent)
	assert.Nil(t, svc.update.ParentSlug)
	assert.True(t, svc.update.SetDescription)
	assert.Equal(t, "Fights", *svc.update.Description)
}

func TestTaxonomyTagWithAliasesAndUnmappedExample(t *testing.T) {
	svc := &fakeTaxonomy{}
	res := do(t, svc, adminHeaders, `{
		taxonomyTag(slug: "action") { id slug aliasCount titleCount aliases { source sourceKey tagSlug createdBy titleCount } }
		unmappedTags { items { name seenCount example { id kind title } } }
		unmappedTagSources
	}`)
	require.Empty(t, res.Errors)
	assert.JSONEq(t, `{"id": "1", "slug": "action", "aliasCount": 2, "titleCount": 40,
		"aliases": [{"source": "anilist", "sourceKey": "genre:action", "tagSlug": "action", "createdBy": "seed", "titleCount": 12}]}`,
		string(res.Data["taxonomyTag"]))
	assert.JSONEq(t, `{"items": [
		{"name": "Isekai", "seenCount": 9, "example": {"id": "6c1d2d3e-0000-0000-0000-000000000001", "kind": "anime", "title": "Frieren"}},
		{"name": "Magic", "seenCount": 2, "example": null}]}`, string(res.Data["unmappedTags"]))
	assert.JSONEq(t, `[]`, string(res.Data["unmappedTagSources"]))
}
