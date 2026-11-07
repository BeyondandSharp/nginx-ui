package moduleio

import (
	"context"
	"errors"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/stretchr/testify/require"
)

func TestRunnersAreOptional(t *testing.T) {
	SetRunners(nil, nil)
	t.Cleanup(func() { SetRunners(nil, nil) })

	_, err := ReadFile(context.Background(), "files.read", map[string]any{"path": "/etc/nginx/nginx.conf"})
	require.ErrorIs(t, err, ErrUnavailable)
	_, err = Apply(context.Background(), agentapi.ApplyRequest{})
	require.ErrorIs(t, err, ErrUnavailable)
}

func TestRunnersDispatch(t *testing.T) {
	SetRunners(
		func(_ context.Context, action string, params map[string]any) ([]byte, error) {
			require.Equal(t, "files.read", action)
			return []byte("content"), nil
		},
		func(_ context.Context, request agentapi.ApplyRequest) ([]byte, error) {
			require.Len(t, request.Ops, 1)
			return []byte(`{"ok":true}`), nil
		},
	)
	t.Cleanup(func() { SetRunners(nil, nil) })

	raw, err := ReadFile(context.Background(), "files.read", nil)
	require.NoError(t, err)
	require.Equal(t, "content", string(raw))

	raw, err = Apply(context.Background(), agentapi.ApplyRequest{Ops: []agentapi.FileOp{{Type: agentapi.OpWrite, Path: "/etc/nginx/nginx.conf"}}})
	require.NoError(t, err)
	require.JSONEq(t, `{"ok":true}`, string(raw))

	failure := errors.New("module failed")
	SetRunners(nil, func(context.Context, agentapi.ApplyRequest) ([]byte, error) { return nil, failure })
	_, err = Apply(context.Background(), agentapi.ApplyRequest{})
	require.ErrorIs(t, err, failure)
}
