package plugins

import (
	"context"
	"io"
)

// EnsureLocalTerminal installs the terminal module when the distribution
// bundles it.
func EnsureLocalTerminal(ctx context.Context) error {
	return ensureLocalModule(ctx, "nginx-terminal")
}

// RunLocalTerminal runs the terminal module as a duplex process. The caller
// bridges the process pipes to its transport.
func RunLocalTerminal(ctx context.Context, stdin io.Reader, stdout io.Writer) error {
	h, err := getHost()
	if err != nil {
		return err
	}
	if err := EnsureLocalTerminal(ctx); err != nil {
		return err
	}
	return h.RunDuplex(ctx, "nginx-terminal", stdin, stdout)
}
