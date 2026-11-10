package nginx_log

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// The controller no longer owns a log index. These compatibility handlers keep
// the existing UI contract while every indexing operation is delegated to the
// selected node's log-index module.

func GetAdvancedIndexingStatus(c *gin.Context) {
	_, ok := runLogIndexRaw(c, "index.status", map[string]any{})
	c.JSON(http.StatusOK, gin.H{"enabled": ok})
}

func RebuildIndex(c *gin.Context) {
	if _, ok := runLogIndexRaw(c, "index.rebuild", map[string]any{}); !ok {
		c.JSON(http.StatusConflict, gin.H{"message": "the node log-index module is not available"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "node log index rebuilt"})
}

func EnableAdvancedIndexing(c *gin.Context) {
	c.JSON(http.StatusConflict, gin.H{"message": "log indexing is owned by the node log-index module"})
}

func DisableAdvancedIndexing(c *gin.Context) {
	c.JSON(http.StatusConflict, gin.H{"message": "log indexing is owned by the node log-index module"})
}

func GetLogPreflight(c *gin.Context) {
	_, ok := runLogIndexRaw(c, "index.status", map[string]any{})
	c.JSON(http.StatusOK, gin.H{
		"available":    ok,
		"index_status": map[bool]string{true: "indexed", false: "not_indexed"}[ok],
	})
}

func GetLogAnalytics(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"entries": []any{}, "count": 0})
}

func GetLogEntries(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"entries": []any{}, "count": 0})
}

func GetWorldMapData(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"data": []any{}})
}

func GetChinaMapData(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"data": []any{}})
}

func GetChinaCityMapData(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"data": []any{}})
}

func GetGeoStats(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"stats": []any{}})
}
