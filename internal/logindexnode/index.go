package logindexnode

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

const (
	bucketFiles   = "files"
	bucketEntries = "entries"

	defaultMaxBytes    = 8 << 20
	maxEntriesPerBatch = 500
)

type fileMeta struct {
	Path      string `json:"path"`
	Offset    int64  `json:"offset"`
	Size      int64  `json:"size"`
	Documents int64  `json:"documents"`
	IndexedAt int64  `json:"indexed_at"`
}

// Index is a persistent, node-local access log index.
type Index struct {
	db  *bolt.DB
	dir string
}

// Open opens or creates the index below dir. The caller usually passes
// NGINX_UI_MODULE_DATA_DIR, which the module host keeps across restarts.
func Open(dir string) (*Index, error) {
	if strings.TrimSpace(dir) == "" {
		dir = os.Getenv("NGINX_UI_MODULE_DATA_DIR")
	}
	if strings.TrimSpace(dir) == "" {
		dir = os.Getenv("NGINX_LOG_INDEX_DIR")
	}
	if strings.TrimSpace(dir) == "" {
		dir = filepath.Join(".", "log-index")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create index dir: %w", err)
	}
	db, err := bolt.Open(filepath.Join(dir, "index.db"), 0o600, &bolt.Options{Timeout: 3 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("open index: %w", err)
	}
	index := &Index{db: db, dir: dir}
	if err := db.Update(func(tx *bolt.Tx) error {
		if _, err := tx.CreateBucketIfNotExists([]byte(bucketFiles)); err != nil {
			return err
		}
		_, err := tx.CreateBucketIfNotExists([]byte(bucketEntries))
		return err
	}); err != nil {
		_ = db.Close()
		return nil, err
	}
	return index, nil
}

func (i *Index) Close() error {
	if i == nil || i.db == nil {
		return nil
	}
	return i.db.Close()
}

// Ensure advances the index by at most maxBytes per file. Repeated searches
// therefore catch up on large historical files without blocking one request.
func (i *Index) Ensure(maxBytes int64) error {
	if maxBytes <= 0 {
		maxBytes = defaultMaxBytes
	}
	for _, path := range i.logFiles() {
		if err := i.indexFile(path, maxBytes); err != nil {
			continue
		}
	}
	return nil
}

// Rebuild drops every indexed entry and starts indexing again.
func (i *Index) Rebuild(maxBytes int64) error {
	if err := i.db.Update(func(tx *bolt.Tx) error {
		for _, name := range []string{bucketEntries, bucketFiles} {
			if tx.Bucket([]byte(name)) != nil {
				if err := tx.DeleteBucket([]byte(name)); err != nil {
					return err
				}
			}
			if _, err := tx.CreateBucket([]byte(name)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if maxBytes <= 0 {
		maxBytes = 64 << 20
	}
	return i.Ensure(maxBytes)
}

func (i *Index) indexFile(path string, maxBytes int64) error {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return err
	}
	meta := i.loadMeta(path)
	if info.Size() < meta.Offset {
		// Truncated or replaced: old offsets would read the wrong bytes.
		if err := i.clearFile(path); err != nil {
			return err
		}
		meta = fileMeta{Path: path}
	}
	if info.Size() <= meta.Offset {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	if _, err := file.Seek(meta.Offset, io.SeekStart); err != nil {
		return err
	}

	reader := bufio.NewReaderSize(file, 64<<10)
	offset := meta.Offset
	startOffset := meta.Offset
	entries := make([]Entry, 0, maxEntriesPerBatch)
	flush := func() error {
		if err := i.flush(path, offset, info.Size(), entries); err != nil {
			return err
		}
		entries = entries[:0]
		return nil
	}
	for {
		line, readErr := reader.ReadString('\n')
		if len(line) > 0 {
			offset += int64(len(line))
			if entry := ParseLine(strings.TrimRight(line, "\r\n")); entry != nil {
				entries = append(entries, *entry)
			}
		}
		if len(entries) >= maxEntriesPerBatch || offset-startOffset >= maxBytes {
			if err := flush(); err != nil {
				return err
			}
			if offset-startOffset >= maxBytes {
				return nil
			}
			startOffset = offset
		}
		if readErr != nil {
			break
		}

	}
	return flush()
}

func (i *Index) flush(path string, offset, size int64, entries []Entry) error {
	return i.db.Update(func(tx *bolt.Tx) error {
		entriesBucket := tx.Bucket([]byte(bucketEntries))
		filesBucket := tx.Bucket([]byte(bucketFiles))
		if entriesBucket == nil || filesBucket == nil {
			return fmt.Errorf("index buckets are missing")
		}
		meta := fileMeta{Path: path, Offset: offset, Size: size, IndexedAt: time.Now().Unix()}
		if raw := filesBucket.Get([]byte(path)); raw != nil {
			_ = json.Unmarshal(raw, &meta)
			meta.Path = path
			meta.Offset = offset
			meta.Size = size
			meta.IndexedAt = time.Now().Unix()
		}
		for _, entry := range entries {
			meta.Documents++
			key := entryKey(path, entry.Timestamp, meta.Documents)
			value, err := json.Marshal(entry)
			if err != nil {
				continue
			}
			if err := entriesBucket.Put(key, value); err != nil {
				return err
			}
		}
		raw, err := json.Marshal(meta)
		if err != nil {
			return err
		}
		return filesBucket.Put([]byte(path), raw)
	})
}

func (i *Index) clearFile(path string) error {
	return i.db.Update(func(tx *bolt.Tx) error {
		entriesBucket := tx.Bucket([]byte(bucketEntries))
		filesBucket := tx.Bucket([]byte(bucketFiles))
		if entriesBucket != nil {
			prefix := []byte(path + "\x00")
			cursor := entriesBucket.Cursor()
			for key, _ := cursor.Seek(prefix); key != nil && bytes.HasPrefix(key, prefix); key, _ = cursor.Next() {
				if err := cursor.Delete(); err != nil {
					return err
				}
			}
		}
		if filesBucket != nil {
			return filesBucket.Delete([]byte(path))
		}
		return nil
	})
}

func (i *Index) loadMeta(path string) fileMeta {
	meta := fileMeta{Path: path}
	_ = i.db.View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket([]byte(bucketFiles))
		if bucket == nil {
			return nil
		}
		if raw := bucket.Get([]byte(path)); raw != nil {
			_ = json.Unmarshal(raw, &meta)
		}
		return nil
	})
	return meta
}

func entryKey(path string, timestamp, sequence int64) []byte {
	return []byte(fmt.Sprintf("%s\x00%020d\x00%020d", path, timestamp, sequence))
}

func (i *Index) logFiles() []string {
	dirs := splitList(os.Getenv("NGINX_LOG_DIRS"))
	if len(dirs) == 0 {
		dirs = []string{"/var/log/nginx"}
	}
	accessLog := strings.TrimSpace(os.Getenv("NGINX_ACCESS_LOG_PATH"))
	seen := make(map[string]struct{})
	files := make([]string, 0)
	add := func(path string) {
		if path == "" {
			return
		}
		if _, ok := seen[path]; ok {
			return
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return
		}
		seen[path] = struct{}{}
		files = append(files, path)
	}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			if path != accessLog && !looksLikeAccessLog(entry.Name()) {
				continue
			}
			add(path)
		}
	}
	add(accessLog)
	sort.Strings(files)
	return files
}

func looksLikeAccessLog(name string) bool {
	lower := strings.ToLower(name)
	if strings.Contains(lower, "error") {
		return false
	}
	if strings.Contains(lower, "access") {
		return true
	}
	return strings.HasSuffix(lower, ".log")
}

func splitList(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// Search filters the persisted entries.
func (i *Index) Search(req SearchRequest) (*SearchResponse, error) {
	started := time.Now()
	if err := i.Ensure(0); err != nil {
		return nil, err
	}
	matched := make([]Entry, 0)
	uv := make(map[string]struct{})
	pages := make(map[string]struct{})
	var traffic int64
	err := i.db.View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket([]byte(bucketEntries))
		if bucket == nil {
			return nil
		}
		cursor := bucket.Cursor()
		prefix := []byte(nil)
		for key, value := cursor.First(); key != nil; key, value = cursor.Next() {
			if req.LogPath != "" {
				prefix = []byte(req.LogPath + "\x00")
				if !bytes.HasPrefix(key, prefix) {
					continue
				}
			}
			var entry Entry
			if json.Unmarshal(value, &entry) != nil {
				continue
			}
			if !matchesRequest(entry, req) {
				continue
			}
			matched = append(matched, entry)
			uv[entry.IP] = struct{}{}
			pages[entry.Path] = struct{}{}
			traffic += entry.BytesSent
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(matched, func(a, b int) bool {
		if strings.EqualFold(req.SortOrder, "asc") {
			return matched[a].Timestamp < matched[b].Timestamp
		}
		return matched[a].Timestamp > matched[b].Timestamp
	})
	total := len(matched)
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
	if limit > 1000 {
		limit = 1000
	}
	end := offset + limit
	if end > total {
		end = total
	}
	response := &SearchResponse{
		Entries: matched[offset:end],
		Total:   uint64(total),
		Took:    time.Since(started).Milliseconds(),
		Query:   req.Query,
		Summary: Summary{UV: len(uv), PV: total, TotalTraffic: traffic, UniquePages: len(pages)},
	}
	if response.Summary.PV > 0 {
		response.Summary.AvgTrafficPerPV = float64(response.Summary.TotalTraffic) / float64(response.Summary.PV)
	}
	return response, nil
}

func matchesRequest(entry Entry, req SearchRequest) bool {
	if req.StartTime > 0 && entry.Timestamp < req.StartTime {
		return false
	}
	if req.EndTime > 0 && entry.Timestamp > req.EndTime {
		return false
	}
	if req.Query != "" && !strings.Contains(strings.ToLower(entry.Raw), strings.ToLower(req.Query)) {
		return false
	}
	if req.IP != "" && entry.IP != req.IP {
		return false
	}
	if req.Method != "" && !strings.EqualFold(entry.Method, req.Method) {
		return false
	}
	if req.Path != "" && !strings.Contains(entry.Path, req.Path) {
		return false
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
			return false
		}
	}
	return containsFold(entry.UserAgent, req.UserAgent) &&
		containsFold(entry.Referer, req.Referer) &&
		containsFold(entry.Browser, req.Browser) &&
		containsFold(entry.OS, req.OS) &&
		containsFold(entry.DeviceType, req.Device)
}

func containsFold(value, filter string) bool {
	if filter == "" {
		return true
	}
	return strings.Contains(strings.ToLower(value), strings.ToLower(filter))
}

// Dashboard aggregates the persisted entries.
func (i *Index) Dashboard(req DashboardRequest) (*DashboardResponse, error) {
	if err := i.Ensure(0); err != nil {
		return nil, err
	}
	start, end := dateRange(req.StartDate, req.EndDate)
	hourly := make(map[int]*HourlyStats)
	daily := make(map[string]*DailyStats)
	hourlyUV := make(map[int]map[string]struct{})
	dailyUV := make(map[string]map[string]struct{})
	urls := make(map[string]int)
	browsers := make(map[string]int)
	operatingSystems := make(map[string]int)
	devices := make(map[string]int)
	uv := make(map[string]struct{})
	var traffic int64
	pv := 0
	err := i.db.View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket([]byte(bucketEntries))
		if bucket == nil {
			return nil
		}
		prefix := []byte(nil)
		if req.LogPath != "" {
			prefix = []byte(req.LogPath + "\x00")
		}
		cursor := bucket.Cursor()
		for key, value := cursor.First(); key != nil; key, value = cursor.Next() {
			if prefix != nil && !bytes.HasPrefix(key, prefix) {
				continue
			}
			var entry Entry
			if json.Unmarshal(value, &entry) != nil {
				continue
			}
			if start > 0 && entry.Timestamp < start {
				continue
			}
			if end > 0 && entry.Timestamp > end {
				continue
			}
			pv++
			uv[entry.IP] = struct{}{}
			traffic += entry.BytesSent
			urls[entry.Path]++
			browsers[entry.Browser]++
			operatingSystems[entry.OS]++
			devices[entry.DeviceType]++
			stamp := time.Unix(entry.Timestamp, 0)
			hour := stamp.Hour()
			if hourly[hour] == nil {
				hourly[hour] = &HourlyStats{Hour: hour, Timestamp: stamp.Unix()}
				hourlyUV[hour] = make(map[string]struct{})
			}
			hourly[hour].PV++
			hourlyUV[hour][entry.IP] = struct{}{}
			day := stamp.Format("2006-01-02")
			if daily[day] == nil {
				daily[day] = &DailyStats{Date: day, Timestamp: stamp.Unix()}
				dailyUV[day] = make(map[string]struct{})
			}
			daily[day].PV++
			dailyUV[day][entry.IP] = struct{}{}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for hour, item := range hourly {
		item.UV = len(hourlyUV[hour])
	}
	for day, item := range daily {
		item.UV = len(dailyUV[day])
	}
	response := &DashboardResponse{
		HourlyStats:      sortHourly(hourly),
		DailyStats:       sortDaily(daily),
		TopURLs:          topURLs(urls, pv),
		Browsers:         topBrowsers(browsers, pv),
		OperatingSystems: topOS(operatingSystems, pv),
		Devices:          topDevices(devices, pv),
		Summary:          DashboardSummary{TotalUV: len(uv), TotalPV: pv, TotalTraffic: traffic},
	}
	if len(daily) > 0 {
		response.Summary.AvgDailyUV = float64(response.Summary.TotalUV) / float64(len(daily))
		response.Summary.AvgDailyPV = float64(pv) / float64(len(daily))
	}
	for _, item := range response.HourlyStats {
		if item.PV > response.Summary.PeakHourTraffic {
			response.Summary.PeakHourTraffic = item.PV
			response.Summary.PeakHour = item.Hour
		}
	}
	return response, nil
}

func dateRange(startDate, endDate string) (int64, int64) {
	var start, end int64
	if parsed, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(startDate), time.Local); err == nil {
		start = parsed.Unix()
	}
	if parsed, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(endDate), time.Local); err == nil {
		end = parsed.Add(24*time.Hour - time.Second).Unix()
	}
	return start, end
}

func sortHourly(values map[int]*HourlyStats) []HourlyStats {
	out := make([]HourlyStats, 0, len(values))
	for _, item := range values {
		out = append(out, *item)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Hour < out[b].Hour })
	return out
}

func sortDaily(values map[string]*DailyStats) []DailyStats {
	out := make([]DailyStats, 0, len(values))
	for _, item := range values {
		out = append(out, *item)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Date < out[b].Date })
	return out
}

func topURLs(values map[string]int, total int) []URLStats {
	type pair struct {
		key   string
		count int
	}
	pairs := make([]pair, 0, len(values))
	for key, count := range values {
		pairs = append(pairs, pair{key, count})
	}
	sort.Slice(pairs, func(a, b int) bool { return pairs[a].count > pairs[b].count })
	if len(pairs) > 10 {
		pairs = pairs[:10]
	}
	out := make([]URLStats, 0, len(pairs))
	for _, item := range pairs {
		out = append(out, URLStats{URL: item.key, Visits: item.count, Percent: percent(item.count, total)})
	}
	return out
}

func topBrowsers(values map[string]int, total int) []BrowserStats {
	pairs := sortedCounts(values)
	out := make([]BrowserStats, 0, len(pairs))
	for _, item := range pairs {
		out = append(out, BrowserStats{Browser: item.key, Count: item.count, Percent: percent(item.count, total)})
	}
	return out
}

func topOS(values map[string]int, total int) []OSStats {
	pairs := sortedCounts(values)
	out := make([]OSStats, 0, len(pairs))
	for _, item := range pairs {
		out = append(out, OSStats{OS: item.key, Count: item.count, Percent: percent(item.count, total)})
	}
	return out
}

func topDevices(values map[string]int, total int) []DeviceStats {
	pairs := sortedCounts(values)
	out := make([]DeviceStats, 0, len(pairs))
	for _, item := range pairs {
		out = append(out, DeviceStats{Device: item.key, Count: item.count, Percent: percent(item.count, total)})
	}
	return out
}

type countPair struct {
	key   string
	count int
}

func sortedCounts(values map[string]int) []countPair {
	pairs := make([]countPair, 0, len(values))
	for key, count := range values {
		pairs = append(pairs, countPair{key, count})
	}
	sort.Slice(pairs, func(a, b int) bool { return pairs[a].count > pairs[b].count })
	return pairs
}

func percent(value, total int) float64 {
	if total <= 0 {
		return 0
	}
	return float64(value) * 100 / float64(total)
}

// Status reports the indexed files without scanning log contents.
func (i *Index) Status() (*StatusResponse, error) {
	response := &StatusResponse{DataDir: i.dir}
	files := i.logFiles()
	metas := make(map[string]fileMeta)
	err := i.db.View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket([]byte(bucketFiles))
		if bucket == nil {
			return nil
		}
		return bucket.ForEach(func(key, value []byte) error {
			var meta fileMeta
			if json.Unmarshal(value, &meta) == nil {
				metas[string(key)] = meta
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	for _, path := range files {
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		meta := metas[path]
		status := "pending"
		switch {
		case meta.Offset >= info.Size() && meta.Documents > 0:
			status = "indexed"
		case meta.Offset > 0:
			status = "partial"
		}
		response.Files = append(response.Files, FileStatus{
			Path: path, Name: filepath.Base(path), Type: "access",
			Size: info.Size(), IndexedSize: meta.Offset, Documents: meta.Documents,
			IndexedAt: meta.IndexedAt, Status: status,
		})
		response.TotalDocuments += meta.Documents
	}
	return response, nil
}
