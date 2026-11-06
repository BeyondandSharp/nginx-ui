package modules

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// DispatchModuleAPI serves manifest-declared module routes under one stable
// prefix. Modules still receive the request through their HTTP action.
func DispatchModuleAPI(c *gin.Context) {
	path := strings.Trim(strings.TrimPrefix(c.Param("path"), "/"), "/")
	if dispatchToModule(c, path, false) {
		return
	}
	c.JSON(http.StatusNotFound, gin.H{"message": "module route not found"})
}
