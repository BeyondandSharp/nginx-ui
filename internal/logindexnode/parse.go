package logindexnode

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// combinedPattern covers the default combined access log format. A trailing
// custom field (for example request_time) is ignored rather than rejected.
var combinedPattern = regexp.MustCompile("^(\\S+) \\S+ \\S+ \\[([^\\]]+)\\] \"([^\"]*)\" (\\d{3}) (\\S+)(?: \"([^\"]*)\" \"([^\"]*)\")?")

var timeLayouts = []string{
	"02/Jan/2006:15:04:05 -0700",
	"02/Jan/2006:15:04:05",
	"2006-01-02T15:04:05-07:00",
	"2006-01-02T15:04:05Z07:00",
	"2006/01/02 15:04:05",
	"2006-01-02 15:04:05",
}

// ParseLine parses one access log line. It returns nil for error logs,
// malformed lines and formats it cannot understand.
func ParseLine(line string) *Entry {
	line = strings.TrimSpace(line)
	if line == "" {
		return nil
	}
	if strings.HasPrefix(line, "{") {
		return parseJSONLine(line)
	}
	match := combinedPattern.FindStringSubmatch(line)
	if match == nil {
		return nil
	}
	entry := &Entry{
		IP:      match[1],
		Referer: match[6],
		Raw:     line,
	}
	request := strings.SplitN(match[3], " ", 3)
	if len(request) > 0 {
		entry.Method = request[0]
	}
	if len(request) > 1 {
		entry.Path = request[1]
	}
	if len(request) > 2 {
		entry.Protocol = request[2]
	}
	entry.Status, _ = strconv.Atoi(match[4])
	entry.BytesSent = parseBytes(match[5])
	entry.UserAgent = match[7]
	entry.Timestamp = parseTime(match[2])
	entry.Browser, entry.OS, entry.DeviceType = detectUserAgent(entry.UserAgent)
	if entry.Timestamp == 0 {
		return nil
	}
	return entry
}

func parseJSONLine(line string) *Entry {
	var payload map[string]any
	if err := json.Unmarshal([]byte(line), &payload); err != nil {
		return nil
	}
	entry := &Entry{Raw: line}
	entry.IP = firstString(payload, "remote_addr", "ip", "client_ip")
	entry.Method = firstString(payload, "request_method", "method")
	entry.Path = firstString(payload, "request_uri", "uri", "path")
	entry.Protocol = firstString(payload, "server_protocol", "protocol")
	entry.Referer = firstString(payload, "http_referer", "referer")
	entry.UserAgent = firstString(payload, "http_user_agent", "user_agent")
	entry.Status = int(firstNumber(payload, "status", "status_code"))
	entry.BytesSent = int64(firstNumber(payload, "body_bytes_sent", "bytes_sent"))
	entry.RequestTime = firstNumber(payload, "request_time")
	if request := firstString(payload, "request"); request != "" {
		parts := strings.SplitN(request, " ", 3)
		if len(parts) > 0 {
			entry.Method = parts[0]
		}
		if len(parts) > 1 {
			entry.Path = parts[1]
		}
		if len(parts) > 2 {
			entry.Protocol = parts[2]
		}
	}
	if entry.Timestamp = parseJSONTime(payload); entry.Timestamp == 0 {
		return nil
	}
	entry.Browser, entry.OS, entry.DeviceType = detectUserAgent(entry.UserAgent)
	return entry
}

func parseJSONTime(payload map[string]any) int64 {
	for _, key := range []string{"timestamp", "time", "time_local", "@timestamp"} {
		value, ok := payload[key]
		if !ok {
			continue
		}
		switch typed := value.(type) {
		case float64:
			return int64(typed)
		case json.Number:
			if n, err := typed.Int64(); err == nil {
				return n
			}
		case string:
			if n, err := strconv.ParseInt(typed, 10, 64); err == nil {
				return n
			}
			if parsed := parseTime(typed); parsed != 0 {
				return parsed
			}
		}
	}
	return 0
}

func parseTime(value string) int64 {
	value = strings.TrimSpace(value)
	for _, layout := range timeLayouts {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.Unix()
		}
	}
	return 0
}

func parseBytes(value string) int64 {
	if value == "-" || value == "" {
		return 0
	}
	n, _ := strconv.ParseInt(value, 10, 64)
	return n
}

func firstString(payload map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := payload[key].(string); ok {
			return value
		}
	}
	return ""
}

func firstNumber(payload map[string]any, keys ...string) float64 {
	for _, key := range keys {
		switch value := payload[key].(type) {
		case float64:
			return value
		case json.Number:
			if n, err := value.Float64(); err == nil {
				return n
			}
		case string:
			if n, err := strconv.ParseFloat(value, 64); err == nil {
				return n
			}
		}
	}
	return 0
}

func detectUserAgent(userAgent string) (browser, operatingSystem, device string) {
	ua := strings.ToLower(userAgent)
	switch {
	case strings.Contains(ua, "edg/"):
		browser = "Edge"
	case strings.Contains(ua, "chrome/") && !strings.Contains(ua, "chromium"):
		browser = "Chrome"
	case strings.Contains(ua, "firefox/"):
		browser = "Firefox"
	case strings.Contains(ua, "safari/") && !strings.Contains(ua, "chrome/"):
		browser = "Safari"
	case strings.Contains(ua, "curl/") || strings.Contains(ua, "wget/"):
		browser = "CLI"
	case ua == "":
		browser = "Unknown"
	default:
		browser = "Other"
	}
	switch {
	case strings.Contains(ua, "windows"):
		operatingSystem = "Windows"
	case strings.Contains(ua, "android"):
		operatingSystem = "Android"
	case strings.Contains(ua, "iphone") || strings.Contains(ua, "ipad") || strings.Contains(ua, "ios"):
		operatingSystem = "iOS"
	case strings.Contains(ua, "mac os x") || strings.Contains(ua, "macintosh"):
		operatingSystem = "macOS"
	case strings.Contains(ua, "linux"):
		operatingSystem = "Linux"
	case ua == "":
		operatingSystem = "Unknown"
	default:
		operatingSystem = "Other"
	}
	switch {
	case strings.Contains(ua, "ipad") || strings.Contains(ua, "tablet"):
		device = "Tablet"
	case strings.Contains(ua, "mobile") || strings.Contains(ua, "iphone") || strings.Contains(ua, "android"):
		device = "Mobile"
	case ua == "":
		device = "Unknown"
	default:
		device = "Desktop"
	}
	return browser, operatingSystem, device
}
