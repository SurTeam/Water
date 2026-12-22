package xterm

import (
	"fmt"
	"strings"
	"testing"
)

func TestBufferLineCompactSemantics(t *testing.T) {
	t.Run("blank line compacts to nil backing slice", func(t *testing.T) {
		bl := NewBufferLine(200, nil, false)
		bl.Compact()
		if bl.Len != 200 {
			t.Fatalf("Len = %d, want 200", bl.Len)
		}
		if len(bl.data) != 0 || cap(bl.data) != 0 {
			t.Fatalf("blank line retained data: len=%d cap=%d", len(bl.data), cap(bl.data))
		}
		for col := range 200 {
			if got := bl.GetWidth(col); got != NullCellWidth {
				t.Fatalf("col %d width = %d, want %d", col, got, NullCellWidth)
			}
			if got := bl.HasWidth(col); got != defaultNullContent {
				t.Fatalf("col %d HasWidth = %x, want %x", col, got, defaultNullContent)
			}
			if bl.GetFg(col) != 0 || bl.GetBg(col) != 0 || bl.HasContent(col) != 0 || bl.GetCodePoint(col) != 0 || bl.IsCombined(col) != 0 || bl.GetString(col) != "" || bl.IsProtected(col) != 0 {
				t.Fatalf("col %d non-empty on compacted blank line", col)
			}
			var cell CellData
			bl.LoadCell(col, &cell)
			if cell.Content != defaultNullContent || cell.Fg != 0 || cell.Bg != 0 || cell.CombinedData != "" || cell.Extended != nil {
				t.Fatalf("col %d LoadCell = %+v", col, cell)
			}
		}
		if got := bl.TranslateToString(true, 0, -1); got != "" {
			t.Fatalf("TranslateToString(true) = %q, want empty", got)
		}
		if got := bl.TranslateToString(false, 0, 5); got != "     " {
			t.Fatalf("TranslateToString(false, 0, 5) = %q, want 5 spaces", got)
		}
	})

	t.Run("short line preserves content, bg color, wide chars, and rematerializes on write", func(t *testing.T) {
		bl := NewBufferLine(200, nil, false)
		attrs := &AttributeData{}
		bl.setASCIIBytes(0, []byte("hello"), attrs)
		// Place a cell with non-default background at column 10.
		bgAttrs := &AttributeData{Bg: AttrCMP16 | 2}
		bl.SetCellFromCodepoint(10, 0, 1, bgAttrs)

		bl.Compact()
		if len(bl.data) != 11*cellSize {
			t.Fatalf("compacted len = %d, want %d", len(bl.data), 11*cellSize)
		}
		if got := bl.TranslateToString(true, 0, -1); got != "hello" {
			t.Fatalf("TranslateToString = %q, want hello", got)
		}
		if got := bl.GetBg(10); got != bgAttrs.Bg {
			t.Fatalf("col 10 bg = %x, want %x", got, bgAttrs.Bg)
		}
		if got := bl.GetNoBgTrimmedLength(); got != 11 {
			t.Fatalf("GetNoBgTrimmedLength = %d, want 11", got)
		}

		// Writing past the compacted tail must rematerialize up to the written column.
		bl.SetCellFromCodepoint(150, 'Z', 1, attrs)
		if len(bl.data) != 151*cellSize || cap(bl.data) < 200*cellSize {
			t.Fatalf("rematerialized len=%d cap=%d, want len=%d cap>=%d", len(bl.data), cap(bl.data), 151*cellSize, 200*cellSize)
		}
		if got := bl.GetString(150); got != "Z" {
			t.Fatalf("col 150 = %q, want Z", got)
		}
		if got := bl.GetString(100); got != "" || bl.GetWidth(100) != NullCellWidth {
			t.Fatalf("col 100 corrupted after rematerialize: %q width=%d", bl.GetString(100), bl.GetWidth(100))
		}
	})

	t.Run("CopyCellsFrom and Resize preserve compacted lines", func(t *testing.T) {
		src := NewBufferLine(120, nil, false)
		src.setASCIIBytes(0, []byte("abc"), &AttributeData{})
		src.Compact()

		dst := NewBufferLine(120, nil, false)
		dst.CopyCellsFrom(src, 0, 0, 20, false)
		if got := dst.TranslateToString(true, 0, -1); got != "abc" {
			t.Fatalf("dst = %q, want abc", got)
		}

		// Growing a compacted line with default null fill must stay compact.
		src.Resize(200, CellDataFromCharData(NewCharData(0, NullCellChar, NullCellWidth, NullCellCode)))
		if src.Len != 200 {
			t.Fatalf("resized Len = %d, want 200", src.Len)
		}
		if len(src.data) > 10*cellSize {
			t.Fatalf("growing compacted line unnecessarily materialized: len=%d", len(src.data))
		}
		if got := src.TranslateToString(true, 0, -1); got != "abc" {
			t.Fatalf("after grow = %q, want abc", got)
		}
	})
}

func TestScrollbackCompactionAndReflow(t *testing.T) {
	const (
		cols       = 200
		rows       = 24
		scrollback = 2000
	)
	term := New(WithCols(cols), WithRows(rows), WithScrollback(scrollback))

	// Push 2500 lines (triggering both push and ring-buffer recycle), alternating
	// short lines, blank lines, and CJK lines.
	var sb strings.Builder
	for i := range 2500 {
		switch i % 3 {
		case 0:
			fmt.Fprintf(&sb, "line-%04d short output\r\n", i)
		case 1:
			sb.WriteString("\r\n")
		case 2:
			fmt.Fprintf(&sb, "中文-%04d 测试宽字符\r\n", i)
		}
	}
	term.Write([]byte(sb.String()))

	buf := term.Buffer()
	if buf.YBase != scrollback {
		t.Fatalf("YBase = %d, want %d", buf.YBase, scrollback)
	}

	var totalBackingBytes int
	for i := range buf.YBase {
		totalBackingBytes += cap(buf.Lines.Get(i).data) * 4
	}
	uncompactedBytes := scrollback * cols * cellSize * 4
	t.Logf("scrollback backing bytes: %d vs uncompacted %d (%.1f%% saved)", totalBackingBytes, uncompactedBytes, 100*float64(uncompactedBytes-totalBackingBytes)/float64(uncompactedBytes))
	// Expect at least 75% reduction on typical terminal lines at 200 columns.
	if totalBackingBytes*4 > uncompactedBytes {
		t.Fatalf("scrollback backing bytes = %d, expected < 25%% of uncompacted %d", totalBackingBytes, uncompactedBytes)
	}

	// Verify content integrity of retained scrollback and active viewport before and after resize/reflow.
	// 2500 lines written + trailing blank cursor line in a 2000+24=2024 line buffer leaves line-0477 at index 0.
	firstLine := buf.Lines.Get(0).TranslateToString(true, 0, -1)
	if firstLine != "line-0477 short output" {
		t.Fatalf("unexpected oldest retained line: %q, want %q", firstLine, "line-0477 short output")
	}

	term.Resize(80, 24)
	term.Resize(200, 24)

	// Verify recent lines are still intact after reflow round-trip.
	foundRecent := false
	for i := max(0, buf.Lines.Length()-40); i < buf.Lines.Length(); i++ {
		if strings.Contains(buf.Lines.Get(i).TranslateToString(true, 0, -1), "line-2499") {
			foundRecent = true
			break
		}
	}
	if !foundRecent {
		t.Fatal("recent line missing after compaction + reflow round-trip")
	}
}

func TestBufferLinePoolResetAndLazyPrefix(t *testing.T) {
	var pool [][]uint32
	put := func(s []uint32) { pool = append(pool, s[:cap(s)]) }
	take := func(need int) []uint32 {
		if n := len(pool); n > 0 {
			s := pool[n-1]
			pool = pool[:n-1]
			if cap(s) >= need {
				return s[:need]
			}
		}
		return make([]uint32, need)
	}

	// Short line compacted with pool releases the full-width backing slice
	// without aliasing the retained compact prefix.
	bl := NewBufferLine(80, nil, false)
	bl.setASCIIBytes(0, []byte("hello"), &AttributeData{})
	bl.CompactWithPool(put)
	if len(pool) != 1 || cap(pool[0]) < 80*cellSize {
		t.Fatalf("expected released full-width backing slice in pool, got len=%d", len(pool))
	}
	reused := &BufferLine{}
	reused.ResetBlank(80, nil, false, take)
	if len(reused.data) != 0 || cap(reused.data) < 80*cellSize {
		t.Fatalf("default ResetBlank should stay lazy with pooled cap, got len=%d cap=%d", len(reused.data), cap(reused.data))
	}
	reused.setASCIIBytes(0, []byte("WORLD"), &AttributeData{})
	if got := bl.TranslateToString(true, 0, -1); got != "hello" {
		t.Fatalf("compacted source aliased pooled slice: got %q, want hello", got)
	}
	if got := reused.TranslateToString(true, 0, -1); got != "WORLD" {
		t.Fatalf("reused line = %q, want WORLD", got)
	}

	// Fast-truncate ReplaceCells clears tail and sparse metadata without expanding.
	reused.ensureCombined()
	reused.combined[10] = "e\u0301"
	reused.ensureExtendedAttrs()
	ext := NewExtendedAttrs(0, 7)
	reused.extendedAttrs[12] = ext
	nullCell := CellDataFromCharData(NewCharData(0, NullCellChar, NullCellWidth, NullCellCode))
	reused.ReplaceCells(2, 80, nullCell, false)
	if got := reused.TranslateToString(true, 0, -1); got != "WO" {
		t.Fatalf("after ReplaceCells truncate: got %q, want WO", got)
	}
	if _, ok := reused.combined[10]; ok {
		t.Fatal("combined metadata past truncate point survived")
	}
	if _, ok := reused.extendedAttrs[12]; ok {
		t.Fatal("extendedAttrs past truncate point survived")
	}

	// ResetBlank with extended attrs still populates every column.
	extCell := CellDataFromCharData(NewCharData(0, NullCellChar, NullCellWidth, NullCellCode))
	extCell.Bg = BgFlagHasExtended
	extCell.Extended = ext
	reused.ResetBlank(80, extCell, false, take)
	var cell0, cell79 CellData
	reused.LoadCell(0, &cell0)
	reused.LoadCell(79, &cell79)
	if cell0.Extended == nil || cell0.Extended.URLID() != 7 || cell79.Extended == nil || cell79.Extended.URLID() != 7 {
		t.Fatal("ResetBlank did not preserve extended attributes across columns")
	}
	// ResetBlank back to default clears stale extended attrs.
	reused.ResetBlank(80, nil, false, take)
	reused.LoadCell(0, &cell0)
	if len(reused.extendedAttrs) != 0 || cell0.Extended != nil {
		t.Fatal("ResetBlank to default did not clear extended attributes")
	}
}
