//go:build linux

package main

import (
	"context"
	"os"
	"strconv"
	"strings"
	"time"
)

func readLinuxCPUTimes() (idle, total uint64, ok bool) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0, false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return 0, 0, false
		}
		var vals []uint64
		for _, f := range fields[1:] {
			v, perr := strconv.ParseUint(f, 10, 64)
			if perr != nil {
				v = 0
			}
			vals = append(vals, v)
			total += v
		}
		idle = vals[3]
		if len(vals) > 4 {
			idle += vals[4] // iowait
		}
		return idle, total, true
	}
	return 0, 0, false
}

func readLinuxMemInfo() (usedBytes, totalBytes uint64) {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	var memTotalKB, memAvailKB, memFreeKB, buffersKB, cachedKB uint64
	hasAvail := false
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		v, perr := strconv.ParseUint(fields[1], 10, 64)
		if perr != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			memTotalKB = v
		case "MemAvailable:":
			memAvailKB = v
			hasAvail = true
		case "MemFree:":
			memFreeKB = v
		case "Buffers:":
			buffersKB = v
		case "Cached:":
			cachedKB = v
		}
	}
	if memTotalKB == 0 {
		return 0, 0
	}
	availKB := memAvailKB
	if !hasAvail {
		availKB = memFreeKB + buffersKB + cachedKB
	}
	if availKB > memTotalKB {
		availKB = memTotalKB
	}
	return (memTotalKB - availKB) * 1024, memTotalKB * 1024
}

func readLinuxUptimeSec() int64 {
	raw, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return 0
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || v < 0 {
		return 0
	}
	return int64(v)
}

func sampleHostMetricsOS(ctx context.Context) (hostMetricsSample, error) {
	idle1, total1, ok1 := readLinuxCPUTimes()
	if ok1 {
		if serr := sleepWithContext(ctx, hostMetricsSampleWindow); serr != nil {
			return hostMetricsSample{}, serr
		}
	}
	var cpuPct float64
	if ok1 {
		if idle2, total2, ok2 := readLinuxCPUTimes(); ok2 && total2 > total1 {
			dTotal := total2 - total1
			dIdle := uint64(0)
			if idle2 >= idle1 {
				dIdle = idle2 - idle1
			}
			if dTotal >= dIdle {
				cpuPct = float64(dTotal-dIdle) * 100.0 / float64(dTotal)
			}
		}
	}
	usedMem, totalMem := readLinuxMemInfo()
	return hostMetricsSample{
		CPUPercent:    clampPercent1(cpuPct),
		MemUsedBytes:  usedMem,
		MemTotalBytes: totalMem,
		UptimeSec:     readLinuxUptimeSec(),
		SampledAt:     time.Now(),
	}, nil
}
