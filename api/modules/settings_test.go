package modules

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
)

func TestSettingsAreRejectedOnRuntimeNode(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, handler := range []gin.HandlerFunc{GetSettings, UpdateSettings} {
		recorder := httptest.NewRecorder()
		context, _ := gin.CreateTestContext(recorder)
		context.Request = httptest.NewRequest(http.MethodGet, "/api/modules/demo/settings", nil)
		context.Params = gin.Params{{Key: "name", Value: "demo"}}
		nodecontext.Set(context, &model.Node{Kind: model.NodeKindRuntime})

		handler(context)

		if recorder.Code != http.StatusConflict {
			t.Fatalf("unexpected status %d: %s", recorder.Code, recorder.Body.String())
		}
		var payload struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Code != agentapi.CodeUnsupported {
			t.Fatalf("unexpected error code %q", payload.Code)
		}
	}
}
