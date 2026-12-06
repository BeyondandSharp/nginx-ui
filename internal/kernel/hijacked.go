package kernel

import (
	"bufio"
	"errors"
	"net"
	"net/http"
	"sync"
)

// errServerShuttingDown is returned to a handler that tries to take over a
// connection after CloseAll, so the handler aborts instead of serving a
// connection that is being torn down.
var errServerShuttingDown = errors.New("server is shutting down")

// HijackedConnTracker remembers connections that handlers took over through
// http.Hijacker (WebSockets in practice). net/http's Server.Shutdown leaves
// hijacked connections alone by design: the server stops tracking them once a
// handler takes them over.
//
// Nginx UI's process lifecycle makes that a hang: the risefront parent only
// returns from runParent once every forwarded connection is closed, while the
// OpenRC unit waits a bounded time before SIGKILL. Closing the hijacked
// connections explicitly lets the parent finish its drain and the process exit
// in the graceful path instead of being killed.
type HijackedConnTracker struct {
	mu     sync.Mutex
	conns  map[*trackedConn]struct{}
	closed bool
}

// NewHijackedConnTracker creates an empty tracker.
func NewHijackedConnTracker() *HijackedConnTracker {
	return &HijackedConnTracker{conns: make(map[*trackedConn]struct{})}
}

// Handler wraps next so every connection it hijacks is tracked until the
// handler closes it.
func (t *HijackedConnTracker) Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&hijackTrackingWriter{ResponseWriter: w, tracker: t}, r)
	})
}

// CloseAll closes every tracked connection and refuses new hijacks. It is safe
// to call more than once and from concurrent goroutines.
func (t *HijackedConnTracker) CloseAll() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	conns := make([]*trackedConn, 0, len(t.conns))
	for conn := range t.conns {
		conns = append(conns, conn)
	}
	t.conns = make(map[*trackedConn]struct{})
	t.mu.Unlock()

	for _, conn := range conns {
		_ = conn.Close()
	}
}

// Len reports how many hijacked connections are still open. It is meant for
// tests and diagnostics.
func (t *HijackedConnTracker) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.conns)
}

func (t *HijackedConnTracker) track(conn net.Conn) (net.Conn, error) {
	tracked := &trackedConn{Conn: conn, tracker: t}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, errServerShuttingDown
	}
	t.conns[tracked] = struct{}{}
	return tracked, nil
}

func (t *HijackedConnTracker) forget(conn *trackedConn) {
	t.mu.Lock()
	delete(t.conns, conn)
	t.mu.Unlock()
}

// trackedConn removes itself from the tracker when its owner closes it.
type trackedConn struct {
	net.Conn
	tracker *HijackedConnTracker
}

func (c *trackedConn) Close() error {
	c.tracker.forget(c)
	return c.Conn.Close()
}

// hijackTrackingWriter keeps the ResponseWriter behavior transparent: gin and
// gorilla/websocket assert these interfaces on the writer they receive.
type hijackTrackingWriter struct {
	http.ResponseWriter
	tracker *HijackedConnTracker
}

// Unwrap lets http.ResponseController reach the wrapped writer.
func (w *hijackTrackingWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *hijackTrackingWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	conn, rw, err := hijacker.Hijack()
	if err != nil {
		return nil, rw, err
	}
	tracked, err := w.tracker.track(conn)
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return tracked, rw, nil
}

func (w *hijackTrackingWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// CloseNotify preserves the deprecated interface gin asserts without a
// comma-ok check on its wrapped writer.
//
//nolint:staticcheck // required to keep the wrapped ResponseWriter transparent.
func (w *hijackTrackingWriter) CloseNotify() <-chan bool {
	if notifier, ok := w.ResponseWriter.(http.CloseNotifier); ok {
		return notifier.CloseNotify()
	}
	return nil
}

func (w *hijackTrackingWriter) Push(target string, opts *http.PushOptions) error {
	if pusher, ok := w.ResponseWriter.(http.Pusher); ok {
		return pusher.Push(target, opts)
	}
	return http.ErrNotSupported
}
