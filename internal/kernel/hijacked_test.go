package kernel

import (
	"context"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// hijackTestServer starts a real HTTP server whose handler takes the
// connection over and keeps serving it until the connection closes, the way a
// WebSocket handler does. It is not httptest.Server, so Server.Shutdown has the
// same semantics as in production.
func hijackTestServer(t *testing.T, tracker *HijackedConnTracker) (
	srv *http.Server, addr net.Addr, hijacked <-chan struct{}, handlerDone <-chan struct{},
) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	hijackedCh := make(chan struct{})
	doneCh := make(chan struct{})
	var once sync.Once

	srv = &http.Server{Handler: tracker.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, hijackErr := w.(http.Hijacker).Hijack()
		if hijackErr != nil {
			t.Errorf("hijack: %v", hijackErr)
			once.Do(func() { close(hijackedCh) })
			close(doneCh)
			return
		}
		once.Do(func() { close(hijackedCh) })
		// Serve the connection until its peer or the process closes it.
		_, _ = io.Copy(io.Discard, conn)
		_ = conn.Close()
		close(doneCh)
	}))}

	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		tracker.CloseAll()
		_ = srv.Close()
		<-serveDone
	})

	return srv, ln.Addr(), hijackedCh, doneCh
}

func dialHijack(t *testing.T, addr net.Addr) net.Conn {
	t.Helper()

	conn, err := net.Dial("tcp", addr.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	_, err = conn.Write([]byte("GET / HTTP/1.1\r\nHost: hijack-test\r\n\r\n"))
	require.NoError(t, err)
	return conn
}

// TestHijackedConnectionOutlivesServerShutdown is the regression this tracker
// exists for: a graceful HTTP server shutdown returns while the hijacked
// connection is still being served. A process that must wait for its
// connections to close (the risefront parent) would never return unless the
// tracker closes them afterwards.
func TestHijackedConnectionOutlivesServerShutdown(t *testing.T) {
	tracker := NewHijackedConnTracker()
	srv, addr, hijacked, handlerDone := hijackTestServer(t, tracker)
	client := dialHijack(t, addr)
	<-hijacked
	require.Equal(t, 1, tracker.Len())

	shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.NoError(t, srv.Shutdown(shutdownCtx))

	select {
	case <-handlerDone:
		t.Fatal("hijacked connection was closed by the graceful server shutdown")
	default:
	}
	require.Equal(t, 1, tracker.Len(), "tracker must still own the hijacked connection")

	// Closing the tracked connections lets the handler return, which is what
	// unblocks the risefront parent's drain.
	tracker.CloseAll()
	select {
	case <-handlerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("handler still running after CloseAll")
	}
	require.Eventually(t, func() bool { return tracker.Len() == 0 }, 2*time.Second, 10*time.Millisecond)

	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	_, err := client.Read(make([]byte, 1))
	require.Error(t, err, "client must observe the closed connection")
}

func TestCloseAllIsIdempotentAndRefusesNewHijacks(t *testing.T) {
	tracker := NewHijackedConnTracker()
	tracker.CloseAll()
	tracker.CloseAll()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	var hijackErr error
	hijackAttempted := make(chan struct{})
	srv := &http.Server{Handler: tracker.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _, hijackErr = w.(http.Hijacker).Hijack()
		close(hijackAttempted)
	}))}
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		<-serveDone
	})

	conn := dialHijack(t, ln.Addr())
	<-hijackAttempted
	require.ErrorIs(t, hijackErr, errServerShuttingDown)
	require.Equal(t, 0, tracker.Len(),
		"a hijack after CloseAll must not leave a tracked connection behind")
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	_, err = conn.Read(make([]byte, 1))
	require.Error(t, err, "the refused hijack must close the connection")
}

func TestHandlerCloseForgetsConnection(t *testing.T) {
	tracker := NewHijackedConnTracker()
	_, addr, hijacked, _ := hijackTestServer(t, tracker)
	conn := dialHijack(t, addr)
	<-hijacked
	require.Equal(t, 1, tracker.Len())

	require.NoError(t, conn.Close())
	require.Eventually(t, func() bool { return tracker.Len() == 0 }, 2*time.Second, 10*time.Millisecond)
}
