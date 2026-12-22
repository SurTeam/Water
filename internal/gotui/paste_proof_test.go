package gotui

import (
	"bytes"
	"testing"
)

// Pure-Go exhaustive proof directly executing nextInputChunk and
// pasteChunkLimit across all small newline patterns, bracketed/partial-bracketed
// markers, and canonical-limit boundaries (complementing paste_formal_test.go).
func TestPasteChunkAndLimitProof(t *testing.T) {
	// 1. Exhaustive nextInputChunk over all 2^n newline bitmasks (n in 0..8)
	// and all limits in -1..n+1.
	chunkCases := 0
	for n := 0; n <= 8; n++ {
		buf := make([]byte, n)
		for mask := 0; mask < (1 << n); mask++ {
			for i := 0; i < n; i++ {
				if mask&(1<<i) != 0 {
					buf[i] = '\n'
				} else {
					buf[i] = byte('a' + i)
				}
			}
			for limit := -1; limit <= n+1; limit++ {
				chunk, rest := nextInputChunk(buf, limit)
				chunkCases++
				joined := append(append([]byte(nil), chunk...), rest...)
				if !bytes.Equal(joined, buf) {
					t.Fatalf("n=%d limit=%d: chunk=%q rest=%q != %q", n, limit, chunk, rest, buf)
				}
				if limit <= 0 || n <= limit {
					if len(chunk) != n || rest != nil {
						t.Fatalf("n=%d limit=%d: expected full passthrough", n, limit)
					}
					continue
				}
				if len(chunk) == 0 || len(chunk) > limit || len(rest) >= n {
					t.Fatalf("n=%d limit=%d: bad progress/bound", n, limit)
				}
				lastNL := bytes.LastIndexByte(buf[:limit], '\n')
				if lastNL >= 0 {
					if len(chunk) != lastNL+1 || chunk[len(chunk)-1] != '\n' {
						t.Fatalf("n=%d limit=%d: missed last newline %d", n, limit, lastNL)
					}
				} else if len(chunk) != limit {
					t.Fatalf("n=%d limit=%d: no-newline len=%d want=%d", n, limit, len(chunk), limit)
				}
			}
		}
	}

	// 2. Exhaustive pasteChunkLimit over boundary lengths, truncated markers,
	// valid bracketed markers, and single-byte marker mutations.
	marker := []byte("\x1b[200~")
	lengths := []int{0, 1, 5, 6, 7, pasteCanonChunk - 1, pasteCanonChunk, pasteCanonChunk + 1, 2000}
	limitCases := 0
	for _, n := range lengths {
		plain := bytes.Repeat([]byte("x"), n)
		gotPlain := pasteChunkLimit(plain)
		limitCases++
		wantPlain := inputWriteChunk
		if n > pasteCanonChunk {
			wantPlain = pasteCanonChunk
		}
		if gotPlain != wantPlain {
			t.Fatalf("plain len=%d: got=%d want=%d", n, gotPlain, wantPlain)
		}
		if n < len(marker) {
			if got := pasteChunkLimit(marker[:n]); got != inputWriteChunk {
				t.Fatalf("short prefix len=%d: got=%d want=%d", n, got, inputWriteChunk)
			}
			limitCases++
			continue
		}
		bracketed := append(append([]byte(nil), marker...), bytes.Repeat([]byte("x"), n-len(marker))...)
		if got := pasteChunkLimit(bracketed); got != inputWriteChunk {
			t.Fatalf("bracketed len=%d: got=%d want=%d", n, got, inputWriteChunk)
		}
		limitCases++
		for pos := 0; pos < len(marker); pos++ {
			mut := append([]byte(nil), bracketed...)
			mut[pos] ^= 0x01
			got := pasteChunkLimit(mut)
			limitCases++
			if got != wantPlain {
				t.Fatalf("mutated marker pos=%d len=%d: got=%d want=%d", pos, n, got, wantPlain)
			}
		}
	}
	t.Logf("tui paste cases: chunk=%d limit=%d", chunkCases, limitCases)
}
