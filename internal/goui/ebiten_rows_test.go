package goui

import (
	"testing"

	"github.com/SurTeam/Water/internal/govt"
)

func TestRecycleNativeRowsUnchanged(t *testing.T) {
	// Duplicate hashes must retain their original slots on an unchanged draw.
	cache := nativeTerminalTexture{rows: map[int]nativeRowTexture{0: {hash: 10}, 1: {hash: 10}, 2: {hash: 0}}}
	v := &TerminalView{cache: map[int]preparedRow{0: {hash: 10}, 1: {hash: 10}, 2: {hash: 0}}}
	rows := []govt.Row{{Hash: 10}, {Hash: 10}, {Hash: 0}}
	oldTextures, oldPrepared := cache.rows, v.cache
	if allocations := testing.AllocsPerRun(100, func() { recycleNativeRows(&cache, v, rows) }); allocations != 0 {
		t.Fatalf("unchanged rows allocated %g times", allocations)
	}
	// Mutations through the original maps prove that neither map was replaced.
	oldTextures[0] = nativeRowTexture{hash: 99}
	oldPrepared[0] = preparedRow{hash: 99}
	if cache.rows[0].hash != 99 || v.cache[0].hash != 99 {
		t.Fatal("unchanged rows replaced cache maps")
	}
}

func BenchmarkRecycleNativeRows(b *testing.B) {
	for _, mode := range []string{"unchanged", "changed", "scroll"} {
		b.Run(mode, func(b *testing.B) {
			const count = 40
			cache := nativeTerminalTexture{rows: make(map[int]nativeRowTexture, count)}
			v := &TerminalView{cache: make(map[int]preparedRow, count)}
			rows := make([]govt.Row, count)
			for y := range rows {
				rows[y].Hash = uint64(y + 1)
				cache.rows[y] = nativeRowTexture{hash: rows[y].Hash}
				v.cache[y] = preparedRow{hash: rows[y].Hash}
			}
			if mode == "changed" {
				rows[count-1].Hash = 100
			}
			if mode == "scroll" {
				for y := range rows {
					rows[y].Hash++
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				recycleNativeRows(&cache, v, rows)
			}
		})
	}
}
