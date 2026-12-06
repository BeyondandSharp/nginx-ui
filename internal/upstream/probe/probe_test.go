package probe

import (
	"net"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
)

func TestPlainTCPAndUnix(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen closed: %v", err)
	}
	closedSocket := closed.Addr().String()
	_ = closed.Close()

	socketPath := filepath.Join(t.TempDir(), "probe.sock")
	unixListener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	t.Cleanup(func() { _ = unixListener.Close() })

	tcpSocket := listener.Addr().String()
	results := Plain([]string{tcpSocket, closedSocket, "unix:" + socketPath})
	if !results[tcpSocket].Online {
		t.Fatalf("tcp result = %+v", results[tcpSocket])
	}
	if results[closedSocket].Online {
		t.Fatalf("closed tcp result = %+v", results[closedSocket])
	}
	if !results["unix:"+socketPath].Online {
		t.Fatalf("unix result = %+v", results["unix:"+socketPath])
	}
}

func TestTLSAndPlainFallback(t *testing.T) {
	tlsServer := httptest.NewTLSServer(nil)
	t.Cleanup(tlsServer.Close)
	tlsURL, _ := url.Parse(tlsServer.URL)
	tlsHost, tlsPort, _ := net.SplitHostPort(tlsURL.Host)

	plainServer := httptest.NewServer(nil)
	t.Cleanup(plainServer.Close)
	plainURL, _ := url.Parse(plainServer.URL)
	plainHost, plainPort, _ := net.SplitHostPort(plainURL.Host)

	results := TLS([]Target{
		{Host: tlsHost, Port: tlsPort},
		{Host: plainHost, Port: plainPort},
	})
	if !results[Address(tlsHost, tlsPort)].Online {
		t.Fatalf("tls result = %+v", results[Address(tlsHost, tlsPort)])
	}
	// The plain HTTP server cannot complete a TLS handshake; the probe falls
	// back to TCP reachability instead of reporting it offline.
	if !results[Address(plainHost, plainPort)].Online {
		t.Fatalf("plain fallback result = %+v", results[Address(plainHost, plainPort)])
	}
}

func TestAddress(t *testing.T) {
	cases := map[string]struct {
		host, port string
		want       string
	}{
		"ipv4":        {"127.0.0.1", "80", "127.0.0.1:80"},
		"hostname":    {"luci", "80", "luci:80"},
		"ipv6":        {"::1", "443", "[::1]:443"},
		"ipv6bracket": {"[::1]", "443", "[::1]:443"},
	}
	for name, tc := range cases {
		if got := Address(tc.host, tc.port); got != tc.want {
			t.Fatalf("%s: Address = %q, want %q", name, got, tc.want)
		}
	}
}
