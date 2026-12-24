//go:build linux

package main

import (
	"bufio"
	"os"
	"strconv"
	"strings"
)

func readMemoryStat() memStat {
	values := map[string]uint64{}
	file, err := os.Open("/proc/meminfo")
	if err != nil {
		return memStat{}
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		key := strings.TrimSuffix(fields[0], ":")
		value, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		values[key] = value * 1024
	}

	total := values["MemTotal"]
	free := values["MemFree"]
	buffers := values["Buffers"]
	cached := values["Cached"]
	used := uint64(0)
	if total > free+buffers+cached {
		used = total - free - buffers - cached
	}
	pressure := 0.0
	if total > 0 {
		pressure = round2(float64(used) / float64(total) * 100)
	}
	swapTotal := values["SwapTotal"]
	swapFree := values["SwapFree"]
	swapUsed := uint64(0)
	if swapTotal > swapFree {
		swapUsed = swapTotal - swapFree
	}

	return memStat{
		Total:     humanizeIBytes(total),
		Used:      humanizeIBytes(used),
		Free:      humanizeIBytes(free),
		Cached:    humanizeIBytes(cached),
		SwapUsed:  humanizeIBytes(swapUsed),
		SwapTotal: humanizeIBytes(swapTotal),
		Pressure:  pressure,
	}
}

func readUptime() uint64 {
	raw, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return 0
	}
	seconds, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || seconds < 0 {
		return 0
	}
	return uint64(seconds)
}

func readLoad() *loadStat {
	raw, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return &loadStat{}
	}
	fields := strings.Fields(string(raw))
	if len(fields) < 3 {
		return &loadStat{}
	}
	parse := func(value string) float64 {
		parsed, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return 0
		}
		return parsed
	}
	return &loadStat{Load1: parse(fields[0]), Load5: parse(fields[1]), Load15: parse(fields[2])}
}

func readNetwork() netStat {
	file, err := os.Open("/proc/net/dev")
	if err != nil {
		return netStat{}
	}
	defer file.Close()

	total := netStat{Name: "analytic.network"}
	scanner := bufio.NewScanner(file)
	line := 0
	for scanner.Scan() {
		line++
		if line <= 2 {
			continue
		}
		parts := strings.SplitN(scanner.Text(), ":", 2)
		if len(parts) != 2 {
			continue
		}
		name := strings.TrimSpace(parts[0])
		if name == "lo" || strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "br-") ||
			strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "virbr") {
			continue
		}
		fields := strings.Fields(parts[1])
		if len(fields) < 16 {
			continue
		}
		number := func(index int) uint64 {
			value, err := strconv.ParseUint(fields[index], 10, 64)
			if err != nil {
				return 0
			}
			return value
		}
		total.BytesRecv += number(0)
		total.PacketsRecv += number(1)
		total.Errin += number(2)
		total.Dropin += number(3)
		total.Fifoin += number(4)
		total.BytesSent += number(8)
		total.PacketsSent += number(9)
		total.Errout += number(10)
		total.Dropout += number(11)
		total.Fifoout += number(12)
	}
	return total
}

func readCPUTimes() (cpuTimes, bool) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return cpuTimes{}, false
	}
	lines := strings.SplitN(string(raw), "\n", 2)
	fields := strings.Fields(lines[0])
	if len(fields) < 5 || fields[0] != "cpu" {
		return cpuTimes{}, false
	}
	values := make([]float64, 0, len(fields)-1)
	for _, field := range fields[1:] {
		parsed, err := strconv.ParseFloat(field, 64)
		if err != nil {
			return cpuTimes{}, false
		}
		values = append(values, parsed)
	}
	var total float64
	for _, value := range values {
		total += value
	}
	idle := values[3]
	iowait := 0.0
	if len(values) > 4 {
		iowait = values[4]
	}
	return cpuTimes{total: total, busy: total - idle - iowait}, true
}
