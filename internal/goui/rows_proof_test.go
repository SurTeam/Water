package goui

import (
	"testing"

	"github.com/SurTeam/Water/internal/govt"
)

// Hashes are used only for equality. Restricted growth strings enumerate
// every partition of the old and new positions once up to hash renaming.
// Include zero hashes, deferred rows, painted/unpainted states, nil/sparse
// prepared caches, and both viewport shrinking and growth.
func TestRowReuseProof(t *testing.T) {
	checked := 0
	for n := 1; n <= 4; n++ {
		for m := 1; m <= 4; m++ {
			hashes := make([]uint64, n+m)
			var visit func(int, uint64)
			visit = func(pos int, next uint64) {
				if pos < len(hashes) {
					for h := uint64(0); h <= next; h++ {
						hashes[pos] = h
						visit(pos+1, max(next, h+1))
					}
					return
				}
				for dirty := 0; dirty < 1<<n; dirty++ {
					// Check populated cache with all slots painted.
					checkRowReuse(t, hashes[:n], hashes[n:], dirty, (1<<n)-1, false)
					checked++
				}
			}
			visit(0, 0)
		}
	}
	// Exhaustively check all painted/unpainted combinations and nil prepared
	// cache on up to 3x3 transitions (covers deferred unpainted slots and
	// viewport growth without blowing up runtime).
	paintedChecked := 0
	for n := 1; n <= 3; n++ {
		for m := 1; m <= 3; m++ {
			hashes := make([]uint64, n+m)
			var visit func(int, uint64)
			visit = func(pos int, next uint64) {
				if pos < len(hashes) {
					for h := uint64(0); h <= next; h++ {
						hashes[pos] = h
						visit(pos+1, max(next, h+1))
					}
					return
				}
				for dirty := 0; dirty < 1<<n; dirty++ {
					for painted := 0; painted < 1<<n; painted++ {
						checkRowReuse(t, hashes[:n], hashes[n:], dirty, painted, painted == 0)
						paintedChecked++
					}
				}
			}
			visit(0, 0)
		}
	}
	// A sparse old cache must not fabricate a zero hash for the
	// missing index, even on the allocation-free fast path.
	for missing := 0; missing < 4; missing++ {
		cache := nativeTerminalTexture{rows: map[int]nativeRowTexture{}}
		v := &TerminalView{cache: map[int]preparedRow{}}
		for i := 0; i <= missing+1; i++ {
			if i != missing {
				cache.rows[i] = nativeRowTexture{painted: true}
				v.cache[i] = preparedRow{}
			}
		}
		recycleNativeRows(&cache, v, make([]govt.Row, missing+1))
		if p, ok := v.cache[missing]; !ok || p.hash != 0 || !cache.rows[missing].painted || cache.rows[missing].dirty {
			t.Fatalf("zero hash at missing index %d", missing)
		}
	}
	// Nil prepared cache with deferred dirty slot (exact scenario of
	// TestNativeRowsKeepDeferredSlotsWithoutMatchingStaleContent).
	cache := nativeTerminalTexture{rows: map[int]nativeRowTexture{
		0: {hash: 10},
		1: {hash: 0, dirty: true},
		2: {hash: 20},
	}}
	view := &TerminalView{}
	rows := []govt.Row{{Hash: 20}, {Hash: 10}, {Hash: 0}}
	recycleNativeRows(&cache, view, rows)
	if len(cache.rows) != len(rows) || cache.rows[0].dirty || cache.rows[1].dirty || !cache.rows[2].dirty {
		t.Fatalf("unexpected slots after scrolling with deferred rasterization: %+v", cache.rows)
	}
	t.Logf("row transitions=%d painted=%d", checked, paintedChecked)
}

func checkRowReuse(t *testing.T, old, newHashes []uint64, dirty, painted int, nilPrepared bool) {
	fail := func(y int, why string) {
		t.Fatalf("old=%v new=%v dirty=%b painted=%b nilPrepared=%t row=%d: %s", old, newHashes, dirty, painted, nilPrepared, y, why)
	}
	cache := nativeTerminalTexture{rows: map[int]nativeRowTexture{}}
	v := &TerminalView{}
	if !nilPrepared {
		v.cache = map[int]preparedRow{}
	}
	rows := make([]govt.Row, len(newHashes))
	for i, h := range old {
		cache.rows[i] = nativeRowTexture{hash: h, dirty: dirty&(1<<i) != 0, painted: painted&(1<<i) != 0}
		if !nilPrepared {
			// Keep an identity tag even for duplicated hashes.
			v.cache[i] = preparedRow{hash: h, text: []textRun{{startColumn: i}}}
		}
	}
	for i, h := range newHashes {
		rows[i].Hash = h
	}
	matched, unused := matchNativeRows(rows, cache.rows)
	seen := 0
	for y, src := range matched {
		if y < len(old) && old[y] == newHashes[y] && dirty&(1<<y) == 0 && src != y {
			fail(y, "unchanged row displaced")
		}
		if src == -1 {
			continue
		}
		if src < 0 || src >= len(old) || dirty&(1<<src) != 0 || old[src] != newHashes[y] || seen&(1<<src) != 0 {
			fail(y, "invalid matching")
		}
		seen |= 1 << src
	}
	for _, src := range unused {
		if src < 0 || src >= len(old) || seen&(1<<src) != 0 {
			fail(src, "invalid spare slot")
		}
		seen |= 1 << src
	}
	if seen != (1<<len(old))-1 {
		fail(-1, "old slot lost")
	}
	recycleNativeRows(&cache, v, rows)
	wantSlots := min(len(old), len(rows))
	if len(cache.rows) != wantSlots {
		fail(-1, "wrong recycled texture slot count")
	}
	if nilPrepared {
		if len(v.cache) != 0 {
			fail(-1, "fabricated prepared rows from nil cache")
		}
	} else if len(v.cache) != wantSlots {
		fail(-1, "wrong recycled prepared slot count")
	}
	used := 0
	for y, h := range newHashes {
		row, ok := cache.rows[y]
		if !ok {
			// Viewport growth: row y receives a fresh texture during draw.
			if len(rows) <= len(old) {
				fail(y, "missing slot without viewport growth")
			}
			if _, hasPrepared := v.cache[y]; hasPrepared {
				fail(y, "orphan prepared row without texture slot")
			}
			continue
		}
		if !nilPrepared {
			p, ok := v.cache[y]
			if !ok || len(p.text) != 1 {
				fail(y, "lost prepared slot")
			}
			src := p.text[0].startColumn
			if used&(1<<src) != 0 {
				fail(y, "duplicate texture assignment")
			}
			used |= 1 << src
			srcPainted := painted&(1<<src) != 0
			if row.dirty && !row.painted && y < len(old) && old[y] != h && painted&(1<<y) != 0 {
				neededElsewhere := false
				for j, want := range newHashes {
					if want == old[y] && (j >= len(old) || old[j] != want || dirty&(1<<j) != 0) {
						neededElsewhere = true
					}
				}
				if !neededElsewhere {
					fail(y, "blank deferred row despite an available in-place texture")
				}
			}
			if row.dirty {
				wantPainted := src == y && srcPainted
				if row.painted != wantPainted || p.hash != ^h {
					fail(y, "wrong deferred fallback")
				}
			} else if row.painted != srcPainted || dirty&(1<<src) != 0 || old[src] != h || row.hash != h || p.hash != h {
				fail(y, "stale content reused")
			}
		} else if !row.dirty && row.hash != h {
			fail(y, "stale content reused with nil prepared cache")
		}
	}
	// No clean matching texture may be wasted while a row of its hash
	// still needs rasterization.
	for y, h := range newHashes {
		row, ok := cache.rows[y]
		if ok && !row.dirty {
			continue
		}
		demand, supply, ready := 0, 0, 0
		for i, x := range old {
			if x == h && dirty&(1<<i) == 0 {
				supply++
			}
		}
		for i, x := range newHashes {
			if x == h {
				demand++
				if r, present := cache.rows[i]; present && !r.dirty {
					ready++
				}
			}
		}
		if ready != min(supply, demand) {
			fail(y, "matching texture wasted")
		}
	}
}
