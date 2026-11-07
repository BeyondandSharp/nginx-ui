package auditmodule

import (
	"net/http"
	"strconv"

	"github.com/0xJacky/Nginx-UI/internal/moduleaudit"
	"github.com/gin-gonic/gin"
)

// Audits lists controller records for sensitive module actions.
func Audits(c *gin.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	c.JSON(http.StatusOK, gin.H{"audits": moduleaudit.List(limit)})
}
