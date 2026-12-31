//go:build !windows && !linux && !darwin

package main

import (
	"context"
	"time"
)

func sampleHostMetricsOS(ctx context.Context) (hostMetricsSample, error) {
	_ = ctx
	return hostMetricsSample{
		SampledAt: time.Now(),
	}, nil
}
