package logindexnode

// Entry is the indexed form of one nginx access log line. It mirrors the
// controller parser's fields so the controller can unmarshal it unchanged.
type Entry struct {
	Timestamp   int64   `json:"timestamp"`
	IP          string  `json:"ip"`
	Method      string  `json:"method"`
	Path        string  `json:"path"`
	Protocol    string  `json:"protocol"`
	Status      int     `json:"status"`
	BytesSent   int64   `json:"bytes_sent"`
	Referer     string  `json:"referer"`
	UserAgent   string  `json:"user_agent"`
	Browser     string  `json:"browser"`
	OS          string  `json:"os"`
	DeviceType  string  `json:"device_type"`
	RequestTime float64 `json:"request_time"`
	Raw         string  `json:"raw"`
}

// SearchRequest mirrors the controller's advanced search request.
type SearchRequest struct {
	Query     string `json:"query"`
	LogPath   string `json:"log_path"`
	StartTime int64  `json:"start_time"`
	EndTime   int64  `json:"end_time"`
	IP        string `json:"ip"`
	Method    string `json:"method"`
	Status    []int  `json:"status"`
	Path      string `json:"path"`
	UserAgent string `json:"user_agent"`
	Referer   string `json:"referer"`
	Browser   string `json:"browser"`
	OS        string `json:"os"`
	Device    string `json:"device"`
	Limit     int    `json:"limit"`
	Offset    int    `json:"offset"`
	SortBy    string `json:"sort_by"`
	SortOrder string `json:"sort_order"`
}

// Summary mirrors the controller's search summary.
type Summary struct {
	UV              int     `json:"uv"`
	PV              int     `json:"pv"`
	TotalTraffic    int64   `json:"total_traffic"`
	UniquePages     int     `json:"unique_pages"`
	AvgTrafficPerPV float64 `json:"avg_traffic_per_pv"`
}

// SearchResponse mirrors the controller's advanced search response.
type SearchResponse struct {
	Entries []Entry `json:"entries"`
	Total   uint64  `json:"total"`
	Took    int64   `json:"took"`
	Query   string  `json:"query"`
	Summary Summary `json:"summary"`
}

// DashboardRequest mirrors the controller's dashboard request.
type DashboardRequest struct {
	LogPath   string `json:"log_path"`
	StartDate string `json:"start_date"`
	EndDate   string `json:"end_date"`
}

type HourlyStats struct {
	Hour      int   `json:"hour"`
	UV        int   `json:"uv"`
	PV        int   `json:"pv"`
	Timestamp int64 `json:"timestamp"`
}

type DailyStats struct {
	Date      string `json:"date"`
	UV        int    `json:"uv"`
	PV        int    `json:"pv"`
	Timestamp int64  `json:"timestamp"`
}

type URLStats struct {
	URL     string  `json:"url"`
	Visits  int     `json:"visits"`
	Percent float64 `json:"percent"`
}

type BrowserStats struct {
	Browser string  `json:"browser"`
	Count   int     `json:"count"`
	Percent float64 `json:"percent"`
}

type OSStats struct {
	OS      string  `json:"os"`
	Count   int     `json:"count"`
	Percent float64 `json:"percent"`
}

type DeviceStats struct {
	Device  string  `json:"device"`
	Count   int     `json:"count"`
	Percent float64 `json:"percent"`
}

type DashboardSummary struct {
	TotalUV         int     `json:"total_uv"`
	TotalPV         int     `json:"total_pv"`
	TotalTraffic    int64   `json:"total_traffic"`
	AvgDailyUV      float64 `json:"avg_daily_uv"`
	AvgDailyPV      float64 `json:"avg_daily_pv"`
	PeakHour        int     `json:"peak_hour"`
	PeakHourTraffic int     `json:"peak_hour_traffic"`
	AvgQPS          float64 `json:"avg_qps"`
	PeakQPS         float64 `json:"peak_qps"`
}

type DashboardResponse struct {
	HourlyStats      []HourlyStats    `json:"hourly_stats"`
	DailyStats       []DailyStats     `json:"daily_stats"`
	TopURLs          []URLStats       `json:"top_urls"`
	Browsers         []BrowserStats   `json:"browsers"`
	OperatingSystems []OSStats        `json:"operating_systems"`
	Devices          []DeviceStats    `json:"devices"`
	Summary          DashboardSummary `json:"summary"`
}

type FileStatus struct {
	Path        string `json:"path"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	Size        int64  `json:"size"`
	IndexedSize int64  `json:"indexed_size"`
	Documents   int64  `json:"documents"`
	IndexedAt   int64  `json:"indexed_at"`
	Status      string `json:"status"`
}

type StatusResponse struct {
	Files          []FileStatus `json:"files"`
	TotalDocuments int64        `json:"total_documents"`
	DataDir        string       `json:"data_dir"`
}
