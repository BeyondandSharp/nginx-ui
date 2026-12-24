//go:build linux

package main

import (
	"bufio"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// --- /proc readers -------------------------------------------------------

func readAnalyticCPUTimes() (analyticCPUTimes, bool) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return analyticCPUTimes{}, false
	}
	scanner := bufio.NewScanner(strings.NewReader(string(raw)))
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return analyticCPUTimes{}, false
		}
		values := make([]float64, 10)
		for index := 0; index < len(values) && index+1 < len(fields); index++ {
			parsed, err := strconv.ParseFloat(fields[index+1], 64)
			if err != nil {
				return analyticCPUTimes{}, false
			}
			values[index] = parsed
		}
		return analyticCPUTimes{
			user:      values[0],
			nice:      values[1],
			system:    values[2],
			idle:      values[3],
			iowait:    values[4],
			irq:       values[5],
			softirq:   values[6],
			steal:     values[7],
			guest:     values[8],
			guestNice: values[9],
		}, true
	}
	return analyticCPUTimes{}, false
}

func readAnalyticNetwork() analyticIOStat {
	counted := countedAnalyticInterfaces()
	stat := analyticIOStat{Name: "analytic.network"}
	file, err := os.Open("/proc/net/dev")
	if err != nil {
		return stat
	}
	defer file.Close()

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
		if !counted[name] {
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
		stat.BytesRecv += number(0)
		stat.PacketsRecv += number(1)
		stat.Errin += number(2)
		stat.Dropin += number(3)
		stat.Fifoin += number(4)
		stat.BytesSent += number(8)
		stat.PacketsSent += number(9)
		stat.Errout += number(10)
		stat.Dropout += number(11)
		stat.Fifoout += number(12)
	}
	return stat
}

func readDiskIOCounters() (reads, writes uint64) {
	file, err := os.Open("/proc/diskstats")
	if err != nil {
		return 0, 0
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 14 {
			continue
		}
		readCount, readErr := strconv.ParseUint(fields[3], 10, 64)
		writeCount, writeErr := strconv.ParseUint(fields[7], 10, 64)
		if readErr != nil || writeErr != nil {
			continue
		}
		reads += readCount
		writes += writeCount
	}
	return reads, writes
}

func readAnalyticMemoryStat() analyticMemStat {
	values, err := readMeminfoBytes()
	if err != nil {
		return analyticMemStat{}
	}
	total := values["MemTotal"]
	available, hasAvailable := values["MemAvailable"]
	cached := values["Cached"] + values["SReclaimable"]
	free := values["MemFree"]
	if !hasAvailable {
		available = cached + free
	}
	used := uint64(0)
	if total > available {
		used = total - available
	}
	swapTotal := values["SwapTotal"]
	swapFree := values["SwapFree"]
	swapUsed := uint64(0)
	if swapTotal > swapFree {
		swapUsed = swapTotal - swapFree
	}
	swapPercent := round2(100 * float64(swapTotal-swapFree) / max(float64(swapTotal), 1))
	pressure := 0.0
	if total > 0 {
		pressure = round2(float64(used) / float64(total) * 100)
	}
	return analyticMemStat{
		Total:       humanizeIBytes(total),
		Used:        humanizeIBytes(used),
		Cached:      humanizeIBytes(cached),
		Free:        humanizeIBytes(free),
		SwapUsed:    humanizeIBytes(swapUsed),
		SwapTotal:   humanizeIBytes(swapTotal),
		SwapCached:  humanizeIBytes(values["SwapCached"]),
		SwapPercent: swapPercent,
		Pressure:    pressure,
	}
}

func readMeminfoBytes() (map[string]uint64, error) {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return nil, err
	}
	values := make(map[string]uint64, 64)
	scanner := bufio.NewScanner(strings.NewReader(string(raw)))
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
	return values, nil
}

var analyticVirtualFilesystems = map[string]bool{
	"proc": true, "sysfs": true, "devfs": true, "devpts": true, "tmpfs": true,
	"debugfs": true, "securityfs": true, "cgroup": true, "cgroup2": true,
	"pstore": true, "bpf": true, "tracefs": true, "hugetlbfs": true,
	"mqueue": true, "overlay": true, "autofs": true, "binfmt_misc": true,
	"configfs": true, "fusectl": true, "rpc_pipefs": true, "selinuxfs": true,
	"systemd-1": true, "none": true, "nfs": true, "nfs4": true, "cifs": true,
	"smb": true, "smbfs": true, "afpfs": true, "webdav": true, "ftpfs": true,
}

func readAnalyticDiskUsage() analyticDiskStat {
	stat := analyticDiskStat{Partitions: []analyticPartitionStat{}}
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return stat
	}
	var totalSize, totalUsed uint64
	seen := make(map[uint64]struct{})

	scanner := bufio.NewScanner(strings.NewReader(string(raw)))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 3 {
			continue
		}
		device := unescapeMountField(fields[0])
		mountpoint := unescapeMountField(fields[1])
		fstype := fields[2]
		if analyticVirtualFilesystems[fstype] {
			continue
		}
		total, free, err := filesystemStats(mountpoint)
		if err != nil {
			continue
		}
		used := uint64(0)
		if total > free {
			used = total - free
		}
		percentage := 0.0
		if total > 0 {
			percentage = round2(float64(used) / float64(total) * 100)
		}
		stat.Partitions = append(stat.Partitions, analyticPartitionStat{
			Mountpoint: mountpoint,
			Device:     device,
			Fstype:     fstype,
			Total:      humanizeIBytes(total),
			Used:       humanizeIBytes(used),
			Free:       humanizeIBytes(free),
			Percentage: percentage,
		})

		if dev, ok := deviceID(mountpoint); ok {
			if _, dup := seen[dev]; dup {
				continue
			}
			seen[dev] = struct{}{}
		}
		totalSize += total
		totalUsed += used
	}
	overall := 0.0
	if totalSize > 0 {
		overall = round2(float64(totalUsed) / float64(totalSize) * 100)
	}
	stat.Total = humanizeIBytes(totalSize)
	stat.Used = humanizeIBytes(totalUsed)
	stat.Percentage = overall
	return stat
}

func unescapeMountField(value string) string {
	if !strings.Contains(value, "\\") {
		return value
	}
	var builder strings.Builder
	for index := 0; index < len(value); index++ {
		if value[index] == '\\' && index+3 < len(value) {
			code, err := strconv.ParseUint(value[index+1:index+4], 8, 8)
			if err == nil {
				builder.WriteByte(byte(code))
				index += 3
				continue
			}
		}
		builder.WriteByte(value[index])
	}
	return builder.String()
}

func readAnalyticCPUInfo() []analyticCPUInfo {
	infos := []analyticCPUInfo{}
	raw, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return infos
	}
	for _, block := range strings.Split(string(raw), "\n\n") {
		fields := make(map[string]string)
		for _, line := range strings.Split(block, "\n") {
			key, value, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			fields[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
		if _, ok := fields["processor"]; !ok {
			continue
		}
		cpu, _ := strconv.ParseInt(fields["processor"], 10, 32)
		family, _ := strconv.ParseInt(fields["cpu family"], 10, 32)
		model, _ := strconv.ParseInt(fields["model"], 10, 32)
		stepping, _ := strconv.ParseInt(fields["stepping"], 10, 32)
		cores, _ := strconv.ParseInt(fields["cpu cores"], 10, 32)
		mhz, _ := strconv.ParseFloat(fields["cpu MHz"], 64)
		infos = append(infos, analyticCPUInfo{
			CPU:        int32(cpu),
			VendorID:   fields["vendor_id"],
			Family:     strconv.FormatInt(family, 10),
			Model:      strconv.FormatInt(model, 10),
			Stepping:   int32(stepping),
			PhysicalID: fields["physical id"],
			CoreID:     fields["core id"],
			Cores:      int32(cores),
			ModelName:  fields["model name"],
			Mhz:        mhz,
			CacheSize:  parseCacheSizeKB(fields["cache size"]),
			Flags:      strings.Fields(fields["flags"]),
			Microcode:  fields["microcode"],
		})
	}
	return infos
}

func parseCacheSizeKB(value string) int32 {
	fields := strings.Fields(value)
	if len(fields) == 0 {
		return 0
	}
	parsed, err := strconv.ParseInt(fields[0], 10, 32)
	if err != nil {
		return 0
	}
	return int32(parsed)
}

func readAnalyticHostInfo() analyticHostInfo {
	hostname, _ := os.Hostname()
	uptime := readUptime()
	platform, family, version := readOSRelease()
	// The controller's handler maps these two spellings for display.
	switch platform {
	case "ubuntu":
		platform = "Ubuntu"
	case "centos":
		platform = "CentOS"
	}
	return analyticHostInfo{
		Hostname:        hostname,
		Uptime:          uptime,
		BootTime:        readBootTime(uptime),
		Procs:           readProcessCount(),
		OS:              runtime.GOOS,
		Platform:        platform,
		PlatformFamily:  family,
		PlatformVersion: version,
		KernelVersion:   strings.TrimSpace(readFileString("/proc/sys/kernel/osrelease")),
		KernelArch:      runtime.GOARCH,
		HostID:          readHostID(),
	}
}

func readBootTime(uptime uint64) uint64 {
	raw, err := os.ReadFile("/proc/stat")
	if err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if !strings.HasPrefix(line, "btime ") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 2 {
				break
			}
			if boot, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				return boot
			}
			break
		}
	}
	now := uint64(time.Now().Unix())
	if now > uptime {
		return now - uptime
	}
	return 0
}

func readProcessCount() uint64 {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	var count uint64
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if _, err := strconv.Atoi(entry.Name()); err == nil {
			count++
		}
	}
	return count
}

func readOSRelease() (platform, family, version string) {
	raw, err := os.ReadFile("/etc/os-release")
	if err != nil {
		raw, err = os.ReadFile("/usr/lib/os-release")
		if err != nil {
			return "", "", ""
		}
	}
	values := make(map[string]string)
	scanner := bufio.NewScanner(strings.NewReader(string(raw)))
	for scanner.Scan() {
		key, value, ok := strings.Cut(scanner.Text(), "=")
		if !ok {
			continue
		}
		values[strings.TrimSpace(key)] = strings.Trim(strings.TrimSpace(value), `"'`)
	}
	platform = strings.ToLower(values["ID"])
	version = values["VERSION_ID"]
	if like := strings.Fields(values["ID_LIKE"]); len(like) > 0 {
		family = strings.ToLower(like[0])
	}
	switch platform {
	case "debian", "ubuntu", "linuxmint", "raspbian", "kylin", "cumuluslinux", "uos", "deepin":
		family = "debian"
	case "fedora":
		family = "fedora"
	case "oracle", "centos", "redhat", "scientific", "amazon", "xenserver", "cloudlinux", "rocky", "almalinux":
		family = "rhel"
	case "suse", "opensuse", "opensuse-leap", "opensuse-tumbleweed", "sles", "sled":
		family = "suse"
	case "gentoo":
		family = "gentoo"
	case "slackware":
		family = "slackware"
	case "arch":
		family = "arch"
	case "alpine":
		family = "alpine"
	case "nixos":
		family = "nixos"
	}
	return platform, family, version
}

func readHostID() string {
	if value := strings.ToLower(strings.TrimSpace(readFileString("/sys/class/dmi/id/product_uuid"))); value != "" {
		return value
	}
	if value := strings.TrimSpace(readFileString("/etc/machine-id")); len(value) == 32 {
		return value[0:8] + "-" + value[8:12] + "-" + value[12:16] + "-" + value[16:20] + "-" + value[20:32]
	}
	return strings.ToLower(strings.TrimSpace(readFileString("/proc/sys/kernel/random/boot_id")))
}

func readFileString(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(raw)
}
