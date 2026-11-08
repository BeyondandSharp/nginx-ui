package moduleapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// fakeStore serves fixed records keyed by "<collection>/<id>".
type fakeStore struct {
	mu      sync.Mutex
	records map[string]storageapi.Record
	err     error
}

func (f *fakeStore) Get(_ context.Context, collection storageapi.Collection, id string) (storageapi.Record, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return storageapi.Record{}, f.err
	}
	record, ok := f.records[string(collection)+"/"+id]
	if !ok {
		return storageapi.Record{}, &storageapi.Error{Code: storageapi.CodeNotFound, Message: "record not found"}
	}
	return record, nil
}

func (f *fakeStore) List(context.Context, storageapi.Query) (storageapi.Page, error) {
	return storageapi.Page{}, &storageapi.Error{Code: storageapi.CodeUnsupported}
}

func (f *fakeStore) Count(context.Context, storageapi.Query) (int64, error) {
	return 0, &storageapi.Error{Code: storageapi.CodeUnsupported}
}

func (f *fakeStore) Put(context.Context, storageapi.Record) (storageapi.Record, error) {
	return storageapi.Record{}, &storageapi.Error{Code: storageapi.CodeUnsupported}
}

func (f *fakeStore) Delete(context.Context, storageapi.Collection, string, *uint64) error {
	return &storageapi.Error{Code: storageapi.CodeUnsupported}
}

func (f *fakeStore) Batch(context.Context, string, []storageapi.Mutation) error {
	return &storageapi.Error{Code: storageapi.CodeUnsupported}
}

func newFakeServer() *Server {
	records := map[string]storageapi.Record{}
	for collection, ids := range map[storageapi.Collection][]string{
		AnalyticsCollection: {HTTPInitRecord, WSStatRecord, WSIntroStatRecord, WSIntroInfoRecord},
		NodesCollection:     {NodesSnapshotRecord},
	} {
		for _, id := range ids {
			body, _ := json.Marshal(map[string]string{"record": id})
			records[string(collection)+"/"+id] = storageapi.Record{
				ID: id, Collection: collection, Version: 1, Data: body,
			}
		}
	}
	server := New(&fakeStore{records: records})
	server.statInterval = time.Millisecond
	server.introInterval = time.Millisecond
	server.nodesInterval = time.Millisecond
	return server
}

func TestServeAnalyticsInit(t *testing.T) {
	server := newFakeServer()
	response := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/analytic/init"})
	if response.Status != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", response.Status, response.Body)
	}
	var payload map[string]string
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["record"] != HTTPInitRecord {
		t.Fatalf("unexpected payload %s", response.Body)
	}

	response = server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/analytic/nodes"})
	if response.Status != http.StatusNotFound {
		t.Fatalf("an unknown HTTP path must answer 404, got %d", response.Status)
	}

	// A storage failure answers 503 so the UI can report the core analytics
	// collection as unavailable instead of rendering an empty page.
	failing := New(&fakeStore{err: &storageapi.Error{Code: storageapi.CodeUnavailable, Message: "offline"}})
	response = failing.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/analytic/init"})
	if response.Status != http.StatusServiceUnavailable {
		t.Fatalf("a missing provider must answer 503, got %d", response.Status)
	}
}

// lineWriter records every frame and stops the stream once want lines arrived.
type lineWriter struct {
	mu     sync.Mutex
	buffer bytes.Buffer
	lines  int
	want   int
	cancel context.CancelFunc
	done   chan struct{}
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.buffer.Write(p)
	w.lines += bytes.Count(p, []byte("\n"))
	if w.lines >= w.want && w.cancel != nil {
		w.cancel()
		w.cancel = nil
		close(w.done)
	}
	return n, err
}

func (w *lineWriter) frames(t *testing.T) []map[string]string {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	raw := bytes.Split(bytes.TrimSpace(w.buffer.Bytes()), []byte("\n"))
	frames := make([]map[string]string, 0, len(raw))
	for _, line := range raw {
		if len(line) == 0 {
			continue
		}
		var frame map[string]string
		if err := json.Unmarshal(line, &frame); err != nil {
			t.Fatalf("invalid frame %q: %v", line, err)
		}
		frames = append(frames, frame)
	}
	return frames
}

func streamFrames(t *testing.T, server *Server, path string, want int) []map[string]string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	writer := &lineWriter{want: want, cancel: cancel, done: make(chan struct{})}
	go func() { _ = server.Stream(ctx, path, writer) }()
	select {
	case <-writer.done:
	case <-time.After(5 * time.Second):
		t.Fatalf("stream %s did not write %d frames", path, want)
	}
	return writer.frames(t)
}

func TestStreamAnalyticsFrames(t *testing.T) {
	server := newFakeServer()
	frames := streamFrames(t, server, "/api/analytic", 2)
	if len(frames) < 2 {
		t.Fatalf("expected at least two stat frames, got %v", frames)
	}
	for _, frame := range frames {
		if frame["record"] != WSStatRecord {
			t.Fatalf("unexpected stat frame %v", frame)
		}
	}

	frames = streamFrames(t, server, "/api/analytic/nodes", 1)
	if frames[0]["record"] != NodesSnapshotRecord {
		t.Fatalf("unexpected nodes frame %v", frames[0])
	}

	// /api/analytic/intro sends the complete node information on the first
	// tick and every sixth tick after it, exactly like the removed handler.
	frames = streamFrames(t, server, "/api/analytic/intro", IntroFullInfoTicks+1)
	if len(frames) != IntroFullInfoTicks+1 {
		t.Fatalf("expected %d intro frames, got %d", IntroFullInfoTicks+1, len(frames))
	}
	if frames[0]["record"] != WSIntroInfoRecord {
		t.Fatalf("the first intro frame must be the full node information: %v", frames[0])
	}
	for _, frame := range frames[1:IntroFullInfoTicks] {
		if frame["record"] != WSIntroStatRecord {
			t.Fatalf("unexpected intro frame %v", frame)
		}
	}
	if frames[IntroFullInfoTicks]["record"] != WSIntroInfoRecord {
		t.Fatalf("the seventh intro frame must repeat the full node information: %v", frames[IntroFullInfoTicks])
	}
}

func TestStreamRejectsUnknownPath(t *testing.T) {
	server := newFakeServer()
	if err := server.Stream(context.Background(), "/api/analytic/other", &lineWriter{}); err == nil {
		t.Fatal("an unknown stream path must fail")
	}
}
