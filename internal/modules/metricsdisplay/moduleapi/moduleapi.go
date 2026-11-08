// Package moduleapi implements the metrics-display artifact: the HTTP
// analytics action and the three streaming analytics endpoints. The collector
// state, the analytics history and the node map stay in the core; the artifact
// reads read-only records through the storage gateway and forwards the
// rendered payloads unchanged, so the wire shapes and the cadence of the
// removed in-core handlers stay identical.
//
// The package depends only on the standard library, the storage contract and
// modulekit, so cmd/plugins/metrics-display links it without importing Gin,
// GORM or the core analytics packages.
package moduleapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// Collections granted to the metrics-display artifact by its manifest.
const (
	AnalyticsCollection = storageapi.Collection("metrics/analytics")
	NodesCollection     = storageapi.Collection("metrics/nodes")
)

// Record IDs of the payloads the core renders for the artifact. They are the
// keys of the two read-only collections.
const (
	// HTTPInitRecord is the GET /api/analytic/init payload.
	HTTPInitRecord = "http-init"
	// WSStatRecord is one /api/analytic frame.
	WSStatRecord = "ws-stat"
	// WSIntroStatRecord is one stat-only /api/analytic/intro frame.
	WSIntroStatRecord = "ws-intro-stat"
	// WSIntroInfoRecord is the full /api/analytic/intro frame sent every
	// sixth tick.
	WSIntroInfoRecord = "ws-intro-info"
	// NodesSnapshotRecord is one /api/analytic/nodes frame.
	NodesSnapshotRecord = "snapshot"
)

const (
	// JSONContentType keeps the content type the in-core handlers produced.
	JSONContentType = "application/json; charset=utf-8"
	// StatInterval mirrors the one-second wait of the /api/analytic loop. The
	// core sampling itself takes about a second, as it always did.
	StatInterval = time.Second
	// IntroInterval mirrors the ten-second wait of the /api/analytic/intro
	// loop.
	IntroInterval = 10 * time.Second
	// NodesInterval mirrors the ten-second wait of the /api/analytic/nodes
	// loop.
	NodesInterval = 10 * time.Second
	// IntroFullInfoTicks is how many intro ticks a stat-only frame is sent
	// before a complete node information frame, matching the removed handler.
	IntroFullInfoTicks = 6
)

// AnalyticsInitPath is the HTTP endpoint the artifact serves.
const AnalyticsInitPath = "/api/analytic/init"

// Params is the HTTP action payload the core dispatches to the module.
type Params struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Query  string `json:"query"`
	Body   string `json:"body"`
	// ReadOnlyToken reports a service token without write scope. The analytics
	// API is read-only, so it does not change the answer.
	ReadOnlyToken bool `json:"read_only_token"`
	// Legacy reports that the request came through a claimed legacy prefix.
	Legacy bool `json:"legacy"`
}

// Response is one HTTP result. The artifact worker turns it into the typed
// response envelope the core understands.
type Response struct {
	Status      int
	ContentType string
	Body        []byte
}

// Server answers the analytics action and streams the analytics endpoints over
// a storage gateway client.
type Server struct {
	store storageapi.Store

	// The intervals are fields so a test can shorten them.
	statInterval  time.Duration
	introInterval time.Duration
	nodesInterval time.Duration
}

// New returns a server over store.
func New(store storageapi.Store) *Server {
	return &Server{
		store:         store,
		statInterval:  StatInterval,
		introInterval: IntroInterval,
		nodesInterval: NodesInterval,
	}
}

// NewFromEnv connects to the storage gateway the core exported.
func NewFromEnv() (*Server, error) {
	store, err := modulekit.StorageFromEnv()
	if err != nil {
		return nil, err
	}
	return New(store), nil
}

// Serve routes one HTTP action. Unknown paths answer 404 so a misrouted
// request never looks successful.
func (s *Server) Serve(ctx context.Context, params Params) Response {
	method := strings.ToUpper(params.Method)
	path := strings.TrimSuffix(params.Path, "/")
	if method != http.MethodGet || path != AnalyticsInitPath {
		return notFoundResponse()
	}
	record, err := s.store.Get(ctx, AnalyticsCollection, HTTPInitRecord)
	if err != nil {
		return storageErrorResponse(err)
	}
	return Response{Status: http.StatusOK, ContentType: JSONContentType, Body: record.Data}
}

// Stream writes the frames of one analytics WebSocket endpoint to out, one JSON
// document per line. It returns when ctx is cancelled, the writer fails or the
// path is unknown.
func (s *Server) Stream(ctx context.Context, path string, out io.Writer) error {
	switch strings.TrimSuffix(path, "/") {
	case "/api/analytic":
		return s.stream(ctx, AnalyticsCollection, s.statInterval, func(int) string {
			return WSStatRecord
		}, out)
	case "/api/analytic/intro":
		return s.stream(ctx, AnalyticsCollection, s.introInterval, func(tick int) string {
			if tick%IntroFullInfoTicks == 0 {
				return WSIntroInfoRecord
			}
			return WSIntroStatRecord
		}, out)
	case "/api/analytic/nodes":
		return s.stream(ctx, NodesCollection, s.nodesInterval, func(int) string {
			return NodesSnapshotRecord
		}, out)
	default:
		return fmt.Errorf("unknown analytics endpoint %q", path)
	}
}

// stream renders the first frame immediately and then one frame per interval.
// A storage failure skips the frame and retries on the next tick, like the
// removed loops logged the error and waited for the next one.
func (s *Server) stream(
	ctx context.Context,
	collection storageapi.Collection,
	interval time.Duration,
	recordID func(tick int) string,
	out io.Writer,
) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for tick := 0; ; tick++ {
		// A storage failure skips the frame; a closed output ends the stream so
		// the process does not spin on a dead pipe.
		if record, err := s.store.Get(ctx, collection, recordID(tick)); err == nil {
			if _, writeErr := out.Write(append(append([]byte(nil), record.Data...), '\n')); writeErr != nil {
				return writeErr
			}
		} else if ctx.Err() != nil {
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// ErrorResponse renders one error in the cosy shape with an explicit status.
func ErrorResponse(status int, message string) Response {
	return jsonResponse(status, map[string]any{
		"code":    status,
		"message": message,
	})
}

func notFoundResponse() Response {
	return jsonResponse(http.StatusNotFound, map[string]any{
		"code":    http.StatusNotFound,
		"message": "not found",
	})
}

func jsonResponse(status int, payload any) Response {
	body, err := json.Marshal(payload)
	if err != nil {
		return Response{
			Status:      http.StatusInternalServerError,
			ContentType: JSONContentType,
			Body:        []byte(`{"code":500,"message":"failed to encode response"}`),
		}
	}
	return Response{Status: status, ContentType: JSONContentType, Body: body}
}

// storageErrorResponse reports that the core did not expose the analytics
// collection, so the endpoint answers 503 instead of an empty payload.
func storageErrorResponse(err error) Response {
	return ErrorResponse(http.StatusServiceUnavailable, err.Error())
}
