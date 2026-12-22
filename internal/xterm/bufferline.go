package xterm

// Ported from xterm.js src/common/buffer/BufferLine.ts.
// Each cell occupies 3 uint32 slots: content, fg, bg.

const (
	cellSize    = 3
	cellContent = 0
	cellFg      = 1
	cellBg      = 2

	// defaultNullContent is the packed Content word for a standard empty cell
	// (codepoint 0, width 1, not combined).
	defaultNullContent = uint32(NullCellWidth) << ContentWidthShift

	// cleanupThreshold controls when shrink triggers memory cleanup.
	cleanupThreshold = 2
)

// BufferLine stores a single terminal line as a flat []uint32 with 3 values per cell.
type BufferLine struct {
	revision      uint64
	data          []uint32
	combined      map[int]string
	extendedAttrs map[int]*ExtendedAttrs
	Len           int
	IsWrapped     bool
}

// NewBufferLine creates a BufferLine with cols cells, filled with fillCell.
// If fillCell is nil, cells are filled with null cell defaults.
func NewBufferLine(cols int, fillCell *CellData, isWrapped bool) *BufferLine {
	bl := &BufferLine{
		data:      make([]uint32, cols*cellSize),
		Len:       cols,
		IsWrapped: isWrapped,
	}
	if fillCell == nil {
		fillCell = CellDataFromCharData(NewCharData(0, NullCellChar, NullCellWidth, NullCellCode))
	}
	for i := range cols {
		bl.SetCell(i, fillCell)
	}
	return bl
}

func (bl *BufferLine) ensureCombined() {
	if bl.combined == nil {
		bl.combined = make(map[int]string)
	}
}

func (bl *BufferLine) ensureExtendedAttrs() {
	if bl.extendedAttrs == nil {
		bl.extendedAttrs = make(map[int]*ExtendedAttrs)
	}
}

func (bl *BufferLine) ensureMaterialized() {
	need := bl.Len * cellSize
	if len(bl.data) >= need {
		return
	}
	old := len(bl.data)
	if cap(bl.data) >= need {
		bl.data = bl.data[:need]
	} else {
		next := make([]uint32, need)
		copy(next, bl.data)
		bl.data = next
	}
	for i := old; i < need; i += cellSize {
		bl.data[i+cellContent] = defaultNullContent
		bl.data[i+cellFg] = 0
		bl.data[i+cellBg] = 0
	}
}

func (bl *BufferLine) ensureMaterializedTo(cols int) {
	if cols <= 0 {
		return
	}
	if cols > bl.Len {
		cols = bl.Len
	}
	need := cols * cellSize
	if len(bl.data) >= need {
		return
	}
	old := len(bl.data)
	if cap(bl.data) >= need {
		bl.data = bl.data[:need]
	} else {
		full := max(need, bl.Len*cellSize)
		next := make([]uint32, need, full)
		copy(next, bl.data)
		bl.data = next
	}
	for i := old; i < need; i += cellSize {
		bl.data[i+cellContent] = defaultNullContent
		bl.data[i+cellFg] = 0
		bl.data[i+cellBg] = 0
	}
}

func (bl *BufferLine) ensureWriteRange(start, end int) {
	if end <= 0 {
		return
	}
	if end > bl.Len {
		end = bl.Len
	}
	need := end * cellSize
	if len(bl.data) >= need {
		return
	}
	old := len(bl.data)
	if cap(bl.data) >= need {
		bl.data = bl.data[:need]
	} else {
		full := max(need, bl.Len*cellSize)
		next := make([]uint32, need, full)
		copy(next, bl.data)
		bl.data = next
	}
	fillEnd := min(need, max(0, start)*cellSize)
	for i := old; i < fillEnd; i += cellSize {
		bl.data[i+cellContent] = defaultNullContent
		bl.data[i+cellFg] = 0
		bl.data[i+cellBg] = 0
	}
}

// Compact trims trailing default null cells from the backing slice so
// scrollback lines do not retain full-width empty tails. Logical length
// (bl.Len) and all read/write semantics are preserved.
func (bl *BufferLine) Compact() {
	bl.CompactWithPool(nil)
}

// CompactWithPool behaves like Compact and returns any released full-width
// backing slice to put after detaching it from this line.
func (bl *BufferLine) CompactWithPool(put func([]uint32)) {
	if bl == nil {
		return
	}
	if len(bl.combined) == 0 {
		bl.combined = nil
	}
	if len(bl.extendedAttrs) == 0 {
		bl.extendedAttrs = nil
	}
	stored := len(bl.data) / cellSize
	trimmed := stored
	for trimmed > 0 {
		si := (trimmed - 1) * cellSize
		if bl.data[si+cellContent] != defaultNullContent || bl.data[si+cellFg] != 0 || bl.data[si+cellBg] != 0 {
			break
		}
		trimmed--
	}
	if trimmed == 0 {
		if put != nil && bl.data != nil {
			put(bl.data)
		}
		bl.data = nil
		return
	}
	trimmedU32 := trimmed * cellSize
	if trimmedU32*cleanupThreshold <= cap(bl.data) {
		compact := make([]uint32, trimmedU32)
		copy(compact, bl.data[:trimmedU32])
		if put != nil {
			put(bl.data)
		}
		bl.data = compact
	}
}

// ResetBlank reinitializes bl as a blank line of cols cells filled with
// fillCell, reusing its own backing slice or one obtained from take.
func (bl *BufferLine) ResetBlank(cols int, fillCell *CellData, isWrapped bool, take func(int) []uint32) {
	bl.revision++
	bl.Len = cols
	bl.IsWrapped = isWrapped
	if len(bl.combined) > 0 {
		clear(bl.combined)
	}
	if len(bl.extendedAttrs) > 0 {
		clear(bl.extendedAttrs)
	}
	need := cols * cellSize
	if fillCell == nil || (fillCell.Fg == 0 && fillCell.Bg == 0 && (fillCell.Extended == nil || fillCell.Extended.IsEmpty())) {
		if cap(bl.data) < need && take != nil {
			bl.data = take(need)
		}
		bl.data = bl.data[:0]
		return
	}
	if cap(bl.data) >= need {
		bl.data = bl.data[:need]
	} else if take != nil {
		bl.data = take(need)
	} else {
		bl.data = make([]uint32, need)
	}
	if fillCell.Extended == nil || fillCell.Extended.IsEmpty() {
		fg, bg := fillCell.Fg, fillCell.Bg
		for i := 0; i < need; i += cellSize {
			bl.data[i+cellContent] = defaultNullContent
			bl.data[i+cellFg] = fg
			bl.data[i+cellBg] = bg
		}
		return
	}
	for i := range cols {
		bl.SetCell(i, fillCell)
	}
}

// --- Primitive getters ---

// GetWidth returns the display width of the cell at index.
func (bl *BufferLine) GetWidth(index int) int {
	si := index * cellSize
	if si >= len(bl.data) {
		return NullCellWidth
	}
	return int(bl.data[si+cellContent] >> ContentWidthShift)
}

// HasWidth returns non-zero if the cell at index has a width set.
func (bl *BufferLine) HasWidth(index int) uint32 {
	si := index * cellSize
	if si >= len(bl.data) {
		return defaultNullContent
	}
	return bl.data[si+cellContent] & ContentWidthMask
}

// GetFg returns the fg attribute of the cell at index.
func (bl *BufferLine) GetFg(index int) uint32 {
	si := index * cellSize
	if si >= len(bl.data) {
		return 0
	}
	return bl.data[si+cellFg]
}

// GetBg returns the bg attribute of the cell at index.
func (bl *BufferLine) GetBg(index int) uint32 {
	si := index * cellSize
	if si >= len(bl.data) {
		return 0
	}
	return bl.data[si+cellBg]
}

// HasContent returns non-zero if the cell at index has content.
func (bl *BufferLine) HasContent(index int) uint32 {
	si := index * cellSize
	if si >= len(bl.data) {
		return 0
	}
	return bl.data[si+cellContent] & ContentHasContentMask
}

// GetCodePoint returns the codepoint of the cell at index.
// For combined cells, returns the last char code of the combined string.
func (bl *BufferLine) GetCodePoint(index int) uint32 {
	si := index * cellSize
	if si >= len(bl.data) {
		return 0
	}
	content := bl.data[si+cellContent]
	if content&ContentIsCombinedMask != 0 {
		s := bl.combined[index]
		if len(s) == 0 {
			return 0
		}
		// Return last byte as charCode (matching xterm.js charCodeAt behavior for BMP)
		runes := []rune(s)
		return uint32(runes[len(runes)-1])
	}
	return content & ContentCodepointMask
}

// IsCombined returns non-zero if the cell at index has combined content.
func (bl *BufferLine) IsCombined(index int) uint32 {
	si := index * cellSize
	if si >= len(bl.data) {
		return 0
	}
	return bl.data[si+cellContent] & ContentIsCombinedMask
}

// GetString returns the string content of the cell at index.
func (bl *BufferLine) GetString(index int) string {
	si := index * cellSize
	if si >= len(bl.data) {
		return ""
	}
	content := bl.data[si+cellContent]
	if content&ContentIsCombinedMask != 0 {
		return bl.combined[index]
	}
	cp := content & ContentCodepointMask
	if cp != 0 {
		return string(rune(cp))
	}
	return ""
}

// IsProtected returns non-zero if the cell at index has the PROTECTED flag.
func (bl *BufferLine) IsProtected(index int) uint32 {
	si := index * cellSize
	if si >= len(bl.data) {
		return 0
	}
	return bl.data[si+cellBg] & BgFlagProtected
}

// --- Get/Set (legacy CharData) ---

// Get returns the cell at index as a legacy CharData tuple.
func (bl *BufferLine) Get(index int) CharData {
	si := index * cellSize
	if si >= len(bl.data) {
		return NewCharData(0, NullCellChar, NullCellWidth, NullCellCode)
	}
	content := bl.data[si+cellContent]
	cp := content & ContentCodepointMask
	var ch string
	if content&ContentIsCombinedMask != 0 {
		ch = bl.combined[index]
	} else if cp != 0 {
		ch = string(rune(cp))
	}
	var code uint32
	if content&ContentIsCombinedMask != 0 {
		runes := []rune(bl.combined[index])
		if len(runes) > 0 {
			code = uint32(runes[len(runes)-1])
		}
	} else {
		code = cp
	}
	return NewCharData(
		bl.data[si+cellFg],
		ch,
		int(content>>ContentWidthShift),
		code,
	)
}

// Set sets the cell at index from a legacy CharData tuple.
func (bl *BufferLine) Set(index int, value CharData) {
	bl.ensureMaterialized()
	bl.revision++
	bl.data[index*cellSize+cellFg] = CharDataAttr(value)
	ch := CharDataChar(value)
	width := CharDataWidth(value)
	runes := []rune(ch)
	if len(runes) > 1 {
		bl.ensureCombined()
		bl.combined[index] = ch
		bl.data[index*cellSize+cellContent] = ContentIsCombinedMask | (uint32(width) << ContentWidthShift)
	} else if len(runes) == 1 {
		delete(bl.combined, index)
		bl.data[index*cellSize+cellContent] = uint32(runes[0]) | (uint32(width) << ContentWidthShift)
	} else {
		delete(bl.combined, index)
		bl.data[index*cellSize+cellContent] = uint32(width) << ContentWidthShift
	}
}

// --- Cell-level operations ---

// LoadCell loads the cell at index into the provided CellData, returning it.
func (bl *BufferLine) LoadCell(index int, cell *CellData) *CellData {
	si := index * cellSize
	if si >= len(bl.data) {
		cell.Content = defaultNullContent
		cell.Fg = 0
		cell.Bg = 0
		cell.CombinedData = ""
		cell.Extended = nil
		return cell
	}
	cell.Content = bl.data[si+cellContent]
	cell.Fg = bl.data[si+cellFg]
	cell.Bg = bl.data[si+cellBg]
	if cell.Content&ContentIsCombinedMask != 0 {
		cell.CombinedData = bl.combined[index]
	} else {
		cell.CombinedData = ""
	}
	if cell.Bg&BgFlagHasExtended != 0 {
		cell.Extended = bl.extendedAttrs[index]
	} else {
		cell.Extended = nil
	}
	return cell
}

// SetCell sets the cell at index from a CellData.
func (bl *BufferLine) SetCell(index int, cell *CellData) {
	bl.ensureMaterializedTo(index + 1)
	bl.revision++
	if cell.Content&ContentIsCombinedMask != 0 {
		bl.ensureCombined()
		bl.combined[index] = cell.CombinedData
	} else if bl.combined != nil {
		delete(bl.combined, index)
	}
	if cell.Bg&BgFlagHasExtended != 0 {
		bl.ensureExtendedAttrs()
		bl.extendedAttrs[index] = cell.Extended
	} else if bl.extendedAttrs != nil {
		delete(bl.extendedAttrs, index)
	}
	si := index * cellSize
	bl.data[si+cellContent] = cell.Content
	bl.data[si+cellFg] = cell.Fg
	bl.data[si+cellBg] = cell.Bg
}

// SetCellFromCodepoint sets a cell from a codepoint, width, and attribute data.
func (bl *BufferLine) SetCellFromCodepoint(index int, codePoint uint32, width int, attrs *AttributeData) {
	bl.ensureMaterializedTo(index + 1)
	bl.revision++
	if bl.combined != nil {
		delete(bl.combined, index)
	}
	if attrs.Bg&BgFlagHasExtended != 0 {
		bl.ensureExtendedAttrs()
		bl.extendedAttrs[index] = attrs.Extended
	} else if bl.extendedAttrs != nil {
		delete(bl.extendedAttrs, index)
	}
	si := index * cellSize
	bl.data[si+cellContent] = codePoint | (uint32(width) << ContentWidthShift)
	bl.data[si+cellFg] = attrs.Fg
	bl.data[si+cellBg] = attrs.Bg
}

// setASCIIBytes writes printable 7-bit characters with width 1 into a
// contiguous cell range. The caller guarantees that attrs has no extended
// payload. Sparse cell metadata is cleared only when it exists.
func (bl *BufferLine) setASCIIBytes(index int, data []byte, attrs *AttributeData) {
	if len(data) == 0 || index < 0 || index >= bl.Len {
		return
	}
	if max := bl.Len - index; len(data) > max {
		data = data[:max]
	}
	bl.ensureWriteRange(index, index+len(data))
	bl.revision++
	if bl.combined != nil {
		for offset := range data {
			delete(bl.combined, index+offset)
		}
	}
	if bl.extendedAttrs != nil {
		for offset := range data {
			delete(bl.extendedAttrs, index+offset)
		}
	}
	fg, bg := attrs.Fg, attrs.Bg
	for offset, b := range data {
		si := (index + offset) * cellSize
		bl.data[si+cellContent] = uint32(b) | (1 << ContentWidthShift)
		bl.data[si+cellFg] = fg
		bl.data[si+cellBg] = bg
	}
}

func (bl *BufferLine) setASCIICodepoints(index int, data []uint32, attrs *AttributeData) {
	if len(data) == 0 || index < 0 || index >= bl.Len {
		return
	}
	if max := bl.Len - index; len(data) > max {
		data = data[:max]
	}
	bl.ensureWriteRange(index, index+len(data))
	bl.revision++
	if bl.combined != nil {
		for offset := range data {
			delete(bl.combined, index+offset)
		}
	}
	if bl.extendedAttrs != nil {
		for offset := range data {
			delete(bl.extendedAttrs, index+offset)
		}
	}
	fg, bg := attrs.Fg, attrs.Bg
	for offset, b := range data {
		si := (index + offset) * cellSize
		bl.data[si+cellContent] = uint32(b) | (1 << ContentWidthShift)
		bl.data[si+cellFg] = fg
		bl.data[si+cellBg] = bg
	}
}

// maxCombinedCellBytes bounds one cell's combining string. Scrollback is
// otherwise counted in lines, so an endless join would retain the whole stream.
const maxCombinedCellBytes = 256

// AddCodepointToCell adds a combining codepoint to the cell at index.
func (bl *BufferLine) AddCodepointToCell(index int, codePoint uint32, width int) {
	bl.ensureMaterialized()
	content := bl.data[index*cellSize+cellContent]
	if content&ContentIsCombinedMask != 0 {
		bl.ensureCombined()
		addition := string(rune(codePoint))
		if len(bl.combined[index])+len(addition) > maxCombinedCellBytes {
			return
		}
		bl.revision++
		bl.combined[index] += addition
	} else {
		bl.revision++
		cp := content & ContentCodepointMask
		if cp != 0 {
			bl.ensureCombined()
			bl.combined[index] = string(rune(cp)) + string(rune(codePoint))
			content &= ^ContentCodepointMask
			content |= ContentIsCombinedMask
		} else {
			content = codePoint | (1 << ContentWidthShift)
		}
	}
	if width > 0 {
		content &= ^ContentWidthMask
		content |= uint32(width) << ContentWidthShift
	}
	bl.data[index*cellSize+cellContent] = content
}

// --- Bulk operations ---

// InsertCells inserts n cells at pos, shifting existing cells right.
// Cells that fall off the end are lost. New cells are filled with fillCell.
func (bl *BufferLine) InsertCells(pos, n int, fillCell *CellData) {
	bl.ensureMaterialized()
	bl.revision++
	pos %= bl.Len
	// Handle fullwidth at pos: reset cell to the left if pos is second cell of a wide char
	if pos > 0 && bl.GetWidth(pos-1) == 2 {
		bl.SetCellFromCodepoint(pos-1, 0, 1, &fillCell.AttributeData)
		bl.SetCell(pos, fillCell)
	}
	if n < bl.Len-pos {
		var tmp CellData
		for i := bl.Len - pos - n - 1; i >= 0; i-- {
			bl.SetCell(pos+n+i, bl.LoadCell(pos+i, &tmp))
		}
		for i := range n {
			bl.SetCell(pos+i, fillCell)
		}
	} else {
		for i := pos; i < bl.Len; i++ {
			bl.SetCell(i, fillCell)
		}
	}
	// Handle fullwidth at line end
	if bl.GetWidth(bl.Len-1) == 2 {
		bl.SetCellFromCodepoint(bl.Len-1, 0, 1, &fillCell.AttributeData)
	}
}

// DeleteCells deletes n cells at pos, shifting remaining cells left.
// Vacated cells at the end are filled with fillCell.
func (bl *BufferLine) DeleteCells(pos, n int, fillCell *CellData) {
	bl.ensureMaterialized()
	bl.revision++
	pos %= bl.Len
	if n < bl.Len-pos {
		var tmp CellData
		for i := range bl.Len - pos - n {
			bl.SetCell(pos+i, bl.LoadCell(pos+n+i, &tmp))
		}
		for i := bl.Len - n; i < bl.Len; i++ {
			bl.SetCell(i, fillCell)
		}
	} else {
		for i := pos; i < bl.Len; i++ {
			bl.SetCell(i, fillCell)
		}
	}
	// Handle fullwidth at pos
	if pos > 0 && bl.GetWidth(pos-1) == 2 {
		bl.SetCellFromCodepoint(pos-1, 0, 1, &fillCell.AttributeData)
	}
	if bl.GetWidth(pos) == 0 && bl.HasContent(pos) == 0 {
		bl.SetCellFromCodepoint(pos, 0, 1, &fillCell.AttributeData)
	}
}

// ReplaceCells replaces cells in [start, end) with fillCell.
func (bl *BufferLine) ReplaceCells(start, end int, fillCell *CellData, respectProtect bool) {
	if !respectProtect && end >= bl.Len && fillCell != nil &&
		fillCell.Content == defaultNullContent && fillCell.Fg == 0 && fillCell.Bg == 0 &&
		(fillCell.Extended == nil || fillCell.Extended.IsEmpty()) {
		if start < 0 {
			start = 0
		}
		bl.revision++
		if start > 0 && bl.GetWidth(start-1) == 2 {
			bl.SetCellFromCodepoint(start-1, 0, 1, &fillCell.AttributeData)
		}
		for column := range bl.combined {
			if column >= start {
				delete(bl.combined, column)
			}
		}
		for column := range bl.extendedAttrs {
			if column >= start {
				delete(bl.extendedAttrs, column)
			}
		}
		if cut := start * cellSize; cut < len(bl.data) {
			bl.data = bl.data[:cut]
		}
		return
	}
	bl.ensureMaterialized()
	bl.revision++
	if respectProtect {
		if start > 0 && bl.GetWidth(start-1) == 2 && bl.IsProtected(start-1) == 0 {
			bl.SetCellFromCodepoint(start-1, 0, 1, &fillCell.AttributeData)
		}
		if end < bl.Len && bl.GetWidth(end-1) == 2 && bl.IsProtected(end) == 0 {
			bl.SetCellFromCodepoint(end, 0, 1, &fillCell.AttributeData)
		}
		for start < end && start < bl.Len {
			if bl.IsProtected(start) == 0 {
				bl.SetCell(start, fillCell)
			}
			start++
		}
		return
	}
	// Handle fullwidth at start
	if start > 0 && bl.GetWidth(start-1) == 2 {
		bl.SetCellFromCodepoint(start-1, 0, 1, &fillCell.AttributeData)
	}
	// Handle fullwidth at end
	if end < bl.Len && bl.GetWidth(end-1) == 2 {
		bl.SetCellFromCodepoint(end, 0, 1, &fillCell.AttributeData)
	}
	if fillCell.Content&ContentIsCombinedMask == 0 && fillCell.Bg&BgFlagHasExtended == 0 {
		end = min(end, bl.Len)
		// Packed cells need only three stores. Sparse metadata is cleared once
		// per range instead of probing two maps on every erased column.
		for column := range bl.combined {
			if column >= start && column < end {
				delete(bl.combined, column)
			}
		}
		for column := range bl.extendedAttrs {
			if column >= start && column < end {
				delete(bl.extendedAttrs, column)
			}
		}
		for index := start * cellSize; index < end*cellSize; index += cellSize {
			bl.data[index+cellContent] = fillCell.Content
			bl.data[index+cellFg] = fillCell.Fg
			bl.data[index+cellBg] = fillCell.Bg
		}
		return
	}
	for start < end && start < bl.Len {
		bl.SetCell(start, fillCell)
		start++
	}
}

// Resize resizes the line to cols cells, filling new cells with fillCell.
// Returns true if a CleanupMemory call would free excess memory.
func (bl *BufferLine) Resize(cols int, fillCell *CellData) bool {
	bl.revision++
	if cols == bl.Len {
		return len(bl.data)*4*cleanupThreshold < cap(bl.data)*4
	}
	uint32Cells := cols * cellSize
	if cols > bl.Len {
		if len(bl.data) < bl.Len*cellSize && fillCell != nil &&
			fillCell.Content == defaultNullContent && fillCell.Fg == 0 && fillCell.Bg == 0 {
			bl.Len = cols
			return len(bl.data)*4*cleanupThreshold < cap(bl.data)*4
		}
		bl.ensureMaterialized()
		if cap(bl.data) >= uint32Cells {
			bl.data = bl.data[:uint32Cells]
		} else {
			newData := make([]uint32, uint32Cells)
			copy(newData, bl.data)
			bl.data = newData
		}
		for i := bl.Len; i < cols; i++ {
			bl.SetCell(i, fillCell)
		}
	} else {
		if len(bl.data) > uint32Cells {
			bl.data = bl.data[:uint32Cells]
		}
		// Remove combined data and extended attrs beyond new length
		for k := range bl.combined {
			if k >= cols {
				delete(bl.combined, k)
			}
		}
		for k := range bl.extendedAttrs {
			if k >= cols {
				delete(bl.extendedAttrs, k)
			}
		}
	}
	bl.Len = cols
	return len(bl.data)*4*cleanupThreshold < cap(bl.data)*4
}

// CleanupMemory reallocates the backing array if it exceeds the threshold.
// Returns 1 if cleanup happened, 0 otherwise.
func (bl *BufferLine) CleanupMemory() int {
	if len(bl.data)*4*cleanupThreshold < cap(bl.data)*4 {
		if len(bl.data) == 0 {
			bl.data = nil
			return 1
		}
		newData := make([]uint32, len(bl.data))
		copy(newData, bl.data)
		bl.data = newData
		return 1
	}
	return 0
}

// Fill fills all cells with fillCell.
func (bl *BufferLine) Fill(fillCell *CellData, respectProtect bool) {
	bl.ensureMaterialized()
	bl.revision++
	if respectProtect {
		for i := range bl.Len {
			if bl.IsProtected(i) == 0 {
				bl.SetCell(i, fillCell)
			}
		}
		return
	}
	if bl.combined != nil {
		clear(bl.combined)
	}
	if bl.extendedAttrs != nil {
		clear(bl.extendedAttrs)
	}
	for i := range bl.Len {
		bl.SetCell(i, fillCell)
	}
}

// CopyFrom copies all data from another BufferLine.
func (bl *BufferLine) CopyFrom(line *BufferLine) {
	bl.revision++
	need := len(line.data)
	if need == 0 {
		bl.data = nil
	} else {
		if cap(bl.data) >= need {
			bl.data = bl.data[:need]
		} else {
			bl.data = make([]uint32, need)
		}
		copy(bl.data, line.data)
	}
	bl.Len = line.Len
	bl.copySparseMapsFrom(line)
	bl.IsWrapped = line.IsWrapped
}

// Clone returns a deep copy of the BufferLine.
func (bl *BufferLine) Clone() *BufferLine {
	var data []uint32
	if len(bl.data) > 0 {
		data = make([]uint32, len(bl.data))
		copy(data, bl.data)
	}
	newLine := &BufferLine{
		data:      data,
		Len:       bl.Len,
		IsWrapped: bl.IsWrapped,
	}
	newLine.copySparseMapsFrom(bl)
	return newLine
}

// --- Query ---

// GetTrimmedLength returns the number of columns with content, accounting for wide chars.
func (bl *BufferLine) GetTrimmedLength() int {
	limit := min(bl.Len, len(bl.data)/cellSize)
	for i := limit - 1; i >= 0; i-- {
		if bl.data[i*cellSize+cellContent]&ContentHasContentMask != 0 {
			return i + int(bl.data[i*cellSize+cellContent]>>ContentWidthShift)
		}
	}
	return 0
}

// GetNoBgTrimmedLength returns the trimmed length considering both content and bg color.
func (bl *BufferLine) GetNoBgTrimmedLength() int {
	limit := min(bl.Len, len(bl.data)/cellSize)
	for i := limit - 1; i >= 0; i-- {
		if bl.data[i*cellSize+cellContent]&ContentHasContentMask != 0 ||
			bl.data[i*cellSize+cellBg]&AttrCMMask != 0 {
			return i + int(bl.data[i*cellSize+cellContent]>>ContentWidthShift)
		}
	}
	return 0
}

// CopyCellsFrom copies length cells from src starting at srcCol to bl starting at destCol.
func (bl *BufferLine) CopyCellsFrom(src *BufferLine, srcCol, destCol, length int, applyInReverse bool) {
	bl.ensureMaterialized()
	bl.revision++
	srcData := src.data
	srcCols := len(srcData) / cellSize
	copyOne := func(cell int) {
		sc := srcCol + cell
		dc := destCol + cell
		di := dc * cellSize
		if sc >= srcCols {
			bl.data[di+cellContent] = defaultNullContent
			bl.data[di+cellFg] = 0
			bl.data[di+cellBg] = 0
			delete(bl.combined, dc)
			delete(bl.extendedAttrs, dc)
			return
		}
		si := sc * cellSize
		bl.data[di+cellContent] = srcData[si+cellContent]
		bl.data[di+cellFg] = srcData[si+cellFg]
		bl.data[di+cellBg] = srcData[si+cellBg]
		bl.copyCellMapsFrom(src, sc, dc)
	}
	if applyInReverse {
		for cell := length - 1; cell >= 0; cell-- {
			copyOne(cell)
		}
	} else {
		for cell := range length {
			copyOne(cell)
		}
	}
}

// copyCellMapsFrom copies the sparse combined and extended attribute entries for a
// single cell from src[srcCol] to bl[destCol]. It uses the source cell flags to
// decide whether a sparse entry exists, so only the requested cells are touched.
func (bl *BufferLine) copyCellMapsFrom(src *BufferLine, srcCol, destCol int) {
	if srcData := src.data; srcData[srcCol*cellSize+cellContent]&ContentIsCombinedMask != 0 {
		bl.ensureCombined()
		bl.combined[destCol] = src.combined[srcCol]
	} else {
		delete(bl.combined, destCol)
	}
	if src.data[srcCol*cellSize+cellBg]&BgFlagHasExtended != 0 {
		bl.ensureExtendedAttrs()
		bl.extendedAttrs[destCol] = src.extendedAttrs[srcCol]
	} else {
		delete(bl.extendedAttrs, destCol)
	}
}

func (bl *BufferLine) copySparseMapsFrom(src *BufferLine) {
	if len(src.combined) == 0 {
		if bl.combined != nil {
			clear(bl.combined)
		}
	} else {
		if bl.combined == nil {
			bl.combined = make(map[int]string, len(src.combined))
		} else {
			clear(bl.combined)
		}
		for key, value := range src.combined {
			bl.combined[key] = value
		}
	}

	if len(src.extendedAttrs) == 0 {
		if bl.extendedAttrs != nil {
			clear(bl.extendedAttrs)
		}
	} else {
		if bl.extendedAttrs == nil {
			bl.extendedAttrs = make(map[int]*ExtendedAttrs, len(src.extendedAttrs))
		} else {
			clear(bl.extendedAttrs)
		}
		for key, value := range src.extendedAttrs {
			bl.extendedAttrs[key] = value
		}
	}
}

// TranslateToString converts the line to a string.
// If trimRight is true, trailing empty cells are excluded.
// startCol and endCol define the range (endCol is exclusive, -1 means bl.Len).
func (bl *BufferLine) TranslateToString(trimRight bool, startCol, endCol int) string {
	if endCol < 0 {
		endCol = bl.Len
	}
	if trimRight {
		tl := bl.GetTrimmedLength()
		if tl < endCol {
			endCol = tl
		}
	}
	result := make([]byte, 0, endCol-startCol)
	for startCol < endCol {
		si := startCol * cellSize
		if si >= len(bl.data) {
			result = append(result, WhitespaceCellChar...)
			startCol++
			continue
		}
		content := bl.data[si+cellContent]
		cp := content & ContentCodepointMask
		var chars string
		if content&ContentIsCombinedMask != 0 {
			chars = bl.combined[startCol]
		} else if cp != 0 {
			chars = string(rune(cp))
		} else {
			chars = WhitespaceCellChar
		}
		result = append(result, chars...)
		w := int(content >> ContentWidthShift)
		if w == 0 {
			w = 1
		}
		startCol += w
	}
	return string(result)
}
