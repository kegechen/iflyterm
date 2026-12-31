package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	hostMetricsCacheTTL     = 2 * time.Second
	hostMetricsSampleWindow = 180 * time.Millisecond
)

// HostMetricsResponse matches the v1.2.0 on-demand host health API schema.
type HostMetricsResponse struct {
	OK                bool    `json:"ok"`
	HostOS            string  `json:"host_os"`
	Arch              string  `json:"arch"`
	CPUCores          int     `json:"cpu_cores"`
	CPUPercent        float64 `json:"cpu_percent"`
	MemUsedBytes      uint64  `json:"mem_used_bytes"`
	MemTotalBytes     uint64  `json:"mem_total_bytes"`
	MemPercent        float64 `json:"mem_percent"`
	UptimeSec         int64   `json:"uptime_sec"`
	ServerVersion     string  `json:"server_version"`
	LiveSessionsCount int     `json:"live_sessions_count"`
	SampledAtMs       int64   `json:"sampled_at_ms"`
}

type hostMetricsSample struct {
	CPUPercent    float64
	MemUsedBytes  uint64
	MemTotalBytes uint64
	MemPercent    float64
	UptimeSec     int64
	SampledAt     time.Time
}

// hostMetricsCollector performs strictly on-demand host CPU/memory/uptime sampling
// with ZERO background goroutines, singleflight deduplication, and a short 2s cache.
type hostMetricsCollector struct {
	mu       sync.Mutex
	cached   hostMetricsSample
	hasCache bool
	cacheTTL time.Duration
	sf       convSingleflight[hostMetricsSample]
	sampleFn func(ctx context.Context) (hostMetricsSample, error)
	nowFn    func() time.Time
}

func newHostMetricsCollector() *hostMetricsCollector {
	return &hostMetricsCollector{
		cacheTTL: hostMetricsCacheTTL,
		sampleFn: sampleHostMetricsOS,
		nowFn:    time.Now,
	}
}

func (c *hostMetricsCollector) now() time.Time {
	if c != nil && c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

func clampPercent1(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return math.Round(v*10) / 10
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *hostMetricsCollector) Collect(ctx context.Context, liveSessionsCount int) (HostMetricsResponse, error) {
	now := c.now()
	ttl := c.cacheTTL
	if ttl <= 0 {
		ttl = hostMetricsCacheTTL
	}

	c.mu.Lock()
	if c.hasCache && now.Sub(c.cached.SampledAt) < ttl {
		s := c.cached
		c.mu.Unlock()
		return buildHostMetricsResponse(s, liveSessionsCount), nil
	}
	c.mu.Unlock()

	sample, err := c.sf.Do("host_metrics", func() (hostMetricsSample, error) {
		curNow := c.now()
		c.mu.Lock()
		if c.hasCache && curNow.Sub(c.cached.SampledAt) < ttl {
			s := c.cached
			c.mu.Unlock()
			return s, nil
		}
		c.mu.Unlock()

		fn := c.sampleFn
		if fn == nil {
			fn = sampleHostMetricsOS
		}
		// Always use a fixed 3s sampling context inside singleflight so a single caller with a
		// very short remaining deadline cannot abort shared concurrent callers.
		sampleCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		var s hostMetricsSample
		var serr error
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					log.Printf("[host-metrics] recovered panic in sampler: %v", rec)
					serr = fmt.Errorf("host metrics sample panicked: %v", rec)
				}
			}()
			s, serr = fn(sampleCtx)
		}()
		if serr != nil {
			return hostMetricsSample{}, serr
		}
		if s.SampledAt.IsZero() {
			s.SampledAt = c.now()
		}
		s.CPUPercent = clampPercent1(s.CPUPercent)
		if s.MemTotalBytes > 0 {
			if s.MemUsedBytes > s.MemTotalBytes {
				s.MemUsedBytes = s.MemTotalBytes
			}
			s.MemPercent = clampPercent1(float64(s.MemUsedBytes) * 100.0 / float64(s.MemTotalBytes))
		} else {
			s.MemPercent = clampPercent1(s.MemPercent)
		}
		if s.UptimeSec < 0 {
			s.UptimeSec = 0
		}

		c.mu.Lock()
		c.cached = s
		c.hasCache = true
		c.mu.Unlock()
		return s, nil
	})
	if err != nil {
		return HostMetricsResponse{}, err
	}
	return buildHostMetricsResponse(sample, liveSessionsCount), nil
}

func buildHostMetricsResponse(s hostMetricsSample, liveSessionsCount int) HostMetricsResponse {
	if liveSessionsCount < 0 {
		liveSessionsCount = 0
	}
	ver := strings.TrimPrefix(strings.TrimSpace(currentVersion()), "v")
	return HostMetricsResponse{
		OK:                true,
		HostOS:            runtime.GOOS,
		Arch:              runtime.GOARCH,
		CPUCores:          runtime.NumCPU(),
		CPUPercent:        clampPercent1(s.CPUPercent),
		MemUsedBytes:      s.MemUsedBytes,
		MemTotalBytes:     s.MemTotalBytes,
		MemPercent:        clampPercent1(s.MemPercent),
		UptimeSec:         s.UptimeSec,
		ServerVersion:     ver,
		LiveSessionsCount: liveSessionsCount,
		SampledAtMs:       s.SampledAt.UnixMilli(),
	}
}

func registerHostMetricsRoute(
	mux *http.ServeMux,
	checkAuth func(http.ResponseWriter, *http.Request) bool,
	liveSessionsCountFn func() int,
) {
	registerHostMetricsRouteWithCollector(mux, checkAuth, newHostMetricsCollector(), liveSessionsCountFn)
}

func registerHostMetricsRouteWithCollector(
	mux *http.ServeMux,
	checkAuth func(http.ResponseWriter, *http.Request) bool,
	collector *hostMetricsCollector,
	liveSessionsCountFn func() int,
) {
	if collector == nil {
		collector = newHostMetricsCollector()
	}
	mux.HandleFunc("/api/host/metrics", func(w http.ResponseWriter, r *http.Request) {
		if checkAuth != nil && !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		liveCount := 0
		if liveSessionsCountFn != nil {
			liveCount = liveSessionsCountFn()
		}
		resp, err := collector.Collect(r.Context(), liveCount)
		if err != nil {
			log.Printf("[host-metrics] sample failed: %v", err)
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    false,
				"error": "主机资源采样失败，请稍后重试",
			})
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(resp)
	})
}
