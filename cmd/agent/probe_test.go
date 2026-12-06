package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/upstream/probe"
)

type probeResponse struct {
	Results map[string]probe.Status `json:"results"`
}

func TestProbeTCPUnixAndInvalid(t *testing.T) {
	s, _ := newTestServer(t)

	tcpListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	t.Cleanup(func() { _ = tcpListener.Close() })
	tcpSocket := tcpListener.Addr().String()

	closedListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen closed: %v", err)
	}
	closedSocket := closedListener.Addr().String()
	_ = closedListener.Close()

	socketPath := filepath.Join(t.TempDir(), "probe.sock")
	unixListener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	t.Cleanup(func() { _ = unixListener.Close() })

	recorder := doHandler(s.handleProbe, http.MethodPost, "/api/agent/probe", map[string]any{
		"sockets": []string{
			tcpSocket,
			closedSocket,
			"unix:" + socketPath,
			"not a socket",
			"",
			"127.0.0.1:70000",
			tcpSocket, // duplicate is collapsed
		},
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var response probeResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode probe: %v", err)
	}
	if status := response.Results[tcpSocket]; !status.Online {
		t.Fatalf("tcp result = %+v", status)
	}
	if status := response.Results[closedSocket]; status.Online {
		t.Fatalf("closed tcp should be offline: %+v", status)
	}
	if status := response.Results["unix:"+socketPath]; !status.Online {
		t.Fatalf("unix result = %+v", status)
	}
	if len(response.Results) != 3 {
		t.Fatalf("unexpected results: %+v", response.Results)
	}
}

func TestProbeLimitsAndBadBody(t *testing.T) {
	s, _ := newTestServer(t)

	sockets := make([]string, maxProbeSockets+1)
	for index := range sockets {
		sockets[index] = "127.0.0.1:" + strconv.Itoa(1+index)
	}
	recorder := doHandler(s.handleProbe, http.MethodPost, "/api/agent/probe", map[string]any{"sockets": sockets})
	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("too many sockets: status = %d", recorder.Code)
	}

	request := httptest.NewRequest(http.MethodPost, "/api/agent/probe", bytes.NewReader([]byte("{not json")))
	bad := httptest.NewRecorder()
	s.handleProbe(bad, request)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("bad body: status = %d", bad.Code)
	}
}

func TestNormalizeProbeSocket(t *testing.T) {
	valid := []string{
		"127.0.0.1:8080",
		"luci:80",
		"[::1]:443",
		"unix:/run/php-fpm.sock",
		"/run/php-fpm.sock",
	}
	for _, socket := range valid {
		if _, ok := normalizeProbeSocket(socket); !ok {
			t.Fatalf("expected %q to be accepted", socket)
		}
	}
	invalid := []string{
		"",
		"luci",
		"luci:",
		":80",
		"luci:notaport",
		"luci:70000",
		"unix:",
		"unix:relative.sock",
		"has space:80",
		"127.0.0.1:80 extra",
	}
	for _, socket := range invalid {
		if _, ok := normalizeProbeSocket(socket); ok {
			t.Fatalf("expected %q to be rejected", socket)
		}
	}
}
