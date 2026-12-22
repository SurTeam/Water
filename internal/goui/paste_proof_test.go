package goui

import (
	"bytes"
	"testing"
)

// Pure-Go exhaustive proof directly executing nextPasteChunk and
// isBracketedPastePayload across all small newline/non-newline patterns,
// boundary limits, and multi-chunk canonical-limit partitioning (complementing
// the Z3 symbolic proof in paste_formal_test.go).
func TestPasteChunkingAndBracketedProof(t *testing.T) {
	// 1. Exhaustive nextPasteChunk over all 2^n newline bitmasks for n in 0..8
	// and all max values in -1..n+1.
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
				chunk, rest := nextPasteChunk(buf, limit)
				chunkCases++

				// Lossless partition.
				joined := append(append([]byte(nil), chunk...), rest...)
				if !bytes.Equal(joined, buf) {
					t.Fatalf("n=%d mask=%b limit=%d: chunk=%q rest=%q != %q", n, mask, limit, chunk, rest, buf)
				}
				if limit <= 0 || n <= limit {
					if len(chunk) != n || rest != nil {
						t.Fatalf("n=%d limit=%d: expected full passthrough, got len=%d rest=%v", n, limit, len(chunk), rest)
					}
					continue
				}
				// Strict progress and bound.
				if len(chunk) == 0 || len(chunk) > limit || len(rest) >= n {
					t.Fatalf("n=%d limit=%d: bad progress/bound chunk=%d rest=%d", n, limit, len(chunk), len(rest))
				}
				lastNL := bytes.LastIndexByte(buf[:limit], '\n')
				if lastNL >= 0 {
					if len(chunk) != lastNL+1 || chunk[len(chunk)-1] != '\n' {
						t.Fatalf("n=%d mask=%b limit=%d: missed last newline at %d, got len=%d", n, mask, limit, lastNL, len(chunk))
					}
				} else if len(chunk) != limit {
					t.Fatalf("n=%d mask=%b limit=%d: no-newline chunk len=%d want=%d", n, mask, limit, len(chunk), limit)
				}
			}
		}
	}

	// 2. Full-loop canonical-limit partitioning across realistic large payloads
	// (with newlines, without newlines, and exact boundary multiples).
	for _, payload := range [][]byte{
		bytes.Repeat([]byte("line-content-\n"), 200),
		bytes.Repeat([]byte("x"), pasteCanonChunk*3+17),
		bytes.Repeat([]byte("a"), pasteCanonChunk-1),
		bytes.Repeat([]byte("a"), pasteCanonChunk),
		bytes.Repeat([]byte("a"), pasteCanonChunk+1),
	} {
		var reconstructed []byte
		chunks := 0
		for rest := payload; len(rest) > 0; {
			chunk, next := nextPasteChunk(rest, pasteCanonChunk)
			if len(chunk) == 0 || len(chunk) > pasteCanonChunk || len(next) >= len(rest) {
				t.Fatalf("bad canon chunk len=%d rest=%d", len(chunk), len(rest))
			}
			reconstructed = append(reconstructed, chunk...)
			chunks++
			rest = next
		}
		if !bytes.Equal(reconstructed, payload) {
			t.Fatal("chunked loop lost or altered bytes")
		}
		if len(payload) > pasteCanonChunk && chunks < 2 {
			t.Fatalf("oversized payload len=%d produced only %d chunk", len(payload), chunks)
		}
	}

	// 3. Exhaustive prefix & single-byte mutation proof for isBracketedPastePayload.
	marker := []byte(bracketedPasteStart)
	if len(marker) != 6 || string(marker) != "\x1b[200~" {
		t.Fatalf("unexpected bracketed marker: %q", marker)
	}
	for cut := 0; cut < len(marker); cut++ {
		if isBracketedPastePayload(marker[:cut]) {
			t.Fatalf("truncated prefix %q marked bracketed", marker[:cut])
		}
	}
	for _, suffix := range []string{"", "hello", "hello\x1b[201~", "\x1b[201~"} {
		full := append(append([]byte(nil), marker...), suffix...)
		if !isBracketedPastePayload(full) {
			t.Fatalf("valid bracketed payload %q rejected", full)
		}
		for pos := 0; pos < len(marker); pos++ {
			mutated := append([]byte(nil), full...)
			mutated[pos] ^= 0x01
			if isBracketedPastePayload(mutated) {
				t.Fatalf("mutated marker at %d (%q) accepted", pos, mutated)
			}
		}
	}
	if isBracketedPastePayload(nil) || isBracketedPastePayload([]byte("hello")) || isBracketedPastePayload([]byte(" \x1b[200~")) {
		t.Fatal("non-bracketed payload accepted")
	}
	t.Logf("paste chunk cases=%d", chunkCases)
}
