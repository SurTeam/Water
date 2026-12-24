package goagent

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

const (
	maxJSONLLineBytes  = 16 * 1024 * 1024
	maxStderrRingBytes = 64 * 1024
	shutdownGrace      = 2 * time.Second
)

// jsonlProcess wraps a long-lived child process communicating via strict
// LF-delimited JSON records on stdin/stdout with bounded stderr capture.
type jsonlProcess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader

	writeMu sync.Mutex
	stderr  *boundedBuffer

	done      chan struct{}
	waitErr   error
	closeOnce sync.Once
}

func startJSONLProcess(binary string, args []string, cwd string, env []string) (*jsonlProcess, error) {
	cmd := exec.Command(binary, args...)
	if cwd != "" {
		cmd.Dir = cwd
	}
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	stderrBuf := newBoundedBuffer(maxStderrRingBytes)
	cmd.Stderr = stderrBuf

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", binary, err)
	}

	p := &jsonlProcess{
		cmd:    cmd,
		stdin:  stdin,
		stdout: bufio.NewReaderSize(stdout, 64*1024),
		stderr: stderrBuf,
		done:   make(chan struct{}),
	}
	go func() {
		p.waitErr = cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

// writeRecord marshals v as a single-line JSON record terminated with LF.
func (p *jsonlProcess) writeRecord(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_, err = p.stdin.Write(data)
	return err
}

// readRecord reads one strict LF-delimited JSON line (stripping optional CR).
// Unlike generic line scanners, it never splits on Unicode U+2028/U+2029.
func (p *jsonlProcess) readRecord() ([]byte, error) {
	for {
		line, err := p.stdout.ReadBytes('\n')
		if len(line) > maxJSONLLineBytes {
			return nil, fmt.Errorf("jsonl record exceeded %d bytes", maxJSONLLineBytes)
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			return trimmed, nil
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil, io.EOF
			}
			return nil, err
		}
	}
}

func (p *jsonlProcess) stderrText() string {
	return p.stderr.String()
}

func (p *jsonlProcess) signalInterrupt() error {
	if p.cmd == nil || p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Signal(os.Interrupt)
}

func (p *jsonlProcess) closeGracefully() error {
	var closeErr error
	p.closeOnce.Do(func() {
		p.writeMu.Lock()
		_ = p.stdin.Close()
		p.writeMu.Unlock()

		select {
		case <-p.done:
			closeErr = p.waitErr
			return
		case <-time.After(shutdownGrace):
		}

		if p.cmd.Process != nil {
			_ = p.cmd.Process.Signal(syscall.SIGTERM)
		}
		select {
		case <-p.done:
			closeErr = p.waitErr
			return
		case <-time.After(shutdownGrace):
		}

		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		<-p.done
		closeErr = p.waitErr
	})
	return closeErr
}

type boundedBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func newBoundedBuffer(max int) *boundedBuffer {
	return &boundedBuffer{max: max}
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(p) >= b.max {
		b.buf = append(b.buf[:0], p[len(p)-b.max:]...)
		return len(p), nil
	}
	if len(b.buf)+len(p) > b.max {
		overflow := len(b.buf) + len(p) - b.max
		b.buf = append(b.buf[overflow:], p...)
	} else {
		b.buf = append(b.buf, p...)
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}
