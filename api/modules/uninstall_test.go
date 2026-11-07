package modules

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestUninstallWithCascadeReportsRemovedModules(t *testing.T) {
	nodemodule.SetLocal(emptyRunner{})
	t.Cleanup(func() { nodemodule.SetLocal(nil) })
	gin.SetMode(gin.TestMode)

	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodDelete, "/api/modules/demo?cascade=true", nil)
	context.Params = gin.Params{{Key: "name", Value: "demo"}}

	Uninstall(context)

	require.Equal(t, http.StatusOK, recorder.Code)
	var payload struct {
		Removed []string `json:"removed"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	require.Equal(t, []string{"demo"}, payload.Removed)
}
