package govt

import "testing"

func TestShellBackspaceRedrawAfterNarrowEmoji(t *testing.T) {
	e := New(20, 2, 0)
	defer e.Close()
	e.Write([]byte("A\bA✈"))
	e.Write([]byte("\b\bA \b"))
	snapshot := e.Snapshot()
	cells := snapshot.RowsData[0].Cells
	if snapshot.CursorX != 1 || cells[0].Text != "A" || cells[1].Text != " " || cells[2].Width != 1 {
		t.Fatalf("shell backspace redraw: cursor=%d cells=%+v", snapshot.CursorX, cells[:3])
	}
	e.Write([]byte("Z"))
	cells = e.Snapshot().RowsData[0].Cells
	if cells[0].Text != "A" || cells[1].Text != "Z" {
		t.Fatalf("typing after backspace: %+v", cells[:3])
	}
}

func TestWideEmojiEditingUsesTerminalColumns(t *testing.T) {
	for _, symbol := range []string{"🔎", "界"} {
		e := New(8, 2, 0)
		t.Cleanup(e.Close)
		e.Write([]byte("A" + symbol + "B\x1b[3D"))
		if got := e.Snapshot().CursorX; got != 1 {
			t.Fatalf("%q: cursor at %d after moving back three columns", symbol, got)
		}
		e.Write([]byte("\x1b[2P\x1b[2@"))
		cells := e.Snapshot().RowsData[0].Cells
		if cells[1].Text != "" || cells[2].Text != "" || cells[3].Text != "B" {
			t.Fatalf("%q: delete and insert two columns: %+v", symbol, cells[:4])
		}
		e.Write([]byte(symbol + "\x1b[D\x1b[@"))
		cells = e.Snapshot().RowsData[0].Cells
		if cells[1].Width != 1 || cells[2].Width != 1 || cells[3].Width != 1 || cells[4].Text != "B" {
			t.Fatalf("%q: insertion through wide glyph left a continuation: %+v", symbol, cells[:5])
		}
	}
}

func TestPrivateUseIconAgreesWithShellColumnsAndWrap(t *testing.T) {
	e := New(4, 3, 0)
	defer e.Close()
	e.Write([]byte("abZ"))
	s := e.Snapshot()
	if s.RowsData[0].Cells[2].Text != "" || s.RowsData[0].Cells[2].Width != 1 || s.RowsData[0].Cells[3].Text != "Z" || s.CursorY != 0 {
		t.Fatalf("prompt wrapped despite fitting four logical columns: %+v", s)
	}
	e.Write([]byte("!"))
	s = e.Snapshot()
	if s.RowsData[1].Cells[0].Text != "!" || !s.RowsData[1].Wrapped || s.CursorX != 1 || s.CursorY != 1 {
		t.Fatal("wrapping does not match logical columns")
	}
}
