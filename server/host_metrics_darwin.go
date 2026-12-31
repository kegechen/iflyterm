//go:build darwin

package main

import (
	"context"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func readDarwinUptimeSec() int64 {
	tv, err := unix.SysctlTimeval("kern.boottime")
	if err != nil || tv == nil || tv.Sec <= 0 {
		return 0
	}
	up := time.Now().Unix() - tv.Sec
	if up < 0 {
		return 0
	}
	return up
}

func readDarwinMemBytes(ctx context.Context) (usedBytes, totalBytes uint64) {
	totalBytes, _ = unix.SysctlUint64("hw.memsize")
	out, err := exec.CommandContext(ctx, "vm_stat").Output()
	if err != nil || len(out) == 0 {
		return 0, totalBytes
	}
	pageSize := uint64(4096)
	var pagesActive, pagesWired, pagesCompressed uint64
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "page size of ") {
			if idx := strings.Index(line, "page size of "); idx >= 0 {
				rest := line[idx+len("page size of "):]
				if fields := strings.Fields(rest); len(fields) > 0 {
					if ps, perr := strconv.ParseUint(fields[0], 10, 64); perr == nil && ps > 0 {
						pageSize = ps
					}
				}
			}
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		valStr := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(parts[1]), "."))
		v, perr := strconv.ParseUint(valStr, 10, 64)
		if perr != nil {
			continue
		}
		switch strings.TrimSpace(parts[0]) {
		case "Pages active":
			pagesActive = v
		case "Pages wired down":
			pagesWired = v
		case "Pages occupied by compressor":
			pagesCompressed = v
		}
	}
	usedBytes = (pagesActive + pagesWired + pagesCompressed) * pageSize
	if totalBytes > 0 && usedBytes > totalBytes {
		usedBytes = totalBytes
	}
	return usedBytes, totalBytes
}

func readDarwinCPUPercent(ctx context.Context) float64 {
	// Sum per-process %CPU via ps and normalize by logical cores (fast, zero-CGO, bounded timeout).
	out, err := exec.CommandContext(ctx, "ps", "-A", "-o", "%cpu=").Output()
	if err != nil || len(out) == 0 {
		return 0
	}
	var sum float64
	for _, f := range strings.Fields(string(out)) {
		if v, perr := strconv.ParseFloat(f, 64); perr == nil && v > 0 {
			sum += v
		}
	}
	cores := float64(runtime.NumCPU())
	if cores <= 0 {
		cores = 1
	}
	return clampPercent1(sum / cores)
}

func sampleHostMetricsOS(ctx context.Context) (hostMetricsSample, error) {
	usedMem, totalMem := readDarwinMemBytes(ctx)
	cpuPct := readDarwinCPUPercent(ctx)
	return hostMetricsSample{
		CPUPercent:    cpuPct,
		MemUsedBytes:  usedMem,
		MemTotalBytes: totalMem,
		UptimeSec:     readDarwinUptimeSec(),
		SampledAt:     time.Now(),
	}, nil
}
