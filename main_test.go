package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/kernel"
	"github.com/stretchr/testify/require"
)

// hijackForTest opens one HTTP connection, lets the handler take it over and
// returns the client side. The server does not close hijacked connections, so
// it stays open until the tracker or the test closes it.
func hijackForTest(t *testing.T, tracker *kernel.HijackedConnTracker) net.Conn {
	t.Helper()

	hijacked := make(chan struct{})
	srv := httptest.NewServer(tracker.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, err := w.(http.Hijacker).Hijack(); err != nil {
			t.Errorf("hijack: %v", err)
		}
		close(hijacked)
	})))
	t.Cleanup(srv.Close)

	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	_, err = conn.Write([]byte("GET / HTTP/1.1\r\nHost: hijack-test\r\n\r\n"))
	require.NoError(t, err)

	<-hijacked
	return conn
}

// TestCloseHijackedOnTerminationClosesOnSignal covers SIGTERM/SIGINT: the
// signal context is cancelled, the process is going away, and the hijacked
// connections must be released so the risefront parent can finish its drain.
func TestCloseHijackedOnTerminationClosesOnSignal(t *testing.T) {
	tracker := kernel.NewHijackedConnTracker()
	conn := hijackForTest(t, tracker)
	require.Equal(t, 1, tracker.Len())

	signalCtx, cancel := context.WithCancel(context.Background())
	cancel()

	require.True(t, closeHijackedOnTermination(signalCtx, tracker))
	require.Equal(t, 0, tracker.Len())

	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	_, err := conn.Read(make([]byte, 1))
	require.Error(t, err, "the client must observe the closed connection")
}

// TestCloseHijackedOnTerminationKeepsHandoverConnections covers a risefront
// handover (SIGUSR1 or risefront.Restart): the signal context is still alive,
// the process stays up as the connection proxy for its successor, and the
// existing WebSocket connections must keep being served.
func TestCloseHijackedOnTerminationKeepsHandoverConnections(t *testing.T) {
	tracker := kernel.NewHijackedConnTracker()
	conn := hijackForTest(t, tracker)
	require.Equal(t, 1, tracker.Len())

	require.False(t, closeHijackedOnTermination(context.Background(), tracker))
	require.Equal(t, 1, tracker.Len())

	_ = conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	_, err := conn.Read(make([]byte, 1))
	require.True(t, errors.Is(err, os.ErrDeadlineExceeded),
		"the hijacked connection must stay open during a handover, got: %v", err)
}

func TestCloseHijackedOnTerminationNilTracker(t *testing.T) {
	signalCtx, cancel := context.WithCancel(context.Background())
	cancel()

	require.False(t, closeHijackedOnTermination(signalCtx, nil))
}
