package main

import (
	"os"
	"runtime/debug"
	"runtime/metrics"
	"time"
)

// Keep the Go heap tight alongside GPU textures and native window/driver
// allocations so idle RSS stays comparable to native terminals without
// thrashing GC on live fonts or terminal history. Respect explicit user env.
func configureGUIMemory() func() {
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(50)
	}
	userLimit := os.Getenv("GOMEMLIMIT") != ""
	if !userLimit {
		debug.SetMemoryLimit(guiMemoryBudget(0))
	}
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		samples := []metrics.Sample{
			{Name: "/gc/heap/live:bytes"},
			{Name: "/memory/classes/heap/free:bytes"},
		}
		lastScavenge := time.Now()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				metrics.Read(samples)
				live := samples[0].Value.Uint64()
				free := samples[1].Value.Uint64()
				if !userLimit {
					debug.SetMemoryLimit(guiMemoryBudget(live))
				}
				// Proactively return large idle heap spans to the OS so macOS
				// Activity Monitor reflects reclaimed memory promptly instead
				// of waiting minutes for the background scavenger.
				if free >= 16<<20 && time.Since(lastScavenge) >= 15*time.Second {
					debug.FreeOSMemory()
					lastScavenge = time.Now()
				}
			}
		}
	}()
	return func() { close(done) }
}

// A limit below the live fonts/history makes every allocation assist GC and
// can pause input for hundreds of milliseconds. Preserve 32 MiB of headroom;
// never try to meet a target by repeatedly collecting live data.
func guiMemoryBudget(live uint64) int64 {
	const headroom = 32 << 20
	const maxLimit = uint64(1<<63 - 1)
	if live > maxLimit-headroom {
		return int64(maxLimit)
	}
	return max(64<<20, int64(live+headroom))
}
