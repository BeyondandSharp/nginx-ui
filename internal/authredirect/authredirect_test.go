package authredirect

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoginWithQueryTrimsCallbackPath(t *testing.T) {
	got := LoginWithQuery("https://ui.example.com/api/oidc_callback", "oidc_token", "a b")
	require.Equal(t, "https://ui.example.com/#/login?oidc_token=a+b", got)
}

func TestLoginWithQueryFallsBackToRelativeLogin(t *testing.T) {
	got := LoginWithQuery("://bad url", "mfa_pre_auth", "id")
	require.Equal(t, "/#/login?mfa_pre_auth=id", got)
}

func TestLoginError(t *testing.T) {
	got := LoginError("https://ui.example.com/api/oidc_callback", "sso failed")
	require.Equal(t, "https://ui.example.com/#/login?sso_error=sso+failed", got)
}
