//go:build windows

package main

import (
	"context"
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	hostMetricsKernel32       = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalMemoryStatusEx  = hostMetricsKernel32.NewProc("GlobalMemoryStatusEx")
	procGetSystemTimesMetrics = hostMetricsKernel32.NewProc("GetSystemTimes")
	procGetTickCount64Metrics = hostMetricsKernel32.NewProc("GetTickCount64")
)

type winMemoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

func readWinSystemTimes() (idle, kernel, user uint64, err error) {
	var fIdle, fKernel, fUser windows.Filetime
	r1, _, callErr := procGetSystemTimesMetrics.Call(
		uintptr(unsafe.Pointer(&fIdle)),
		uintptr(unsafe.Pointer(&fKernel)),
		uintptr(unsafe.Pointer(&fUser)),
	)
	if r1 == 0 {
		return 0, 0, 0, fmt.Errorf("GetSystemTimes failed: %w", callErr)
	}
	toU64 := func(ft windows.Filetime) uint64 {
		return (uint64(ft.HighDateTime) << 32) | uint64(ft.LowDateTime)
	}
	return toU64(fIdle), toU64(fKernel), toU64(fUser), nil
}

func readWinMemoryStatus() (usedBytes, totalBytes uint64, err error) {
	var st winMemoryStatusEx
	st.Length = uint32(unsafe.Sizeof(st))
	r1, _, callErr := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&st)))
	if r1 == 0 {
		return 0, 0, fmt.Errorf("GlobalMemoryStatusEx failed: %w", callErr)
	}
	total := st.TotalPhys
	used := uint64(0)
	if total >= st.AvailPhys {
		used = total - st.AvailPhys
	}
	return used, total, nil
}

func readWinUptimeSec() int64 {
	r1, _, _ := procGetTickCount64Metrics.Call()
	return int64(uint64(r1) / 1000)
}

func sampleHostMetricsOS(ctx context.Context) (hostMetricsSample, error) {
	idle1, kernel1, user1, err1 := readWinSystemTimes()
	if err1 == nil {
		if serr := sleepWithContext(ctx, hostMetricsSampleWindow); serr != nil {
			return hostMetricsSample{}, serr
		}
	}
	var cpuPct float64
	if err1 == nil {
		if idle2, kernel2, user2, err2 := readWinSystemTimes(); err2 == nil &&
			idle2 >= idle1 && kernel2 >= kernel1 && user2 >= user1 {
			dIdle := idle2 - idle1
			dTotal := (kernel2 - kernel1) + (user2 - user1)
			if dTotal > 0 && dTotal >= dIdle {
				cpuPct = float64(dTotal-dIdle) * 100.0 / float64(dTotal)
			}
		}
	}

	usedMem, totalMem, memErr := readWinMemoryStatus()
	if memErr != nil && err1 != nil {
		return hostMetricsSample{}, memErr
	}

	return hostMetricsSample{
		CPUPercent:    clampPercent1(cpuPct),
		MemUsedBytes:  usedMem,
		MemTotalBytes: totalMem,
		UptimeSec:     readWinUptimeSec(),
		SampledAt:     time.Now(),
	}, nil
}
