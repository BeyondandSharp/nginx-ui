package modulehttp

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestWriteEnvelopeAndLegacyJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)
	route := func() (*gin.Context, *httptest.ResponseRecorder) {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		return c, recorder
	}
	c, recorder := route()
	Write(c, []byte(`{"status":201,"content_type":"text/plain","body":"created"}`))
	if recorder.Code != http.StatusCreated || recorder.Body.String() != "created" {
		t.Fatalf("status=%d body=%q", recorder.Code, recorder.Body.String())
	}
	c, recorder = route()
	Write(c, []byte(`{"status":200,"content_type":"text/csv; charset=utf-8","headers":{"Content-Disposition":"attachment; filename=\"audit.csv\""},"body":"time,path\n"}`))
	if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Disposition") != `attachment; filename="audit.csv"` {
		t.Fatalf("headers status=%d disposition=%q", recorder.Code, recorder.Header().Get("Content-Disposition"))
	}
	c, recorder = route()
	Write(c, []byte(`{"ok":true}`))
	if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("legacy response status=%d type=%q", recorder.Code, recorder.Header().Get("Content-Type"))
	}
}
