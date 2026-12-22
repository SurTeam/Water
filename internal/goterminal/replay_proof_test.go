package goterminal

import (
	"bytes"
	"strings"
	"testing"

	"github.com/SurTeam/Water/internal/goprotocol"
)

func assertReplayMonotonicAndOrdered(t *testing.T, replay []goprotocol.TerminalEvent, context string) {
	t.Helper()
	var prev uint64
	for i, ev := range replay {
		if i > 0 && ev.Seq < prev {
			t.Fatalf("%s: non-monotonic replay seq at index %d: %d < %d (%+v)", context, i, ev.Seq, prev, replay)
		}
		prev = ev.Seq
	}
}

// Proves that primary redraw compaction never crosses ResizeEvent or ExitEvent
// barriers and always preserves monotonically non-decreasing Seq ordering.
func TestReplayCompactionPreservesBarriersAndMonotonicSeqProof(t *testing.T) {
	sizes := []goprotocol.TerminalSize{
		{Columns: 40, Lines: 10},
		{Columns: 80, Lines: 24},
		{Columns: 20, Lines: 5},
	}
	redraw := strings.Repeat("\x1b[H\x1b[2J", 8000) // ~56 KiB > 32 KiB min screenReplayLimit
	shortLine := "line\n"
	plainLong := strings.Repeat("p", 40_000) + "\n"

	// Enumerate structured barrier patterns: Output/Resize/Output/Resize/Output/Exit.
	patterns := [][]string{
		{"short", "resize", "redraw", "resize", "short"},
		{"redraw", "resize", "redraw", "resize", "redraw"},
		{"short", "redraw", "resize", "plain", "resize", "redraw", "short"},
		{"redraw", "resize", "short", "exit"},
		{"short", "resize", "redraw", "resize_small", "short"},
		{"redraw", "alt_enter", "resize", "alt_leave", "redraw"},
	}
	for pi, pat := range patterns {
		inc := &Terminal{size: sizes[0], scrollbackLines: 40}
		full := &Terminal{size: sizes[0], scrollbackLines: 40}
		var expectedBarrierSeqs []uint64
		for step, op := range pat {
			switch op {
			case "short":
				publishReplay(inc, shortLine)
				full.primaryRedrawCheck = true
				publishReplay(full, shortLine)
			case "plain":
				publishReplay(inc, plainLong)
				full.primaryRedrawCheck = true
				publishReplay(full, plainLong)
			case "redraw":
				publishReplay(inc, redraw)
				full.primaryRedrawCheck = true
				publishReplay(full, redraw)
			case "alt_enter":
				publishReplay(inc, "\x1b[?1049hALT")
				full.primaryRedrawCheck = true
				publishReplay(full, "\x1b[?1049hALT")
			case "alt_leave":
				publishReplay(inc, "\x1b[?1049l")
				full.primaryRedrawCheck = true
				publishReplay(full, "\x1b[?1049l")
			case "resize", "resize_small":
				sz := sizes[(step+1)%len(sizes)]
				if op == "resize_small" {
					sz = sizes[2]
				}
				inc.size, full.size = sz, sz
				inc.publish(goprotocol.TerminalEvent{Kind: goprotocol.ResizeEvent, Size: sz})
				full.primaryRedrawCheck = true
				full.publish(goprotocol.TerminalEvent{Kind: goprotocol.ResizeEvent, Size: sz})
				expectedBarrierSeqs = append(expectedBarrierSeqs, inc.seq.Load())
			case "exit":
				code := int32(0)
				inc.publish(goprotocol.TerminalEvent{Kind: goprotocol.ExitEvent, Code: &code})
				full.primaryRedrawCheck = true
				full.publish(goprotocol.TerminalEvent{Kind: goprotocol.ExitEvent, Code: &code})
				expectedBarrierSeqs = append(expectedBarrierSeqs, inc.seq.Load())
			}
			incReplay := inc.Replay()
			fullReplay := full.Replay()
			assertReplayMonotonicAndOrdered(t, incReplay, "incremental")
			assertReplayMonotonicAndOrdered(t, fullReplay, "full-scan")
			if len(incReplay) != len(fullReplay) {
				t.Fatalf("pattern %d step %d (%s): incremental len=%d != full len=%d", pi, step, op, len(incReplay), len(fullReplay))
			}
			for i := range incReplay {
				if incReplay[i].Kind != fullReplay[i].Kind || incReplay[i].Seq != fullReplay[i].Seq ||
					incReplay[i].Size != fullReplay[i].Size || !bytes.Equal(incReplay[i].Data, fullReplay[i].Data) {
					t.Fatalf("pattern %d step %d (%s): incremental != full at %d", pi, step, op, i)
				}
			}
		}
		// Every non-output barrier must still appear in chronological order.
		var gotBarriers []uint64
		for _, ev := range inc.Replay() {
			if ev.Kind != goprotocol.OutputEvent {
				gotBarriers = append(gotBarriers, ev.Seq)
			}
		}
		if len(gotBarriers) != len(expectedBarrierSeqs) {
			t.Fatalf("pattern %d: barriers=%v want=%v", pi, gotBarriers, expectedBarrierSeqs)
		}
		for i := range gotBarriers {
			if gotBarriers[i] != expectedBarrierSeqs[i] {
				t.Fatalf("pattern %d: barrier[%d]=%d want=%d", pi, i, gotBarriers[i], expectedBarrierSeqs[i])
			}
		}
	}
}

// Exhaustively checks capEscapeBytes over all short token streams (length <= 4)
// and all byte limits: bounded output, complete spans (no broken escapes), and
// mouse-mode preservation across evicted prefixes.
func TestCapEscapeBytesAndMouseModeProof(t *testing.T) {
	tokens := []string{
		"a",
		"bb",
		"\x1b[H",
		"\x1b[?1000h",
		"\x1b[?1003h",
		"\x1b[?1000l",
		"\x1b[?1006h",
		"\x1b[?1016h",
		"\x1b[?1006l",
		"\x1bc",
		"\x1b]0;x\a",
		"\x1b[", // incomplete CSI
	}
	checked := 0
	var visit func(depth int, buf []byte)
	visit = func(depth int, buf []byte) {
		if depth > 0 {
			for limit := 0; limit <= len(buf)+2; limit++ {
				got := capEscapeBytes(buf, limit)
				checked++
				if limit < 1 {
					if got != nil {
						t.Fatalf("limit=%d buf=%q: got %q want nil", limit, buf, got)
					}
					continue
				}
				if len(got) > limit {
					t.Fatalf("limit=%d buf=%q: len(got)=%d > limit (%q)", limit, buf, len(got), got)
				}
				// Output must consist solely of complete spans (never a broken escape).
				pos := 0
				for pos < len(got) {
					next, complete := replaySpanEnd(got, pos)
					if !complete || next <= pos {
						t.Fatalf("limit=%d buf=%q: incomplete/stuck span at %d in %q", limit, buf, pos, got)
					}
					pos = next
				}
				// Verify final mouse modes of got match complete prefix of buf
				// whenever got is non-empty and buf had no oversized mouse prefix.
				var wantModes, gotModes replayMouseModes
				for p := 0; p < len(buf); {
					next, complete := replaySpanEnd(buf, p)
					if !complete {
						break
					}
					wantModes.observe(buf[p:next])
					p = next
				}
				for p := 0; p < len(got); {
					next, _ := replaySpanEnd(got, p)
					gotModes.observe(got[p:next])
					p = next
				}
				if len(got) > 0 && wantModes.size() <= limit {
					if gotModes != wantModes {
						t.Fatalf("limit=%d buf=%q: mouse modes got=%+v want=%+v (out=%q)", limit, buf, gotModes, wantModes, got)
					}
				}
			}
		}
		if depth == 3 {
			return
		}
		for _, tok := range tokens {
			visit(depth+1, append(buf, tok...))
		}
	}
	visit(0, nil)
	t.Logf("cap/mouse cases=%d", checked)
}

// Exhaustively proves alt-screen enter/leave chunk-boundary invariance across
// all 2-way and 3-way splits of streams containing primary, alt enter, alt
// body, alt leave, and trailing primary text.
func TestAltScreenChunkBoundaryInvarianceProof(t *testing.T) {
	size := goprotocol.TerminalSize{Columns: 80, Lines: 24}
	streams := []string{
		"hi\n\x1b[?1049hALT\x1b[?1049lbye\n",
		"p\n\x1b[?47hA\x1b[?1047hB\x1b[?47lq\n",
		"p\n\x1b[?1049hONLY_ALT",
		"a\x1b[31mred\x1b[0m\n\x1b[?1;1049hX\x1b[?1049l\n",
	}
	checked := 0
	for _, stream := range streams {
		ref := &Terminal{size: size, scrollbackLines: 20}
		publishReplay(ref, stream)
		wantText := replayText(ref)
		wantAlt := ref.altScreen
		wantAltReplay := string(ref.altReplay)
		wantNewlines := ref.outputNewlines

		for i := 0; i <= len(stream); i++ {
			for j := i; j <= len(stream); j++ {
				term := &Terminal{size: size, scrollbackLines: 20}
				if i > 0 {
					publishReplay(term, stream[:i])
				}
				if j > i {
					publishReplay(term, stream[i:j])
				}
				if j < len(stream) {
					publishReplay(term, stream[j:])
				}
				checked++
				if replayText(term) != wantText || term.altScreen != wantAlt ||
					string(term.altReplay) != wantAltReplay || term.outputNewlines != wantNewlines {
					t.Fatalf("stream=%q split=(%d,%d): got text=%q alt=%t altReplay=%q nl=%d, want text=%q alt=%t altReplay=%q nl=%d",
						stream, i, j, replayText(term), term.altScreen, string(term.altReplay), term.outputNewlines,
						wantText, wantAlt, wantAltReplay, wantNewlines)
				}
				assertReplayMonotonicAndOrdered(t, term.Replay(), "alt-split")
			}
		}
	}
	t.Logf("alt-screen split cases=%d", checked)
}
