//go:build !agent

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

// TestWriteEnvelopeRelaysMultipleCookiesAndRedirect pins the login-callback
// envelope: a module that signs a user in answers 302 with several Set-Cookie
// headers. A map[string]string would join them with commas, which a browser
// cannot parse, so the header values must travel as a list and be written
// back one cookie per line together with the redirect target.
func TestWriteEnvelopeRelaysMultipleCookiesAndRedirect(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)

	Write(c, []byte(`{
		"status": 302,
		"content_type": "text/html; charset=utf-8",
		"header_values": {
			"Set-Cookie": [
				"oidc_state=; Path=/; Max-Age=0; HttpOnly",
				"_nginx_ui_secure_session_http=abc123; Path=/; HttpOnly"
			],
			"Location": ["http://127.0.0.1:9000/login?oidc_token=token"]
		},
		"body": "<a href=\"http://127.0.0.1:9000/login?oidc_token=token\">Found</a>"
	}`))

	if recorder.Code != http.StatusFound {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusFound)
	}
	cookies := recorder.Header().Values("Set-Cookie")
	if len(cookies) != 2 {
		t.Fatalf("Set-Cookie values = %q, want 2 separate values", cookies)
	}
	if cookies[0] != "oidc_state=; Path=/; Max-Age=0; HttpOnly" ||
		cookies[1] != "_nginx_ui_secure_session_http=abc123; Path=/; HttpOnly" {
		t.Fatalf("Set-Cookie values = %q", cookies)
	}
	if location := recorder.Header().Get("Location"); location != "http://127.0.0.1:9000/login?oidc_token=token" {
		t.Fatalf("Location = %q", location)
	}
	if contentType := recorder.Header().Get("Content-Type"); contentType != "text/html; charset=utf-8" {
		t.Fatalf("Content-Type = %q", contentType)
	}
}
