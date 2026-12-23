// Package probe implements the TCP, Unix socket and TLS reachability checks
// used to report upstream availability.
//
// It is a leaf package: it imports only the standard library so both the
// controller (internal/upstream) and the standalone agent (cmd/agent) can use
// it without pulling in the database, the models or the upstream parser.
package probe

import (
	"context"
	"crypto/tls"
	"net"
	"strings"
	"sync"
	"time"
)

// MaxTimeout bounds a single socket probe.
const MaxTimeout = 5 * time.Second

// MaxConcurrentWorker bounds how many sockets are probed at once.
const MaxConcurrentWorker = 10

// Status is the availability result of one socket. Latency is in milliseconds.
type Status struct {
	Online  bool    `json:"online"`
	Latency float32 `json:"latency"`
	// ProbeKind is the plugin probe kind behind the result, empty for the
	// built-in connect.
	ProbeKind string `json:"probe_kind,omitempty"`
	// Message is what the probe reported.
	Message string `json:"message,omitempty"`
	// CheckFailed marks a check that could not run, for example because its
	// plugin is disabled, as opposed to a server that is down.
	CheckFailed bool `json:"check_failed,omitempty"`
}

// Target is an upstream backend that requires a TLS handshake to probe.
type Target struct {
	Host string
	Port string
}

// Address formats a host/port pair the way an nginx upstream spells it,
// bracketing IPv6 addresses when needed.
func Address(host, port string) string {
	if strings.Contains(host, ":") {
		if !strings.HasPrefix(host, "[") {
			return "[" + host + "]:" + port
		}
		return host + ":" + port
	}
	return host + ":" + port
}

// TCP dials socket over TCP once and reports whether it connected, plus the
// latency in milliseconds. It is the building block internal/upstream uses for
// its single-socket dials.
func TCP(socket string) (float32, bool) {
	start := time.Now()
	conn, err := net.DialTimeout("tcp", socket, MaxTimeout)
	if err != nil {
		return 0, false
	}
	_ = conn.Close()
	return float32(time.Since(start)) / float32(time.Millisecond), true
}

// Unix dials a Unix socket once. nginx spells the path `unix:/run/x.sock`; the
// scheme prefix is dropped here.
func Unix(socket string) (float32, bool) {
	path := strings.TrimPrefix(socket, "unix:")
	start := time.Now()
	conn, err := net.DialTimeout("unix", path, MaxTimeout)
	if err != nil {
		return 0, false
	}
	_ = conn.Close()
	return float32(time.Since(start)) / float32(time.Millisecond), true
}

// Plain probes plain TCP and Unix sockets. Every recognized socket gets an
// entry, so callers can treat a missing entry as "not probed".
func Plain(sockets []string) map[string]*Status {
	return PlainContext(context.Background(), sockets)
}

// PlainContext is Plain with a caller-supplied deadline. Sockets that were not
// started before the deadline are omitted from the result.
func PlainContext(ctx context.Context, sockets []string) map[string]*Status {
	result := make(map[string]*Status, len(sockets))
	wg := sync.WaitGroup{}
	workers := make(chan struct{}, MaxConcurrentWorker)

	for _, socket := range sockets {
		select {
		case workers <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return result
		}
		status := &Status{}
		result[socket] = status
		wg.Add(1)
		go probePlainSocket(ctx, workers, &wg, socket, status)
	}
	wg.Wait()
	return result
}

func probePlainSocket(ctx context.Context, workers chan struct{}, wg *sync.WaitGroup,
	socket string, status *Status,
) {
	defer func() {
		wg.Done()
		<-workers
	}()

	start := time.Now()
	tcpConn, tcpErr := (&net.Dialer{Timeout: MaxTimeout}).DialContext(ctx, "tcp", socket)
	tcpLatency := float32(time.Since(start)) / float32(time.Millisecond)
	if tcpErr == nil {
		_ = tcpConn.Close()
		status.Online = true
		status.Latency = tcpLatency
		return
	}

	// nginx spells a unix socket upstream as `unix:/run/php-fpm.sock`, and the
	// parsed target carries that spelling through to here, so the scheme prefix
	// has to be dropped before the rest is used as a filesystem path.
	path := strings.TrimPrefix(socket, "unix:")
	start = time.Now()
	unixConn, unixErr := (&net.Dialer{Timeout: MaxTimeout}).DialContext(ctx, "unix", path)
	if unixErr != nil {
		return
	}
	_ = unixConn.Close()
	status.Online = true
	status.Latency = float32(time.Since(start)) / float32(time.Millisecond)
}

// TLS probes targets that terminate TLS. The certificate is intentionally not
// verified: this is a reachability check, not a policy check.
func TLS(targets []Target) map[string]*Status {
	return TLSContext(context.Background(), targets)
}

// TLSContext is TLS with a caller-supplied deadline.
func TLSContext(ctx context.Context, targets []Target) map[string]*Status {
	result := make(map[string]*Status, len(targets))
	wg := sync.WaitGroup{}
	workers := make(chan struct{}, MaxConcurrentWorker)

	for _, target := range targets {
		select {
		case workers <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return result
		}
		address := Address(target.Host, target.Port)
		status := &Status{}
		result[address] = status
		wg.Add(1)
		go probeTLSTarget(ctx, workers, &wg, target, address, status)
	}
	wg.Wait()
	return result
}

func probeTLSTarget(ctx context.Context, workers chan struct{}, wg *sync.WaitGroup,
	target Target, address string, status *Status,
) {
	defer func() {
		wg.Done()
		<-workers
	}()

	start := time.Now()
	dialer := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: MaxTimeout},
		// Availability checks validate that the endpoint can negotiate TLS.
		// They do not duplicate the certificate validation performed by the
		// real proxy request, which may use a private CA or an IP address.
		Config: &tls.Config{
			InsecureSkipVerify: true, //nolint:gosec
			ServerName:         target.Host,
		},
	}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err == nil {
		_ = conn.Close()
		status.Online = true
		status.Latency = float32(time.Since(start)) / float32(time.Millisecond)
		return
	}

	// Some HTTPS backends intentionally reject generic probe handshakes (for
	// example mTLS-only policies). Fall back to plain TCP reachability so the
	// availability check still reflects whether the socket is up.
	tcpConn, tcpErr := (&net.Dialer{Timeout: MaxTimeout}).DialContext(ctx, "tcp", address)
	if tcpErr != nil {
		return
	}
	_ = tcpConn.Close()
	status.Online = true
	status.Latency = float32(time.Since(start)) / float32(time.Millisecond)
}
