package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/0xJacky/Nginx-UI/internal/upstream/probe"
)

const (
	// maxProbeSockets bounds one probe request, matching the controller side.
	maxProbeSockets = 256
	// maxProbeBodyBytes bounds the JSON body. 256 sockets cannot get close to
	// this, but a malformed client should not be able to stream forever.
	maxProbeBodyBytes = 1 << 20
	// probeOverallTimeout bounds the whole request so a large batch cannot pin
	// a handler for minutes.
	probeOverallTimeout = 15 * time.Second
)

type probeRequest struct {
	Sockets []string `json:"sockets"`
}

// handleProbe probes upstream sockets from the nginx host itself. The
// controller cannot do this reliably: backend targets are often loopback
// addresses or Unix sockets that only exist on the node.
//
// See design/sites-upstream.md §4.4.
func (s *server) handleProbe(w http.ResponseWriter, r *http.Request) {
	body := http.MaxBytesReader(w, r.Body, maxProbeBodyBytes)
	var request probeRequest
	if err := json.NewDecoder(body).Decode(&request); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusRequestEntityTooLarge,
				apiError("probe", 41300, "probe request body is too large"))
			return
		}
		writeJSON(w, http.StatusBadRequest, apiError("probe", 40000, "invalid probe request"))
		return
	}
	if len(request.Sockets) > maxProbeSockets {
		writeJSON(w, http.StatusRequestEntityTooLarge,
			apiError("probe", 41300, "too many sockets to probe: limit is {0}", strconv.Itoa(maxProbeSockets)))
		return
	}

	sockets := make([]string, 0, len(request.Sockets))
	seen := make(map[string]struct{}, len(request.Sockets))
	for _, raw := range request.Sockets {
		socket, ok := normalizeProbeSocket(raw)
		if !ok {
			// Unrecognized entries are ignored: the controller may send a mix
			// of upstream addresses and directives it could not parse.
			continue
		}
		if _, duplicate := seen[socket]; duplicate {
			continue
		}
		seen[socket] = struct{}{}
		sockets = append(sockets, socket)
	}

	ctx, cancel := context.WithTimeout(r.Context(), probeOverallTimeout)
	defer cancel()
	results := probeSockets(ctx, sockets)
	if results == nil {
		results = map[string]*probe.Status{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// normalizeProbeSocket accepts the address forms an nginx upstream can use and
// rejects everything else. It does not dial.
func normalizeProbeSocket(raw string) (string, bool) {
	socket := strings.TrimSpace(raw)
	if socket == "" || !utf8.ValidString(socket) || strings.ContainsRune(socket, 0) {
		return "", false
	}
	if strings.ContainsAny(socket, " \t\r\n") {
		return "", false
	}
	if path, ok := strings.CutPrefix(socket, "unix:"); ok {
		if path == "" || !acceptsProbeSocketPath(path) {
			return "", false
		}
		return socket, true
	}
	if acceptsProbeSocketPath(socket) {
		// Unix sockets are normally spelled `unix:/path`, but nginx accepts a
		// bare path in an upstream server directive as well. On Windows the
		// accepted local paths also include named pipes and UNC paths.
		return socket, true
	}
	host, port, err := net.SplitHostPort(socket)
	if err != nil || host == "" {
		return "", false
	}
	parsed, err := strconv.Atoi(port)
	if err != nil || parsed <= 0 || parsed > 65535 {
		return "", false
	}
	return socket, true
}
