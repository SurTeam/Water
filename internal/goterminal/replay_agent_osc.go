package goterminal

import (
	"bytes"
	"strconv"
	"strings"
)

const (
	maxAgentOSCPayloadBytes = 3072
	maxAgentOSCMessageBytes = 2732
	maxAgentOSCBufferBytes  = maxAgentOSCPayloadBytes + 8 // "7501;" + payload
)

// replayAgentOSC tracks the latest finite OSC 9;4 progress and OSC 7501 root
// program status evicted from raw replay, mirroring govt's validation rules.
type replayAgentOSC struct {
	progress      string
	programStatus string

	state    byte
	buf      []byte
	overflow bool
}

func (o *replayAgentOSC) size() int {
	return len(o.progress) + len(o.programStatus)
}

func (o *replayAgentOSC) prefix() string {
	return o.progress + o.programStatus
}

func (o *replayAgentOSC) observeRIS() {
	o.programStatus = ""
	if o.progress != "" {
		o.progress = "\x1b]9;4;0\x1b\\"
	}
}

func (o *replayAgentOSC) observeSpan(span []byte) {
	if bytes.Equal(span, []byte("\x1bc")) {
		o.observeRIS()
		return
	}
	if len(span) < 4 || span[0] != 0x1b || span[1] != ']' {
		return
	}
	var body []byte
	switch {
	case span[len(span)-1] == 0x07:
		body = span[2 : len(span)-1]
	case len(span) >= 5 && span[len(span)-2] == 0x1b && span[len(span)-1] == '\\':
		body = span[2 : len(span)-2]
	default:
		return
	}
	o.observeOSCPayload(body)
}

func (o *replayAgentOSC) observeBytes(data []byte) {
	for i := 0; i < len(data); i++ {
		b := data[i]
		switch o.state {
		case 0:
			idx := bytes.IndexByte(data[i:], 0x1b)
			if idx < 0 {
				return
			}
			i += idx
			o.state = 'e'
		case 'e':
			switch b {
			case ']':
				o.state = 'o'
				o.buf = o.buf[:0]
				o.overflow = false
			case 'c':
				o.observeRIS()
				o.state = 0
			case 0x1b:
			default:
				o.state = 0
			}
		case 'o':
			switch b {
			case 0x07:
				if !o.overflow {
					o.observeOSCPayload(o.buf)
				}
				o.buf = o.buf[:0]
				o.overflow = false
				o.state = 0
			case 0x1b:
				o.state = 's'
			case 0x18, 0x1a:
				o.buf = o.buf[:0]
				o.overflow = false
				o.state = 0
			default:
				if !o.overflow {
					if len(o.buf) < maxAgentOSCBufferBytes {
						o.buf = append(o.buf, b)
					} else {
						o.overflow = true
						o.buf = o.buf[:0]
					}
				}
			}
		case 's':
			switch b {
			case '\\':
				if !o.overflow {
					o.observeOSCPayload(o.buf)
				}
				o.buf = o.buf[:0]
				o.overflow = false
				o.state = 0
			case ']':
				o.buf = o.buf[:0]
				o.overflow = false
				o.state = 'o'
			case 'c':
				o.observeRIS()
				o.buf = o.buf[:0]
				o.overflow = false
				o.state = 0
			case 0x1b:
				o.buf = o.buf[:0]
				o.overflow = false
				o.state = 'e'
			default:
				o.buf = o.buf[:0]
				o.overflow = false
				o.state = 0
			}
		}
	}
}

func (o *replayAgentOSC) observeOSCPayload(body []byte) {
	if bytes.HasPrefix(body, []byte("9;")) {
		o.observeProgress(string(body[2:]))
		return
	}
	if bytes.HasPrefix(body, []byte("7501;")) {
		o.observeProgramStatus(string(body[5:]))
	}
}

func (o *replayAgentOSC) observeProgress(data string) {
	if len(data) > 64 {
		return
	}
	fields := strings.Split(data, ";")
	if len(fields) < 2 || len(fields) > 3 || fields[0] != "4" || len(fields[1]) != 1 || fields[1][0] < '0' || fields[1][0] > '4' {
		return
	}
	if len(fields) == 3 {
		if fields[2] == "" || strings.IndexFunc(fields[2], func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
			return
		}
		if _, err := strconv.ParseUint(fields[2], 10, 32); err != nil {
			return
		}
	}
	o.progress = "\x1b]9;4;" + fields[1] + "\x1b\\"
}

func (o *replayAgentOSC) observeProgramStatus(data string) {
	if data == "?" || len(data) > maxAgentOSCPayloadBytes {
		return
	}
	var state, app, kind string
	seen := make(map[string]bool, 4)
	for _, pair := range strings.Split(data, ":") {
		key, value, ok := strings.Cut(pair, "=")
		if !ok || seen[key] {
			return
		}
		seen[key] = true
		switch key {
		case "state":
			switch value {
			case "idle", "working", "blocked", "done", "error", "clear":
				state = value
			default:
				return
			}
		case "app":
			if len(value) == 0 || len(value) > 32 {
				return
			}
			for _, c := range []byte(value) {
				if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '+' || c == '-') {
					return
				}
			}
			app = value
		case "kind":
			if value != "permission" && value != "question" && value != "auth" {
				return
			}
			kind = value
		case "msg":
			if len(value) > maxAgentOSCMessageBytes {
				return
			}
			for _, c := range []byte(value) {
				if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '+' || c == '/' || c == '=') {
					return
				}
			}
		default:
			return
		}
	}
	if state == "" || kind != "" && state != "blocked" {
		return
	}
	if state == "clear" {
		o.programStatus = ""
		o.progress = ""
		return
	}
	if app != "" {
		o.programStatus = "\x1b]7501;state=" + state + ":app=" + app + "\x1b\\"
	} else {
		o.programStatus = "\x1b]7501;state=" + state + "\x1b\\"
	}
}
