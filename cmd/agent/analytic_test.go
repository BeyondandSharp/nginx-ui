package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func decodeField[T any](t *testing.T, object map[string]json.RawMessage, key string) T {
	t.Helper()
	raw, ok := object[key]
	if !ok {
		t.Fatalf("missing key %q in %v", key, object)
	}
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode %q: %v (raw %s)", key, err, raw)
	}
	return value
}

func objectOf(t *testing.T, raw []byte) map[string]json.RawMessage {
	t.Helper()
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatalf("decode object: %v (raw %s)", err, raw)
	}
	return object
}

func TestAnalyticInitShape(t *testing.T) {
	s, _ := newTestServer(t)
	recorder := s.analytics()
	recorder.record(time.Now())

	response := doHandler(s.handleAnalyticInit, http.MethodGet, "/api/analytic/init", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	root := objectOf(t, response.Body.Bytes())
	assertKeys(t, response.Body.Bytes(), "host", "ip_addresses", "cpu", "network", "disk_io", "memory", "disk", "loadavg", "history_days")
	if historyDays := decodeField[int](t, root, "history_days"); historyDays != 0 {
		t.Fatalf("history_days = %d, want 0", historyDays)
	}

	assertKeys(t, root["host"], "hostname", "uptime", "bootTime", "procs", "os", "platform",
		"platformFamily", "platformVersion", "kernelVersion", "kernelArch",
		"virtualizationSystem", "virtualizationRole", "hostId")

	cpu := objectOf(t, root["cpu"])
	assertKeys(t, root["cpu"], "info", "user", "total")
	userRecords := decodeField[[]analyticUsageFloat](t, cpu, "user")
	totalRecords := decodeField[[]analyticUsageFloat](t, cpu, "total")
	if len(userRecords) != analyticRecordCapacity || len(totalRecords) != analyticRecordCapacity {
		t.Fatalf("cpu records = %d/%d, want %d", len(userRecords), len(totalRecords), analyticRecordCapacity)
	}
	if userRecords[1].Time.Sub(userRecords[0].Time) != time.Second {
		t.Fatalf("cpu records are not one second apart: %v", userRecords[1].Time.Sub(userRecords[0].Time))
	}
	var cpuInfos []map[string]json.RawMessage
	if err := json.Unmarshal(cpu["info"], &cpuInfos); err != nil {
		t.Fatalf("decode cpu info: %v", err)
	}
	if len(cpuInfos) > 0 {
		first, _ := json.Marshal(cpuInfos[0])
		assertKeys(t, first, "cpu", "vendorId", "family", "model", "stepping",
			"physicalId", "coreId", "cores", "modelName", "mhz", "cacheSize", "flags", "microcode")
	}

	network := objectOf(t, root["network"])
	assertKeys(t, root["network"], "init", "bytesRecv", "bytesSent")
	assertKeys(t, network["init"], "name", "bytesSent", "bytesRecv", "packetsSent", "packetsRecv",
		"errin", "errout", "dropin", "dropout", "fifoin", "fifoout")
	if got := len(decodeField[[]analyticUsageUint](t, network, "bytesRecv")); got != analyticRecordCapacity {
		t.Fatalf("network recv records = %d", got)
	}
	if got := len(decodeField[[]analyticUsageUint](t, network, "bytesSent")); got != analyticRecordCapacity {
		t.Fatalf("network sent records = %d", got)
	}

	diskIO := objectOf(t, root["disk_io"])
	assertKeys(t, root["disk_io"], "writes", "reads")
	if got := len(decodeField[[]analyticUsageUint](t, diskIO, "writes")); got != analyticRecordCapacity {
		t.Fatalf("disk write records = %d", got)
	}
	if got := len(decodeField[[]analyticUsageUint](t, diskIO, "reads")); got != analyticRecordCapacity {
		t.Fatalf("disk read records = %d", got)
	}

	assertKeys(t, root["memory"], "total", "used", "cached", "free", "swap_used",
		"swap_total", "swap_cached", "swap_percent", "pressure")

	disk := objectOf(t, root["disk"])
	assertKeys(t, root["disk"], "total", "used", "percentage", "writes", "reads", "partitions")
	if !strings.HasPrefix(strings.TrimSpace(string(disk["partitions"])), "[") {
		t.Fatalf("partitions is not an array: %s", disk["partitions"])
	}
	var partitions []map[string]json.RawMessage
	if err := json.Unmarshal(disk["partitions"], &partitions); err != nil {
		t.Fatalf("decode partitions: %v", err)
	}
	if len(partitions) > 0 {
		first, _ := json.Marshal(partitions[0])
		assertKeys(t, first, "mountpoint", "device", "fstype", "total", "used", "free", "percentage")
	}

	loadAvg := objectOf(t, root["loadavg"])
	assertKeys(t, root["loadavg"], "load1", "load5", "load15")
	if _, ok := loadAvg["load1"]; !ok {
		t.Fatalf("loadavg missing load1")
	}

	hostInfo := decodeField[analyticHostInfo](t, root, "host")
	if hostInfo.OS == "" || hostInfo.Hostname == "" {
		t.Fatalf("host info = %+v", hostInfo)
	}
}

func TestAnalyticStatFrameShape(t *testing.T) {
	s, _ := newTestServer(t)
	recorder := s.analytics()
	recorder.record(time.Now())

	raw, err := json.Marshal(s.analyticServerStat(recorder))
	if err != nil {
		t.Fatalf("marshal stat: %v", err)
	}
	assertKeys(t, raw, "sampled_at", "uptime", "loadavg", "cpu", "memory", "disk", "network")
	root := objectOf(t, raw)
	assertKeys(t, root["cpu"], "user", "system", "idle", "total")
	assertKeys(t, root["loadavg"], "load1", "load5", "load15")
	assertKeys(t, root["memory"], "total", "used", "cached", "free", "swap_used",
		"swap_total", "swap_cached", "swap_percent", "pressure")
	assertKeys(t, root["network"], "name", "bytesSent", "bytesRecv", "packetsSent", "packetsRecv",
		"errin", "errout", "dropin", "dropout", "fifoin", "fifoout")

	if sampledAt := decodeField[int64](t, root, "sampled_at"); sampledAt <= 0 {
		t.Fatalf("sampled_at = %d", sampledAt)
	}
}

func TestAnalyticNodeFrameShape(t *testing.T) {
	s, _ := newTestServer(t)
	recorder := s.analytics()
	recorder.record(time.Now())

	raw, err := json.Marshal(s.analyticNodeFrame(recorder))
	if err != nil {
		t.Fatalf("marshal node frame: %v", err)
	}
	assertKeys(t, raw, "node_runtime_info", "version", "cpu_num", "memory_total", "disk_total",
		"agent_mode", "agent_protocol", "avg_load", "cpu_percent", "memory_percent",
		"disk_percent", "network", "status", "response_at", "upstream_status_map")
	root := objectOf(t, raw)
	assertKeys(t, root["node_runtime_info"], "os", "arch", "ex_path", "cur_version", "in_docker")
	runtimeInfo := decodeField[analyticRuntimeInfo](t, root, "node_runtime_info")
	if runtimeInfo.OS == "" {
		t.Fatalf("runtime info = %+v", runtimeInfo)
	}
	protocol := decodeField[int](t, root, "agent_protocol")
	if protocol != 2 {
		t.Fatalf("agent_protocol = %d", protocol)
	}
	status := decodeField[bool](t, root, "status")
	if !status {
		t.Fatalf("node status should be true")
	}
}

func TestAnalyticStreamWebSocket(t *testing.T) {
	s, _ := newTestServer(t)
	server := httptest.NewServer(http.HandlerFunc(s.handleAnalyticStream))
	t.Cleanup(server.Close)

	conn, reader := dialTestWebSocket(t, "ws"+strings.TrimPrefix(server.URL, "http"))
	defer conn.Close()
	payload := readTestWSFrame(t, reader)
	assertKeys(t, payload, "sampled_at", "uptime", "loadavg", "cpu", "memory", "disk", "network")
	root := objectOf(t, payload)
	assertKeys(t, root["cpu"], "user", "system", "idle", "total")
	sampledAt := decodeField[int64](t, root, "sampled_at")
	if sampledAt <= 0 {
		t.Fatalf("sampled_at = %d", sampledAt)
	}
}

func TestAnalyticNodesWebSocket(t *testing.T) {
	s, _ := newTestServer(t)
	server := httptest.NewServer(http.HandlerFunc(s.handleAnalyticNodes))
	t.Cleanup(server.Close)

	conn, reader := dialTestWebSocket(t, "ws"+strings.TrimPrefix(server.URL, "http"))
	defer conn.Close()
	payload := readTestWSFrame(t, reader)
	root := objectOf(t, payload)
	if len(root) != 1 {
		t.Fatalf("node map should contain one entry: %s", payload)
	}
	entry, ok := root["0"]
	if !ok {
		t.Fatalf("node map key = %v", root)
	}
	assertKeys(t, entry, "node_runtime_info", "version", "cpu_num", "memory_total", "disk_total",
		"agent_mode", "agent_protocol", "avg_load", "cpu_percent", "memory_percent",
		"disk_percent", "network", "status", "response_at", "upstream_status_map")
}

func TestAnalyticRecorderCapacity(t *testing.T) {
	recorder := newAnalyticRecorder()
	for index := 0; index < 150; index++ {
		recorder.record(time.Now())
	}
	cpuUser, cpuTotal, netRecv, netSent, diskWrites, diskReads := recorder.snapshot()
	for name, length := range map[string]int{
		"cpuUser": len(cpuUser), "cpuTotal": len(cpuTotal),
		"netRecv": len(netRecv), "netSent": len(netSent),
		"diskWrites": len(diskWrites), "diskReads": len(diskReads),
	} {
		if length != analyticRecordCapacity {
			t.Fatalf("%s length = %d, want %d", name, length, analyticRecordCapacity)
		}
	}
}

func TestExpandAnalyticCPUInfo(t *testing.T) {
	socket := analyticCPUInfo{
		VendorID:  "GenuineIntel",
		Family:    "6",
		ModelName: "Test CPU",
		Cores:     4,
		Mhz:       2400,
		Flags:     []string{},
	}

	expanded := expandAnalyticCPUInfo([]analyticCPUInfo{socket}, 4)
	if len(expanded) != 4 {
		t.Fatalf("expanded length = %d, want 4", len(expanded))
	}
	seenCoreIDs := make(map[string]bool, len(expanded))
	for index, entry := range expanded {
		if entry.CPU != int32(index) {
			t.Fatalf("entry %d CPU = %d", index, entry.CPU)
		}
		if entry.CoreID == "" || seenCoreIDs[entry.CoreID] {
			t.Fatalf("entry %d CoreID = %q, want a distinct non-empty value", index, entry.CoreID)
		}
		seenCoreIDs[entry.CoreID] = true
		if entry.VendorID != socket.VendorID || entry.Family != socket.Family ||
			entry.ModelName != socket.ModelName || entry.Cores != socket.Cores ||
			entry.Mhz != socket.Mhz || entry.Flags == nil {
			t.Fatalf("entry %d did not preserve the socket fields: %+v", index, entry)
		}
	}

	second := socket
	second.Family = "7"
	multi := expandAnalyticCPUInfo([]analyticCPUInfo{socket, second}, 8)
	if len(multi) != 8 {
		t.Fatalf("multi-socket expanded length = %d, want 8", len(multi))
	}
	for index, entry := range multi {
		wantFamily := "6"
		if index >= 4 {
			wantFamily = "7"
		}
		if entry.CPU != int32(index) || entry.Family != wantFamily {
			t.Fatalf("multi-socket entry %d = CPU %d family %q", index, entry.CPU, entry.Family)
		}
	}

	if got := expandAnalyticCPUInfo([]analyticCPUInfo{socket, second}, 2); len(got) != 2 {
		t.Fatalf("already per-logical-CPU entries changed length to %d", len(got))
	}
	if got := expandAnalyticCPUInfo(nil, 4); len(got) != 0 {
		t.Fatalf("nil input expanded length = %d, want 0", len(got))
	}
	clamped := expandAnalyticCPUInfo([]analyticCPUInfo{socket, second}, 6)
	if len(clamped) != 6 {
		t.Fatalf("clamped expanded length = %d, want 6", len(clamped))
	}
}
