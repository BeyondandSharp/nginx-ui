package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newTestServer builds a server with a temporary nginx configuration directory
// and injectable nginx control functions. Nothing in the tests runs nginx.
func newTestServer(t *testing.T) (*server, string) {
	t.Helper()
	confDir := t.TempDir()
	cfg := &agentConfig{
		ConfPath:           filepath.Join(t.TempDir(), "app.ini"),
		DataDir:            t.TempDir(),
		NginxConfigDir:     confDir,
		NginxReloadCmd:     "true",
		NginxRestartCmd:    "true",
		NginxPIDPath:       filepath.Join(confDir, "nginx.pid"),
		NginxAccessLogPath: filepath.Join(confDir, "logs", "access.log"),
		NginxErrorLogPath:  filepath.Join(confDir, "logs", "error.log"),
	}
	controller := newNginxController(cfg)
	controller.testFn = func() (string, error) {
		return "nginx: configuration file " + filepath.Join(confDir, "nginx.conf") + " test is successful", nil
	}
	controller.reloadFn = func() (string, error) { return "", nil }
	return &server{cfg: cfg, nginx: controller}, confDir
}

func writeTestFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func symlinkTestFile(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(link), err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

func doHandler(handler http.HandlerFunc, method, target string, body any) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			panic(err)
		}
		reader = bytes.NewReader(raw)
	}
	request := httptest.NewRequest(method, target, reader)
	recorder := httptest.NewRecorder()
	handler(recorder, request)
	return recorder
}

func decodeTestJSON[T any](t *testing.T, recorder *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(recorder.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode response %q: %v", recorder.Body.String(), err)
	}
	return value
}

// jsonKeys returns the top-level keys of a JSON object.
func jsonKeys(t *testing.T, raw []byte) map[string]bool {
	t.Helper()
	var value map[string]json.RawMessage
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode object %q: %v", raw, err)
	}
	keys := make(map[string]bool, len(value))
	for key := range value {
		keys[key] = true
	}
	return keys
}

func assertKeys(t *testing.T, raw []byte, expected ...string) {
	t.Helper()
	keys := jsonKeys(t, raw)
	for _, key := range expected {
		if !keys[key] {
			t.Fatalf("expected key %q in %s", key, raw)
		}
	}
}

func assertNoKeys(t *testing.T, raw []byte, unexpected ...string) {
	t.Helper()
	keys := jsonKeys(t, raw)
	for _, key := range unexpected {
		if keys[key] {
			t.Fatalf("unexpected key %q in %s", key, raw)
		}
	}
}

// dialTestWebSocket performs an RFC 6455 handshake against a test server and
// returns the connection plus a buffered reader positioned at the first frame.
func dialTestWebSocket(t *testing.T, rawURL string) (net.Conn, *bufio.Reader) {
	t.Helper()
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse websocket url: %v", err)
	}
	conn, err := net.DialTimeout("tcp", parsed.Host, 5*time.Second)
	if err != nil {
		t.Fatalf("dial websocket: %v", err)
	}
	key := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("random key: %v", err)
	}
	request := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		parsed.RequestURI(), parsed.Host, base64.StdEncoding.EncodeToString(key))
	if _, err := conn.Write([]byte(request)); err != nil {
		t.Fatalf("write handshake: %v", err)
	}
	reader := bufio.NewReader(conn)
	statusLine, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read handshake status: %v", err)
	}
	if !strings.Contains(statusLine, "101") {
		t.Fatalf("websocket handshake failed: %s", statusLine)
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read handshake headers: %v", err)
		}
		if line == "\r\n" {
			break
		}
	}
	return conn, reader
}

// readTestWSFrame reads one unmasked server frame.
func readTestWSFrame(t *testing.T, reader *bufio.Reader) []byte {
	t.Helper()
	header := make([]byte, 2)
	if _, err := io.ReadFull(reader, header); err != nil {
		t.Fatalf("read frame header: %v", err)
	}
	length := uint64(header[1] & 0x7F)
	switch length {
	case 126:
		extended := make([]byte, 2)
		if _, err := io.ReadFull(reader, extended); err != nil {
			t.Fatalf("read frame length: %v", err)
		}
		length = uint64(binary.BigEndian.Uint16(extended))
	case 127:
		extended := make([]byte, 8)
		if _, err := io.ReadFull(reader, extended); err != nil {
			t.Fatalf("read frame length: %v", err)
		}
		length = binary.BigEndian.Uint64(extended)
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(reader, payload); err != nil {
		t.Fatalf("read frame payload: %v", err)
	}
	return payload
}

func newTestLogger(writer io.Writer) *log.Logger {
	return log.New(writer, "", 0)
}
