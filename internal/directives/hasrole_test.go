package directives_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/gqlerror"

	"github.com/weeb-vip/scraper-api/http/handlers/requestinfo"
	"github.com/weeb-vip/scraper-api/internal/directives"
)

// contextWithHeaders runs the real requestinfo middleware over a request with
// the given headers and returns the context it builds.
func contextWithHeaders(t *testing.T, headers map[string]string) context.Context {
	t.Helper()

	req := httptest.NewRequest(http.MethodPost, "/graphql", nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	var ctx context.Context
	requestinfo.Handler()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		ctx = r.Context()
	})).ServeHTTP(httptest.NewRecorder(), req)
	require.NotNil(t, ctx)

	return ctx
}

func TestHasRole(t *testing.T) {
	cases := []struct {
		name     string
		headers  map[string]string
		role     string
		wantCode string
	}{
		{"no user", map[string]string{"x-user-roles": "admin"}, "admin", directives.CodeUnauthorized},
		{"user without roles", map[string]string{"x-user-id": "user_1"}, "admin", directives.CodeForbidden},
		{"wrong role", map[string]string{"x-user-id": "user_1", "x-user-roles": "moderator"}, "admin", directives.CodeForbidden},
		{"right role", map[string]string{"x-user-id": "user_1", "x-user-roles": "admin"}, "admin", ""},
		{"spaces and case in header", map[string]string{"x-user-id": "user_1", "x-user-roles": " Moderator , ADMIN "}, "admin", ""},
		{"case in directive argument", map[string]string{"x-user-id": "user_1", "x-user-roles": "admin"}, "Admin", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			next := func(ctx context.Context) (interface{}, error) {
				called = true
				return "ok", nil
			}

			res, err := directives.HasRole(contextWithHeaders(t, tc.headers), nil, next, tc.role)

			if tc.wantCode == "" {
				require.NoError(t, err)
				assert.True(t, called)
				assert.Equal(t, "ok", res)
				return
			}

			require.Error(t, err)
			assert.False(t, called, "resolver must not run")
			assert.Nil(t, res)
			var gqlErr *gqlerror.Error
			require.ErrorAs(t, err, &gqlErr)
			assert.Equal(t, tc.wantCode, gqlErr.Extensions["code"])
		})
	}
}

func TestGetDirectivesWiresHasRole(t *testing.T) {
	assert.NotNil(t, directives.GetDirectives().HasRole)
}
