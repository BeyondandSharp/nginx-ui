package agent

import (
	"context"

	"github.com/0xJacky/Nginx-UI/internal/nodeauth/signing"
)

type principalContextKey struct{}

func withPrincipal(ctx context.Context, principal *signing.Principal) context.Context {
	return context.WithValue(ctx, principalContextKey{}, principal)
}

func principalFromContext(ctx context.Context) (*signing.Principal, bool) {
	principal, ok := ctx.Value(principalContextKey{}).(*signing.Principal)
	return principal, ok && principal != nil
}
