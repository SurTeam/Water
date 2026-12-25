package goservercmd

import (
	"os"
	"runtime/debug"
	"runtime/metrics"
	"time"
)

// configureDaemonMemory keeps the long-lived headless server and PTY supervisor
// processes lean in RSS while respecting explicit user GOGC/GOMEMLIMIT settings.
func configureDaemonMemory(ptySupervisor bool) func() {
	if os.Getenv("GOGC") == "" {
		if ptySupervisor {
			debug.SetGCPercent(35)
		} else {
			debug.SetGCPercent(50)
		}
	}
	floor := int64(64 << 20)
	headroom := uint64(32 << 20)
	scavengeThreshold := uint64(12 << 20)
	if ptySupervisor {
		floor = 32 << 20
		headroom = 16 << 20
		scavengeThreshold = 8 << 20
	}
	budgetFor := func(live uint64) int64 {
		const maxLimit = uint64(1<<63 - 1)
		if live > maxLimit-headroom {
			return int64(maxLimit)
		}
		return max(floor, int64(live+headroom))
	}
	userLimit := os.Getenv("GOMEMLIMIT") != ""
	if !userLimit {
		debug.SetMemoryLimit(budgetFor(0))
	}
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(time.Second)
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
					debug.SetMemoryLimit(budgetFor(live))
				}
				if free >= scavengeThreshold && time.Since(lastScavenge) >= 20*time.Second {
					debug.FreeOSMemory()
					lastScavenge = time.Now()
				}
			}
		}
	}()
	return func() { close(done) }
}
