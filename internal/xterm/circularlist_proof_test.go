package xterm

import (
	"fmt"
	"slices"
	"testing"
)

type refList struct {
	items        []int
	maxLen       int
	trimCount    int
	deleteEvents []DeleteEvent
	insertEvents []InsertEvent
}

func newRefList(maxLen int) *refList {
	return &refList{maxLen: maxLen}
}

func (r *refList) push(v int) {
	r.items = append(r.items, v)
	if len(r.items) > r.maxLen {
		r.items = r.items[1:]
		r.trimCount++
	}
}

func (r *refList) recycle(v int) {
	r.items = append(r.items[1:], v)
	r.trimCount++
}

func (r *refList) pop() int {
	v := r.items[len(r.items)-1]
	r.items = r.items[:len(r.items)-1]
	return v
}

func (r *refList) trimStart(count int) {
	if count <= 0 {
		return
	}
	if count > len(r.items) {
		count = len(r.items)
	}
	r.items = r.items[count:]
	r.trimCount += count
}

func (r *refList) splice(start, deleteCount int, items ...int) {
	if deleteCount > 0 {
		if deleteCount > len(r.items)-start {
			deleteCount = len(r.items) - start
		}
		if deleteCount > 0 {
			r.items = append(r.items[:start], r.items[start+deleteCount:]...)
			r.deleteEvents = append(r.deleteEvents, DeleteEvent{Index: start, Amount: deleteCount})
		}
	}
	if len(items) > 0 {
		next := make([]int, 0, len(r.items)+len(items))
		next = append(next, r.items[:start]...)
		next = append(next, items...)
		next = append(next, r.items[start:]...)
		r.insertEvents = append(r.insertEvents, InsertEvent{Index: start, Amount: len(items)})
		if len(next) > r.maxLen {
			trim := len(next) - r.maxLen
			next = next[trim:]
			r.trimCount += trim
		}
		r.items = next
	}
}

func (r *refList) shiftElements(start, count, offset int) {
	if count <= 0 || offset == 0 {
		return
	}
	if offset > 0 {
		newLen := max(len(r.items), start+count+offset)
		next := make([]int, newLen)
		copy(next, r.items)
		for i := count - 1; i >= 0; i-- {
			next[start+i+offset] = r.items[start+i]
		}
		if len(next) > r.maxLen {
			trim := len(next) - r.maxLen
			next = next[trim:]
			r.trimCount += trim
		}
		r.items = next
	} else {
		for i := 0; i < count; i++ {
			r.items[start+i+offset] = r.items[start+i]
		}
	}
}

func (r *refList) setLength(n int) {
	if n > len(r.items) {
		r.items = append(r.items, make([]int, n-len(r.items))...)
	} else {
		r.items = r.items[:n]
	}
}

func (r *refList) setMaxLength(n int) {
	r.maxLen = n
	if len(r.items) > n {
		r.items = r.items[:n]
	}
}

func verifyCircularAgainstRef(t *testing.T, cl *CircularList[int], ref *refList, trimTotal int, delEvs []DeleteEvent, insEvs []InsertEvent, trace string) {
	t.Helper()
	if cl.maxLen > 0 && (cl.startIdx < 0 || cl.startIdx >= cl.maxLen) {
		t.Fatalf("%s: startIdx=%d out of [0,%d)", trace, cl.startIdx, cl.maxLen)
	}
	if cl.length < 0 || cl.length > cl.maxLen {
		t.Fatalf("%s: length=%d out of [0,%d]", trace, cl.length, cl.maxLen)
	}
	if cl.Length() != len(ref.items) || cl.MaxLength() != ref.maxLen {
		t.Fatalf("%s: len=%d/%d max=%d/%d", trace, cl.Length(), len(ref.items), cl.MaxLength(), ref.maxLen)
	}
	for i, want := range ref.items {
		if got := cl.Get(i); got != want {
			gotSlice := make([]int, cl.Length())
			for j := range gotSlice {
				gotSlice[j] = cl.Get(j)
			}
			t.Fatalf("%s: element[%d]=%d want=%d (got=%v want=%v)", trace, i, got, want, gotSlice, ref.items)
		}
	}
	if trimTotal != ref.trimCount {
		t.Fatalf("%s: trim=%d want=%d", trace, trimTotal, ref.trimCount)
	}
	if !slices.Equal(delEvs, ref.deleteEvents) {
		t.Fatalf("%s: deletes=%v want=%v", trace, delEvs, ref.deleteEvents)
	}
	if !slices.Equal(insEvs, ref.insertEvents) {
		t.Fatalf("%s: inserts=%v want=%v", trace, insEvs, ref.insertEvents)
	}
}

// Exhaustively tests CircularList over all reachable ring offsets and all valid
// single-step operations (Push, Recycle, Pop, TrimStart, Splice, ShiftElements,
// SetLength, SetMaxLength) for capacities 1..5 against a simple slice model.
func TestCircularListDifferentialProof(t *testing.T) {
	checked := 0
	for maxLen := 1; maxLen <= 5; maxLen++ {
		for startIdx := 0; startIdx < maxLen; startIdx++ {
			for length := 0; length <= maxLen; length++ {
				setup := func() (*CircularList[int], *refList, *int, *[]DeleteEvent, *[]InsertEvent) {
					cl := NewCircularList[int](maxLen)
					cl.startIdx = startIdx
					cl.length = length
					ref := newRefList(maxLen)
					for i := 0; i < length; i++ {
						val := 100 + i
						cl.Set(i, val)
						ref.items = append(ref.items, val)
					}
					var trimTotal int
					var delEvs []DeleteEvent
					var insEvs []InsertEvent
					cl.OnTrimEmitter.Event(func(n int) { trimTotal += n })
					cl.OnDeleteEmitter.Event(func(e DeleteEvent) { delEvs = append(delEvs, e) })
					cl.OnInsertEmitter.Event(func(e InsertEvent) { insEvs = append(insEvs, e) })
					return cl, ref, &trimTotal, &delEvs, &insEvs
				}

				// 1. Push
				{
					cl, ref, trims, dels, ins := setup()
					cl.Push(999)
					ref.push(999)
					verifyCircularAgainstRef(t, cl, ref, *trims, *dels, *ins, fmt.Sprintf("cap=%d start=%d len=%d Push", maxLen, startIdx, length))
					checked++
				}

				// 2. Recycle (when full)
				if length == maxLen {
					cl, ref, trims, dels, ins := setup()
					_ = cl.Recycle()
					cl.Set(cl.Length()-1, 888)
					ref.recycle(888)
					verifyCircularAgainstRef(t, cl, ref, *trims, *dels, *ins, fmt.Sprintf("cap=%d start=%d len=%d Recycle", maxLen, startIdx, length))
					checked++
				}

				// 3. Pop (when non-empty)
				if length > 0 {
					cl, ref, trims, dels, ins := setup()
					got := cl.Pop()
					want := ref.pop()
					if got != want {
						t.Fatalf("Pop got=%d want=%d", got, want)
					}
					verifyCircularAgainstRef(t, cl, ref, *trims, *dels, *ins, fmt.Sprintf("cap=%d start=%d len=%d Pop", maxLen, startIdx, length))
					checked++
				}

				// 4. TrimStart across all counts 0..length+1
				for count := 0; count <= length+1; count++ {
					cl, ref, trims, dels, ins := setup()
					cl.TrimStart(count)
					ref.trimStart(count)
					verifyCircularAgainstRef(t, cl, ref, *trims, *dels, *ins, fmt.Sprintf("cap=%d start=%d len=%d TrimStart(%d)", maxLen, startIdx, length, count))
					checked++
				}

				// 5. Splice across all start, deleteCount, and 0..3 inserted items
				// (including over-capacity inserts at front/middle/back).
				for s := 0; s <= length; s++ {
					for del := 0; del <= length-s+1; del++ {
						for insN := 0; insN <= 3; insN++ {
							items := make([]int, insN)
							for k := range items {
								items[k] = 500 + k
							}
							cl, ref, trims, dels, ins := setup()
							cl.Splice(s, del, items...)
							ref.splice(s, del, items...)
							verifyCircularAgainstRef(t, cl, ref, *trims, *dels, *ins, fmt.Sprintf("cap=%d start=%d len=%d Splice(%d,%d,%d)", maxLen, startIdx, length, s, del, insN))
							checked++
						}
					}
				}

				// 6. ShiftElements across all valid (start, count, offset)
				for s := 0; s < length; s++ {
					for cnt := 0; cnt <= length-s; cnt++ {
						for off := -s; off <= maxLen; off++ {
							cl, ref, trims, dels, ins := setup()
							cl.ShiftElements(s, cnt, off)
							ref.shiftElements(s, cnt, off)
							verifyCircularAgainstRef(t, cl, ref, *trims, *dels, *ins, fmt.Sprintf("cap=%d start=%d len=%d Shift(%d,%d,%d)", maxLen, startIdx, length, s, cnt, off))
							checked++
						}
					}
				}

				// 7. SetLength and SetMaxLength
				for newLen := 0; newLen <= maxLen; newLen++ {
					cl, ref, trims, dels, ins := setup()
					cl.SetLength(newLen)
					ref.setLength(newLen)
					verifyCircularAgainstRef(t, cl, ref, *trims, *dels, *ins, fmt.Sprintf("cap=%d start=%d len=%d SetLength(%d)", maxLen, startIdx, length, newLen))
					checked++
				}
				for newMax := 1; newMax <= 6; newMax++ {
					cl, ref, trims, dels, ins := setup()
					cl.SetMaxLength(newMax)
					ref.setMaxLength(newMax)
					verifyCircularAgainstRef(t, cl, ref, *trims, *dels, *ins, fmt.Sprintf("cap=%d start=%d len=%d SetMaxLength(%d)", maxLen, startIdx, length, newMax))
					checked++
				}
			}
		}
	}
	t.Logf("circularlist transitions=%d", checked)
}
