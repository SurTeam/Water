package gosupervisor

import (
	"bytes"
	"strconv"
	"strings"
)

// historyRestore records only finite input modes and parser state at the raw
// history boundary. It is not a screen snapshot and never changes byte offsets.
type historyRestore struct {
	state      byte
	osc        bool
	overflow   bool
	pendingBuf [128]byte
	pendingLen int
	modes      [8]int
}

func (r *historyRestore) pendingBytes() []byte {
	return r.pendingBuf[:r.pendingLen]
}

func (r *historyRestore) observe(data []byte) {
	for i := 0; i < len(data); i++ {
		b := data[i]
		switch r.state {
		case 0:
			idx := bytes.IndexByte(data[i:], 0x1b)
			if idx < 0 {
				return
			}
			i += idx
			r.state = 'e'
		case 'e':
			if b < 0x20 && b != 0x18 && b != 0x1a && b != 0x1b || b == 0x7f {
				continue
			}
			switch b {
			case '[':
				r.state = 'c'
				r.pendingBuf[0] = 0x1b
				r.pendingBuf[1] = '['
				r.pendingLen = 2
				r.overflow = false
			case ']':
				r.state = 's'
				r.osc = true
			case 'P', 'X', '^', '_':
				r.state = 's'
				r.osc = false
			case 'c':
				*r = historyRestore{}
			case '=':
				r.modes[7] = 66
				r.state = 0
			case '>':
				r.modes[7] = 0
				r.state = 0
			case 0x1b:
			default:
				r.state = 0
			}
		case 'c':
			if b < 0x20 && b != 0x18 && b != 0x1a && b != 0x1b || b == 0x7f {
				continue
			}
			if b == 0x1b {
				r.state, r.pendingLen, r.overflow = 'e', 0, false
				continue
			}
			if b == 0x18 || b == 0x1a {
				r.state, r.pendingLen, r.overflow = 0, 0, false
				continue
			}
			if !r.overflow {
				if r.pendingLen < len(r.pendingBuf) {
					r.pendingBuf[r.pendingLen] = b
					r.pendingLen++
				} else {
					// Preserve a valid CSI introducer so truncating mid-sequence
					// keeps the restored emulator in CSI state instead of
					// leaking raw parameter bytes as visible terminal text.
					r.overflow = true
					r.pendingBuf[0] = 0x1b
					r.pendingBuf[1] = '['
					r.pendingLen = 2
				}
			}
			if b >= 0x40 && b <= 0x7e {
				if !r.overflow {
					r.command(r.pendingBuf[:r.pendingLen])
				}
				r.state, r.pendingLen, r.overflow = 0, 0, false
			}
		case 's':
			if (b == 0x07 && r.osc) || b == 0x18 || b == 0x1a {
				r.state = 0
			} else if b == 0x1b {
				r.state = 'e'
			}
		}
	}
}

func (r *historyRestore) command(seq []byte) {
	if len(seq) < 5 || seq[0] != 0x1b || seq[1] != '[' || seq[2] != '?' {
		return
	}
	final := seq[len(seq)-1]
	if final != 'h' && final != 'l' {
		return
	}
	params := seq[3 : len(seq)-1]
	for len(params) > 0 {
		seg := params
		if sep := bytes.IndexByte(params, ';'); sep >= 0 {
			seg = params[:sep]
			params = params[sep+1:]
		} else {
			params = nil
		}
		if len(seg) == 0 {
			continue
		}
		n := 0
		valid := true
		for _, c := range seg {
			if c < '0' || c > '9' || n > 10000 {
				valid = false
				break
			}
			n = n*10 + int(c-'0')
		}
		if !valid {
			continue
		}
		slot := -1
		switch n {
		case 47, 1047, 1049:
			slot = 0
		case 9, 1000, 1002, 1003:
			slot = 1
		case 1006, 1016:
			slot = 2
		case 1004:
			slot = 3
		case 2004:
			slot = 4
		case 1:
			slot = 5
		case 6:
			slot = 6
		case 66:
			slot = 7
		}
		if slot >= 0 {
			if final == 'h' {
				r.modes[slot] = n
			} else {
				r.modes[slot] = 0
			}
		}
	}
}

func (r *historyRestore) bytes() []byte {
	var out strings.Builder
	for _, n := range r.modes {
		if n != 0 {
			out.WriteString("\x1b[?" + strconv.Itoa(n) + "h")
		}
	}
	switch r.state {
	case 'e':
		out.WriteByte(0x1b)
	case 'c':
		out.Write(r.pendingBuf[:r.pendingLen])
	case 's':
		if r.osc {
			out.WriteString("\x1b]")
		} else {
			out.WriteString("\x1bP")
		} // discard an incomplete control string safely
	}
	return []byte(out.String())
}
