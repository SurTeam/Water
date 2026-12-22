package gobridge

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"strings"
	"testing"
)

type failingBridgeWriter struct {
	buf       bytes.Buffer
	maxChunk  int
	remaining int
	zero      bool
}

func (w *failingBridgeWriter) Write(p []byte) (int, error) {
	if w.zero {
		return 0, nil
	}
	if w.remaining >= 0 {
		if w.remaining == 0 {
			return 0, errors.New("write failed")
		}
		if len(p) > w.remaining {
			p = p[:w.remaining]
		}
		w.remaining -= len(p)
	}
	if w.maxChunk > 0 && len(p) > w.maxChunk {
		p = p[:w.maxChunk]
	}
	return w.buf.Write(p)
}

// Exhaustively verify gobridge's 8 KiB preamble bound, strict post-start frame
// rejection, base64/BlockSize framing boundaries (including 32769 bytes which
// shares base64 encoded length 43692 with 32768), and encode/decode fidelity.
func TestStdioBridgeFramingProof(t *testing.T) {
	frame := func(data []byte) string {
		return framePrefix + base64.StdEncoding.EncodeToString(data) + "\n"
	}
	payload := []byte("bridge-payload\x00\xff\x1b[31m")
	valid := frame(payload)

	// 1. Preamble boundary: exact total bytes (including '\n') up to 8192 MUST
	// succeed; 8193 or more MUST fail with a non-EOF error.
	for _, total := range []int{0, 1, 2, 100, 4096, 8191, 8192} {
		var preamble string
		if total > 0 {
			preamble = strings.Repeat("p", total-1) + "\n"
		}
		var out bytes.Buffer
		if err := decode(&out, strings.NewReader(preamble+valid)); err != io.EOF || !bytes.Equal(out.Bytes(), payload) {
			t.Fatalf("preamble=%d failed: out=%q err=%v", total, out.Bytes(), err)
		}
	}
	// Multi-line preamble summing to exact 8192 vs 8193.
	line64 := strings.Repeat("a", 63) + "\n" // 64 bytes per line
	exact8192 := strings.Repeat(line64, 128) // 128 * 64 = 8192
	var out bytes.Buffer
	if err := decode(&out, strings.NewReader(exact8192+valid)); err != io.EOF || !bytes.Equal(out.Bytes(), payload) {
		t.Fatalf("multi-line 8192 preamble failed: err=%v", err)
	}
	for _, bad := range []string{
		strings.Repeat("x", 8192) + "\n" + valid, // 8193 bytes single line
		exact8192 + "\n" + valid,                 // 8193 bytes multi-line
	} {
		err := decode(io.Discard, strings.NewReader(bad))
		if err == nil || errors.Is(err, io.EOF) {
			t.Fatalf("accepted >8KiB preamble: err=%v", err)
		}
	}

	// 2. Post-start corruption: after any valid frame, ANY non-prefixed line
	// (including empty line or truncated prefix) MUST fail with a non-EOF error.
	for _, trailing := range []string{"\n", " \n", "bad frame\n", "WATER_SSH_1\n", "WATER_SSH_2 " + base64.StdEncoding.EncodeToString(payload) + "\n"} {
		err := decode(io.Discard, strings.NewReader(valid+trailing))
		if err == nil || errors.Is(err, io.EOF) {
			t.Fatalf("accepted post-start corruption %q: err=%v", trailing, err)
		}
	}

	// 3. Invalid base64 & BlockSize boundary with framePrefix present.
	// Note: BlockSize (32768) and BlockSize+1 (32769) both encode to 43692 bytes
	// of base64, so BlockSize+1 passes bufio.Scanner and exercises len(data) > BlockSize.
	for _, size := range []int{0, 1, 2, 3, 17, BlockSize - 1, BlockSize} {
		data := make([]byte, size)
		for i := range data {
			data[i] = byte((i*31 + 7) & 0xff)
		}
		var dst bytes.Buffer
		if err := decode(&dst, strings.NewReader(frame(data))); err != io.EOF || !bytes.Equal(dst.Bytes(), data) {
			t.Fatalf("valid frame size=%d failed: got=%d err=%v", size, dst.Len(), err)
		}
	}
	for _, bad := range []string{
		framePrefix + "not base64!\n",
		framePrefix + "===\n",
		frame(make([]byte, BlockSize+1)),
		frame(make([]byte, BlockSize+2)),
		frame(make([]byte, BlockSize+100)),
	} {
		err := decode(io.Discard, strings.NewReader(bad))
		if err == nil || errors.Is(err, io.EOF) {
			t.Fatalf("accepted invalid/oversized frame (len=%d): err=%v", len(bad), err)
		}
	}

	// 4. Short-write completion, zero-progress io.ErrShortWrite, and writer error propagation.
	sw := &failingBridgeWriter{maxChunk: 7, remaining: -1}
	if err := decode(sw, strings.NewReader(valid)); err != io.EOF || !bytes.Equal(sw.buf.Bytes(), payload) {
		t.Fatalf("short writer mismatch: out=%q err=%v", sw.buf.Bytes(), err)
	}
	if err := decode(&failingBridgeWriter{zero: true, remaining: -1}, strings.NewReader(valid)); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("zero writer: got %v want ErrShortWrite", err)
	}
	if err := decode(&failingBridgeWriter{remaining: 3}, strings.NewReader(valid)); err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("failing writer ignored: %v", err)
	}

	// 5. Encode -> Decode round-trip across boundary payload sizes.
	for _, size := range []int{0, 1, 17, BlockSize - 1, BlockSize, BlockSize + 1, 2*BlockSize + 13} {
		src := make([]byte, size)
		for i := range src {
			src[i] = byte((i*13 + 5) & 0xff)
		}
		var wire bytes.Buffer
		if err := encode(&wire, bytes.NewReader(src)); err != io.EOF {
			t.Fatalf("encode size=%d err=%v", size, err)
		}
		var decoded bytes.Buffer
		if err := decode(&decoded, &wire); err != io.EOF || !bytes.Equal(decoded.Bytes(), src) {
			t.Fatalf("encode->decode size=%d mismatch: got=%d err=%v", size, decoded.Len(), err)
		}
	}
}
