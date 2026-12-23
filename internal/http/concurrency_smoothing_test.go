package http

import (
	"testing"

	"github.com/shirou/gopsutil/v4/cpu"
)

func TestSmoothReadingIgnoresOneBurstButFollowsSteadyLoad(t *testing.T) {
	cfg := concurrencyConfig{MaxCPUPercent: 80}
	gpu := 0.0
	reading := resourceReading{CPUPercent: 50, GPUPercent: &gpu}
	burst := 100.0

	reading = smoothReading(reading, resourceReading{CPUPercent: 100, RAMPercent: 90, GPUPercent: &burst})
	if resourceBlockReasonFor(cfg, reading) != "" {
		t.Fatalf("one burst blocked the queue: %+v", reading)
	}
	if reading.RAMPercent != 90 || *reading.GPUPercent != 35 {
		t.Fatalf("reading = %+v, gpu = %v", reading, *reading.GPUPercent)
	}
	for range 3 {
		reading = smoothReading(reading, resourceReading{CPUPercent: 100, GPUPercent: &burst})
	}
	if resourceBlockReasonFor(cfg, reading) == "" {
		t.Fatalf("40 s of full load did not block the queue: %+v", reading)
	}
}

func TestCPUBusyPercentCoversTheWholeInterval(t *testing.T) {
	previous := cpu.TimesStat{User: 100, System: 50, Idle: 1000}
	next := cpu.TimesStat{User: 160, System: 80, Idle: 1010}
	if pct, ok := cpuBusyPercent(previous, next); !ok || pct != 90 {
		t.Fatalf("busy = %v, %v, want 90", pct, ok)
	}
	if _, ok := cpuBusyPercent(next, next); ok {
		t.Fatal("an empty interval gave a reading")
	}
}
