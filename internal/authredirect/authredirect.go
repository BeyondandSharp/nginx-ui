// Package authredirect builds the frontend URLs an authentication callback
// returns to. External identity providers and the multi-factor pre-auth flow
// share the same SPA login page, so the URL shape lives in one place.
package authredirect

import (
	"net/url"
	"strings"
)

// callbackSuffix is trimmed from the configured provider callback so the user
// lands on the SPA login page instead of the API endpoint.
const callbackSuffix = "/api/oidc_callback"

// LoginWithQuery returns the SPA login URL with one query parameter in the
// fragment. An unparsable redirect falls back to a relative login route.
func LoginWithQuery(redirectUri, key, value string) string {
	return loginURL(redirectUri, url.Values{key: []string{value}})
}

// LoginError returns the SPA login URL with an sso_error message.
func LoginError(redirectUri, message string) string {
	return loginURL(redirectUri, url.Values{"sso_error": []string{message}})
}

func loginURL(redirectUri string, query url.Values) string {
	parsed, err := url.Parse(redirectUri)
	if err != nil {
		return "/#/login?" + query.Encode()
	}
	basePath := strings.TrimSuffix(parsed.Path, callbackSuffix)
	if basePath == "" {
		basePath = "/"
	}
	parsed.Path = basePath
	parsed.RawQuery = ""
	parsed.Fragment = "/login?" + query.Encode()
	return parsed.String()
}
