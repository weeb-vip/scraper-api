package directives

import (
	"context"
	"fmt"

	"github.com/99designs/gqlgen/graphql"
	"github.com/vektah/gqlparser/v2/gqlerror"

	"github.com/weeb-vip/scraper-api/http/handlers/requestinfo"
)

const (
	CodeUnauthorized = "UNAUTHORIZED"
	CodeForbidden    = "FORBIDDEN"
)

// HasRole implements @hasRole(role: String!). The roles come from the
// x-user-roles header, which gateway-proxy sets only from a verified token.
// No user is UNAUTHORIZED (the same "Access denied" as @Authenticated, now
// with a code); a user without the role is FORBIDDEN.
func HasRole(ctx context.Context, _ interface{}, next graphql.Resolver, role string) (interface{}, error) {
	req := requestinfo.FromContext(ctx)

	if req.UserID == nil {
		return nil, codedError("Access denied", CodeUnauthorized)
	}

	if !req.HasRole(role) {
		return nil, codedError(fmt.Sprintf("Forbidden: requires role %q", role), CodeForbidden)
	}

	return next(ctx)
}

func codedError(message, code string) *gqlerror.Error {
	return &gqlerror.Error{
		Message:    message,
		Extensions: map[string]interface{}{"code": code},
	}
}
