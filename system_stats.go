package kvm

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The data sources and formulas below intentionally mirror the on-device screen
// monitor in ~/kvm_project/kvm_display/update.c so that the web UI and the HDMI
// screen always report the same numbers.
const (
	systemStatsNetworkInterface = "eth0"
	systemStatsThermalZonePath  = "/sys/class/thermal/thermal_zone0/temp"
)

// SystemStats is one monitor sample. Percentages are 0-100, network rates are
// megabits per second, matching what kvm_display renders.
type SystemStats struct {
	CPUUsage float64 `json:"cpu_usage"`
	MemUsage float64 `json:"mem_usage"`
	CPUTemp  float64 `json:"cpu_temp"`
	DownMbps float64 `json:"down_mbps"`
	UpMbps   float64 `json:"up_mbps"`
}

type cpuTimes struct {
	total uint64
	idle  uint64
}

type netCounters struct {
	rx uint64
	tx uint64
}

var (
	systemStatsMu sync.Mutex

	cpuPrevTimes cpuTimes
	cpuPrevAt    time.Time
	cpuLastUsage float64

	netPrevCounters netCounters
	netPrevAt       time.Time
	netLastDown     float64
	netLastUp       float64
)

// readCPUTimes parses the aggregate "cpu" line of /proc/stat. Like kvm_display it
// sums user..softirq and treats only "idle" as idle time, so iowait counts as
// busy on both readouts.
func readCPUTimes() (cpuTimes, bool) {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return cpuTimes{}, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)[1:]
		if len(fields) < 7 {
			return cpuTimes{}, false
		}
		var total uint64
		for i := 0; i < 7; i++ {
			value, err := strconv.ParseUint(fields[i], 10, 64)
			if err != nil {
				return cpuTimes{}, false
			}
			total += value
		}
		idle, err := strconv.ParseUint(fields[3], 10, 64)
		if err != nil {
			return cpuTimes{}, false
		}
		return cpuTimes{total: total, idle: idle}, true
	}
	return cpuTimes{}, false
}

// readMemoryPercent mirrors kvm_display: used = MemTotal - MemAvailable, falling
// back to MemFree + Buffers + Cached when MemAvailable is unavailable.
func readMemoryPercent() (float64, bool) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, false
	}
	var total, available, free, buffers, cached uint64
	var totalSet bool
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		value, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			total, totalSet = value, true
		case "MemAvailable:":
			available = value
		case "MemFree:":
			free = value
		case "Buffers:":
			buffers = value
		case "Cached:":
			cached = value
		}
	}
	if !totalSet || total == 0 {
		return 0, false
	}
	if available == 0 {
		available = free + buffers + cached
	}
	if available > total {
		available = total
	}
	used := total - available
	// Integer division mirrors kvm_display's get_ram_usage().
	return float64(used * 100 / total), true
}

// readCPUTempC reads the SoC junction temperature in Celsius, rounded the same
// way kvm_display does: (millidegrees + 50) / 1000.
func readCPUTempC() (float64, bool) {
	data, err := os.ReadFile(systemStatsThermalZonePath)
	if err != nil {
		return 0, false
	}
	raw, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return 0, false
	}
	return float64((raw + 50) / 1000), true
}

// readNetCounters reads the rx/tx byte counters of one interface from
// /proc/net/dev.
func readNetCounters(iface string) (netCounters, bool) {
	data, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		return netCounters{}, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		name, counters, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(name) != iface {
			continue
		}
		fields := strings.Fields(counters)
		if len(fields) < 9 {
			return netCounters{}, false
		}
		rx, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			return netCounters{}, false
		}
		tx, err := strconv.ParseUint(fields[8], 10, 64)
		if err != nil {
			return netCounters{}, false
		}
		return netCounters{rx: rx, tx: tx}, true
	}
	return netCounters{}, false
}

// rpcGetSystemStats reports the current monitor sample. It keeps the previous
// counters in memory instead of sleeping, so a caller polling once per second
// gets exactly the same 1 s window kvm_display uses.
func rpcGetSystemStats() (SystemStats, error) {
	systemStatsMu.Lock()
	defer systemStatsMu.Unlock()

	now := time.Now()

	if times, ok := readCPUTimes(); ok {
		if !cpuPrevAt.IsZero() && times.total > cpuPrevTimes.total {
			totalDiff := times.total - cpuPrevTimes.total
			idleDiff := times.idle - cpuPrevTimes.idle
			if totalDiff > 0 {
				cpuLastUsage = float64(uint64(100*(1-float64(idleDiff)/float64(totalDiff)) + 0.5))
			}
		}
		cpuPrevTimes = times
		cpuPrevAt = now
	}

	if counters, ok := readNetCounters(systemStatsNetworkInterface); ok {
		elapsed := now.Sub(netPrevAt).Seconds()
		if !netPrevAt.IsZero() && elapsed >= 0.1 &&
			counters.rx >= netPrevCounters.rx && counters.tx >= netPrevCounters.tx {
			netLastDown = float64(counters.rx-netPrevCounters.rx) * 8.0 / (elapsed * 1e6)
			netLastUp = float64(counters.tx-netPrevCounters.tx) * 8.0 / (elapsed * 1e6)
		}
		netPrevCounters = counters
		netPrevAt = now
	}

	stats := SystemStats{
		CPUUsage: cpuLastUsage,
		DownMbps: netLastDown,
		UpMbps:   netLastUp,
	}
	if mem, ok := readMemoryPercent(); ok {
		stats.MemUsage = mem
	}
	if temp, ok := readCPUTempC(); ok {
		stats.CPUTemp = temp
	}
	return stats, nil
}
