package nginx_log

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	nginxloganalytics "github.com/0xJacky/Nginx-UI/internal/modules/logstore/nginxlog/analytics"
	"github.com/0xJacky/Nginx-UI/internal/modules/logstore/nginxlog/parser"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/gin-gonic/gin"
)

func runtimeLogEntries(c *gin.Context, path string, limit int) ([]*parser.AccessLogEntry, error) {
	node, ok := nodecontext.Node(c)
	if !ok {
		return nil, http.ErrServerClosed
	}
	client, err := nodecontext.Agent(c)
	if err != nil {
		return nil, err
	}
	if err := nodemodule.Ensure(c.Request.Context(), node, client, "log-display"); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 5000 {
		limit = 5000
	}
	raw, err := nodemodule.Run(c.Request.Context(), node, client, "log-display", "logs.read", map[string]any{
		"path": path, "limit": limit,
	})
	if err != nil {
		return nil, err
	}
	var payload struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	p := parser.NewParser(nil, parser.NewSimpleUserAgentParser(), nil)
	entries := make([]*parser.AccessLogEntry, 0)
	for _, line := range strings.Split(payload.Content, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if entry, err := p.ParseLine(line); err == nil && entry != nil {
			entries = append(entries, entry)
		}
	}
	return entries, nil
}

func runtimeAdvancedSearch(c *gin.Context, req *AdvancedSearchRequest) bool {
	started := time.Now()
	path := req.LogPath
	if path == "" {
		path = "/var/log/nginx/access.log"
	}
	entries, err := runtimeLogEntries(c, path, 5000)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return true
	}
	filtered := make([]*parser.AccessLogEntry, 0)
	for _, entry := range entries {
		if req.Query != "" && !strings.Contains(strings.ToLower(entry.Raw), strings.ToLower(req.Query)) {
			continue
		}
		if req.IP != "" && entry.IP != req.IP {
			continue
		}
		if req.Method != "" && entry.Method != req.Method {
			continue
		}
		if req.Path != "" && !strings.Contains(entry.Path, req.Path) {
			continue
		}
		if len(req.Status) > 0 {
			found := false
			for _, status := range req.Status {
				if entry.Status == status {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		filtered = append(filtered, entry)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		if req.SortOrder == "asc" {
			return filtered[i].Timestamp < filtered[j].Timestamp
		}
		return filtered[i].Timestamp > filtered[j].Timestamp
	})
	total := len(filtered)
	offset := req.Offset
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		offset = total
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 100
	}
	end := offset + limit
	if end > total {
		end = total
	}
	page := filtered[offset:end]
	out := make([]map[string]interface{}, 0, len(page))
	uniqueIPs := make(map[string]struct{})
	uniquePaths := make(map[string]struct{})
	var traffic int64
	for _, entry := range page {
		raw, _ := json.Marshal(entry)
		var item map[string]interface{}
		_ = json.Unmarshal(raw, &item)
		out = append(out, item)
	}
	for _, entry := range filtered {
		uniqueIPs[entry.IP] = struct{}{}
		uniquePaths[entry.Path] = struct{}{}
		traffic += entry.BytesSent
	}
	c.JSON(http.StatusOK, AdvancedSearchResponseAPI{
		Entries: out,
		Total:   uint64(total),
		Took:    time.Since(started).Milliseconds(),
		Query:   req.Query,
		Summary: SummaryStats{
			UV: len(uniqueIPs), PV: total, TotalTraffic: traffic,
			UniquePages: len(uniquePaths),
		},
	})
	return true
}

func runtimeDashboard(c *gin.Context, req *DashboardRequest) bool {
	path := req.LogPath
	if path == "" {
		path = "/var/log/nginx/access.log"
	}
	entries, err := runtimeLogEntries(c, path, 5000)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return true
	}
	hourly := make(map[int]*nginxloganalytics.HourlyAccessStats)
	daily := make(map[string]*nginxloganalytics.DailyAccessStats)
	urls := make(map[string]int)
	uv := make(map[string]struct{})
	var traffic int64
	for _, entry := range entries {
		uv[entry.IP] = struct{}{}
		traffic += entry.BytesSent
		urls[entry.Path]++
		t := time.Unix(entry.Timestamp, 0)
		hour := t.Hour()
		if hourly[hour] == nil {
			hourly[hour] = &nginxloganalytics.HourlyAccessStats{Hour: hour, Timestamp: t.Unix()}
		}
		hourly[hour].PV++
		day := t.Format("2006-01-02")
		if daily[day] == nil {
			daily[day] = &nginxloganalytics.DailyAccessStats{Date: day, Timestamp: t.Unix()}
		}
		daily[day].PV++
	}
	topURLs := make([]nginxloganalytics.URLAccessStats, 0, len(urls))
	for url, visits := range urls {
		topURLs = append(topURLs, nginxloganalytics.URLAccessStats{URL: url, Visits: visits})
	}
	sort.Slice(topURLs, func(i, j int) bool { return topURLs[i].Visits > topURLs[j].Visits })
	if len(topURLs) > 10 {
		topURLs = topURLs[:10]
	}
	hourlyList := make([]nginxloganalytics.HourlyAccessStats, 0, len(hourly))
	for _, item := range hourly {
		hourlyList = append(hourlyList, *item)
	}
	sort.Slice(hourlyList, func(i, j int) bool { return hourlyList[i].Hour < hourlyList[j].Hour })
	dailyList := make([]nginxloganalytics.DailyAccessStats, 0, len(daily))
	for _, item := range daily {
		dailyList = append(dailyList, *item)
	}
	sort.Slice(dailyList, func(i, j int) bool { return dailyList[i].Date < dailyList[j].Date })
	c.JSON(http.StatusOK, nginxloganalytics.DashboardAnalytics{
		HourlyStats: hourlyList,
		DailyStats:  dailyList,
		TopURLs:     topURLs,
		Summary: nginxloganalytics.DashboardSummary{
			TotalUV: len(uv), TotalPV: len(entries), TotalTraffic: traffic,
		},
	})
	return true
}
