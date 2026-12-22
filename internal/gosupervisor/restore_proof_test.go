package gosupervisor

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func checkRestoreInvariants(t *testing.T, r *historyRestore, label string) {
	t.Helper()
	switch r.state {
	case 0, 'e', 'c', 's':
	default:
		t.Fatalf("%s: invalid state %q", label, r.state)
	}
	pending := r.pendingBytes()
	if len(pending) > 128 {
		t.Fatalf("%s: pending exceeded 128 bytes: %d", label, len(pending))
	}
	if r.state == 'c' {
		if !bytes.HasPrefix(pending, []byte("\x1b[")) {
			t.Fatalf("%s: CSI state lost ESC[ prefix: pending=%q overflow=%v", label, pending, r.overflow)
		}
	} else {
		if len(pending) != 0 || r.overflow {
			t.Fatalf("%s: stale CSI state=%q pending=%q overflow=%v", label, r.state, pending, r.overflow)
		}
	}
	out := r.bytes()
	if len(out) > 256 {
		t.Fatalf("%s: bytes() exceeded 256 bytes: %d", label, len(out))
	}
	// Every emitted segment in bytes() must begin with ESC (0x1b): raw
	// printable text must never leak into the restore prefix.
	if len(out) > 0 && out[0] != 0x1b {
		t.Fatalf("%s: restore bytes do not start with ESC: %q", label, out)
	}
}

func TestRestoreFSMProof(t *testing.T) {
	// 1. Exhaustive mode-slot exactness & RIS full reset across all 8 slots.
	slots := [][]int{
		{47, 1047, 1049},
		{9, 1000, 1002, 1003},
		{1006, 1016},
		{1004},
		{2004},
		{1},
		{6},
		{66},
	}
	for slotIdx, codes := range slots {
		var r historyRestore
		for _, code := range codes {
			r.observe([]byte(fmt.Sprintf("\x1b[?%dh", code)))
			checkRestoreInvariants(t, &r, fmt.Sprintf("slot%d-set-%d", slotIdx, code))
			var want [8]int
			want[slotIdx] = code
			if r.modes != want {
				t.Fatalf("slot %d set %d: modes=%v want %v", slotIdx, code, r.modes, want)
			}
			wantBytes := fmt.Sprintf("\x1b[?%dh", code)
			if got := string(r.bytes()); got != wantBytes {
				t.Fatalf("slot %d set %d: bytes=%q want %q", slotIdx, code, got, wantBytes)
			}
		}
		// Resetting any code in the slot clears that slot without affecting others.
		for _, code := range codes {
			r.observe([]byte(fmt.Sprintf("\x1b[?%dh", codes[0])))
			r.observe([]byte(fmt.Sprintf("\x1b[?%dl", code)))
			checkRestoreInvariants(t, &r, fmt.Sprintf("slot%d-clear-%d", slotIdx, code))
			if r.modes != ([8]int{}) || len(r.bytes()) != 0 {
				t.Fatalf("slot %d clear %d: modes=%v bytes=%q", slotIdx, code, r.modes, r.bytes())
			}
		}
	}

	// DECKPAM (ESC =) / DECKPNM (ESC >) control slot 7 (mode 66).
	{
		var r historyRestore
		r.observe([]byte("\x1b="))
		checkRestoreInvariants(t, &r, "deckpam")
		if r.modes[7] != 66 || string(r.bytes()) != "\x1b[?66h" {
			t.Fatalf("ESC = failed: modes=%v bytes=%q", r.modes, r.bytes())
		}
		r.observe([]byte("\x1b>"))
		checkRestoreInvariants(t, &r, "deckpnm")
		if r.modes[7] != 0 || len(r.bytes()) != 0 {
			t.Fatalf("ESC > failed: modes=%v bytes=%q", r.modes, r.bytes())
		}
		// Multi-param DECSET/DECRST selective clear and DCS payload ignoring BEL/CSI.
		r.observe([]byte("\x1b[?1049;1003;1016;2004h\x1b[?1000l\x1b[?1016l\x1b[?1049l"))
		if got := string(r.bytes()); got != "\x1b[?2004h" {
			t.Fatalf("selective multi-param clear=%q want \\x1b[?2004h", got)
		}
		r.observe([]byte("\x1bc\x1bPqpayload\a[?1003h\x1b\\"))
		if len(r.bytes()) != 0 {
			t.Fatalf("DCS payload with BEL leaked mode: %q", r.bytes())
		}
	}

	// RIS (ESC c) resets every mode slot and active parser state from any reachable state.
	for _, prefix := range []string{
		"",
		"\x1b",
		"\x1b[?100",
		"\x1b[" + strings.Repeat("1", 150),
		"\x1b]0;title",
		"\x1bPdcs",
		"\x1bXsos",
		"\x1b^pm",
		"\x1b_apc",
	} {
		var r historyRestore
		r.observe([]byte("\x1b[?1049;1003;1006;1004;2004;1;6;66h" + prefix + "\x1bc"))
		checkRestoreInvariants(t, &r, "ris")
		if r != (historyRestore{}) || len(r.bytes()) != 0 {
			t.Fatalf("RIS after %q did not fully reset: %+v bytes=%q", prefix, r, r.bytes())
		}
	}

	// 2. Overlong CSI (>128 bytes): must never leak non-escape text in bytes()
	// and must ignore truncated/overflowed mode commands on final byte.
	for _, n := range []int{125, 126, 127, 128, 129, 200, 1000} {
		var r historyRestore
		overlong := "\x1b[?" + strings.Repeat("0", n)
		r.observe([]byte(overlong))
		checkRestoreInvariants(t, &r, fmt.Sprintf("overlong-mid-%d", n))
		if r.state != 'c' {
			t.Fatalf("overlong %d exited CSI prematurely: state=%q", n, r.state)
		}
		// Appending a final byte after overflow must return to ground state without
		// falsely enabling modes from a truncated parameter tail.
		r.observe([]byte("1049h"))
		checkRestoreInvariants(t, &r, fmt.Sprintf("overlong-end-%d", n))
		if r.state != 0 {
			t.Fatalf("overlong %d did not terminate on final byte: state=%q", n, r.state)
		}
		if n >= 126 && r.modes[0] != 0 {
			t.Fatalf("overlong %d enabled mode after overflow: %+v", n, r)
		}
	}

	// 3. Chunk-boundary invariance: observe(a+b) == observe(a); observe(b) across
	// every single split point and byte-by-byte vs whole-slice, checking
	// structural invariants after every byte.
	streams := []string{
		"\x1b[?1049;1003;1006;2004h\x1b[?1000l\x1b[?1;6;66h",
		"\x1b=\x1b[?10\a03;1006h\x1b>",
		"\x1b[?1003\x18\x1b[?2004h\x1b[?1049\x1a\x1b[?1h",
		"\x1b[?1003\x1b[?1006h",
		"\x1b]0;title\a\x1b[?1004h",
		"\x1b]0;title\x1b\\\x1b[?1004h",
		"\x1bPpayload\a\x1b[?1003h\x1b\\\x1b[?2004h",
		"\x1bXsos\x1b\\text\x1b^pm\x1b\\text\x1b_apc\x1b\\",
		"\x1b[?1049h\x1b\x1bc\x1b[?1006h",
		"\x1b[" + strings.Repeat("1", 135) + "m\x1b[?2004h",
		"\x1b[" + strings.Repeat("9", 140),
		"\x1b\x00\x07\x7f[?1003h",
	}
	for idx, stream := range streams {
		data := []byte(stream)
		var whole historyRestore
		whole.observe(data)
		checkRestoreInvariants(t, &whole, fmt.Sprintf("whole-%d", idx))

		// Byte-by-byte stepping checks invariants at every intermediate state.
		var byByte historyRestore
		for i := range data {
			byByte.observe(data[i : i+1])
			checkRestoreInvariants(t, &byByte, fmt.Sprintf("stream-%d-byte-%d", idx, i))
		}
		if byByte != whole || !bytes.Equal(byByte.bytes(), whole.bytes()) {
			t.Fatalf("stream %d byte-by-byte mismatch: got %+v want %+v", idx, byByte, whole)
		}

		// Every 2-way split point must match whole-slice observation.
		for split := 0; split <= len(data); split++ {
			var chunked historyRestore
			chunked.observe(data[:split])
			checkRestoreInvariants(t, &chunked, fmt.Sprintf("stream-%d-split-%d-a", idx, split))
			chunked.observe(data[split:])
			checkRestoreInvariants(t, &chunked, fmt.Sprintf("stream-%d-split-%d-b", idx, split))
			if chunked != whole || !bytes.Equal(chunked.bytes(), whole.bytes()) {
				t.Fatalf("stream %d split %d mismatch: got %+v want %+v", idx, split, chunked, whole)
			}
		}
	}
}
