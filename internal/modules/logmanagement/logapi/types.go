package nginx_log

import "github.com/0xJacky/Nginx-UI/internal/translation"

const (
	// PageSize defines the size of log chunks returned by the API.
	PageSize = 128 * 1024
)

// controlStruct represents the request parameters for getting log content.
type controlStruct struct {
	Type string `json:"type"`
	Path string `json:"path"`
}

// nginxLogPageResp represents the response format for log content.
type nginxLogPageResp struct {
	Content string                 `json:"content"`
	Page    int64                  `json:"page"`
	Error   *translation.Container `json:"error,omitempty"`
}

// LogEntry is one discovered log file. Index fields are filled only when the
// node log-index module reports them.
type LogEntry struct {
	Path           string `json:"path"`
	Type           string `json:"type"`
	Name           string `json:"name"`
	ConfigFile     string `json:"config_file,omitempty"`
	IndexStatus    string `json:"index_status"`
	LastModified   int64  `json:"last_modified,omitempty"`
	LastSize       int64  `json:"last_size,omitempty"`
	LastIndexed    int64  `json:"last_indexed,omitempty"`
	IndexStartTime int64  `json:"index_start_time,omitempty"`
	IndexDuration  int64  `json:"index_duration,omitempty"`
	IsCompressed   bool   `json:"is_compressed"`
	HasTimeRange   bool   `json:"has_timerange"`
	TimeRangeStart int64  `json:"timerange_start,omitempty"`
	TimeRangeEnd   int64  `json:"timerange_end,omitempty"`
	DocumentCount  uint64 `json:"document_count,omitempty"`
}

// LogListSummary is the aggregate shown above the log list.
type LogListSummary struct {
	TotalFiles    int `json:"total_files"`
	IndexedFiles  int `json:"indexed_files"`
	IndexingFiles int `json:"indexing_files"`
	DocumentCount int `json:"document_count"`
}

type LogListResponse struct {
	Data    []*LogEntry    `json:"data"`
	Summary LogListSummary `json:"summary"`
}

// AdvancedSearchRequest mirrors the fields the node index module accepts.
type AdvancedSearchRequest struct {
	Query     string `json:"query" form:"query"`
	LogPath   string `json:"log_path" form:"log_path"`
	StartTime int64  `json:"start_time" form:"start_time"`
	EndTime   int64  `json:"end_time" form:"end_time"`
	IP        string `json:"ip" form:"ip"`
	Method    string `json:"method" form:"method"`
	Status    []int  `json:"status" form:"status"`
	Path      string `json:"path" form:"path"`
	UserAgent string `json:"user_agent" form:"user_agent"`
	Referer   string `json:"referer" form:"referer"`
	Browser   string `json:"browser" form:"browser"`
	OS        string `json:"os" form:"os"`
	Device    string `json:"device" form:"device"`
	Limit     int    `json:"limit" form:"limit"`
	Offset    int    `json:"offset" form:"offset"`
	SortBy    string `json:"sort_by" form:"sort_by"`
	SortOrder string `json:"sort_order" form:"sort_order"`
}

// DashboardRequest mirrors the node index dashboard request.
type DashboardRequest struct {
	LogPath   string `json:"log_path" form:"log_path"`
	StartDate string `json:"start_date" form:"start_date"`
	EndDate   string `json:"end_date" form:"end_date"`
}
