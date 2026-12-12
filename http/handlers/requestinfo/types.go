package requestinfo

import "strings"

const (
	UserTypeGuest UserType = "GUEST"
	UserTypeUser  UserType = "USER"
)

type RequestInfo struct {
	UserID    *string
	Purpose   *string
	RawToken  *string
	UserType  *UserType
	RemoteIP  *string
	UserAgent *string
	Roles     []string
}

// HasRole reports whether the request carries the given role. The comparison
// ignores case and surrounding spaces.
func (r RequestInfo) HasRole(role string) bool {
	role = strings.ToLower(strings.TrimSpace(role))
	if role == "" {
		return false
	}

	for _, have := range r.Roles {
		if have == role {
			return true
		}
	}

	return false
}

type UserType string

func (e UserType) IsValid() bool {
	switch e {
	case UserTypeUser, UserTypeGuest:
		return true
	}

	return false
}

func (e UserType) String() string {
	return string(e)
}
