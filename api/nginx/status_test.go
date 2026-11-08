package nginx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/collectorapi"
	"github.com/0xJacky/Nginx-UI/internal/performance"
	"github.com/gin-gonic/gin"
)

func TestCheckStubStatusUsesCollectorSnapshot(t *testing.T) {
	performance.SetSnapshotProvider(func(context.Context) (*collectorapi.Snapshot, error) {
		return &collectorapi.Snapshot{
			StubStatus: collectorapi.StubStatus{Enabled: true, URL: "http://127.0.0.1:51820/stub_status"},
		}, nil
	})
	t.Cleanup(func() { performance.SetSnapshotProvider(nil) })

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/nginx/stub_status", nil)

	CheckStubStatus(context)

	if recorder.Code != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", recorder.Code, recorder.Body.String())
	}
	var payload performance.StubStatusInfo
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.Enabled || payload.URL != "http://127.0.0.1:51820/stub_status" {
		t.Fatalf("unexpected stub status %+v", payload)
	}
}
