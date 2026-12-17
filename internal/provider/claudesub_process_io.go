package provider

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sync"
)

// claudeSubStderrTail is a bounded writer that keeps only the last max bytes.
type claudeSubStderrTail struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func newClaudeSubStderrTail(max int) *claudeSubStderrTail {
	return &claudeSubStderrTail{max: max}
}

func (t *claudeSubStderrTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(p) >= t.max {
		t.buf = append(t.buf[:0], p[len(p)-t.max:]...)
		return len(p), nil
	}
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = append(t.buf[:0], t.buf[len(t.buf)-t.max:]...)
	}
	return len(p), nil
}

func (t *claudeSubStderrTail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// readStdout scans JSON lines from the CLI and forwards decoded envelopes. It
// exits on EOF, on the reader stop signal, or when the owned read handle is
// closed by a forced shutdown. A scan failure requests coordinator shutdown
// rather than killing anything itself.
func (p *claudeSubProcess) readStdout() {
	defer func() {
		if p.recorder != nil {
			if err := p.recorder.close(); err != nil {
				cause := fmt.Errorf("close claude CLI stdout recorder: %w", err)
				p.errMu.Lock()
				if p.scanErr == nil {
					p.scanErr = cause
				}
				cause = p.scanErr
				p.errMu.Unlock()
				p.startShutdown(cause)
			}
		}
		p.readerFinished()
	}()
	scanner := bufio.NewScanner(p.stdout)
	scanner.Buffer(nil, claudeSubScannerMaxBytes)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		raw := make([]byte, len(line))
		copy(raw, line)
		if p.recorder != nil {
			if err := p.recorder.writeLine(raw); err != nil {
				cause := fmt.Errorf("record claude CLI stdout: %w", err)
				p.errMu.Lock()
				if p.scanErr == nil {
					p.scanErr = cause
				}
				cause = p.scanErr
				p.errMu.Unlock()
				p.startShutdown(cause)
				return
			}
		}

		decoded := bytes.TrimSpace(raw)

		var env struct {
			Type      string `json:"type"`
			Subtype   string `json:"subtype"`
			UUID      string `json:"uuid"`
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(decoded, &env); err != nil {
			continue // not a decodable envelope; ignore the line
		}
		ev := claudeSubEvent{Type: env.Type, Subtype: env.Subtype, UUID: env.UUID, SessionID: env.SessionID, Raw: json.RawMessage(decoded)}
		select {
		case p.events <- ev:
		case <-p.stopping:
			return
		}
	}
	err := scanner.Err()
	if err == nil || p.stoppingClosed() {
		return // clean EOF, or our own forced handle close
	}
	p.errMu.Lock()
	if p.scanErr == nil {
		p.scanErr = fmt.Errorf("read claude CLI stdout: %w", err)
	}
	cause := p.scanErr
	p.errMu.Unlock()
	p.startShutdown(cause)
}

func (p *claudeSubProcess) stoppingClosed() bool {
	select {
	case <-p.stopping:
		return true
	default:
		return false
	}
}

// drainStderr copies stderr into the bounded tail so the exit error can carry
// the CLI's last words.
func (p *claudeSubProcess) drainStderr() {
	defer p.readerFinished()
	_, _ = io.Copy(p.stderrTail, p.stderr)
}

func (p *claudeSubProcess) readerFinished() {
	if p.readersLeft.Add(-1) == 0 {
		close(p.readersDone)
	}
}

// writeLoop drains the outbound queue to stdin. A pipe-write failure requests
// coordinator shutdown rather than killing anything itself.
func (p *claudeSubProcess) writeLoop() {
	defer close(p.writerDone)
	for {
		p.sendMu.Lock()
		for len(p.sendQueue) == 0 && !p.sendClosed {
			p.sendCond.Wait()
		}
		if len(p.sendQueue) == 0 {
			p.sendMu.Unlock()
			return
		}
		buf := p.sendQueue[0]
		p.sendQueue = p.sendQueue[1:]
		p.sendMu.Unlock()

		if _, err := p.stdin.Write(buf); err != nil {
			if p.stoppingClosed() {
				return // our own forced stdin close, not a real failure
			}
			p.errMu.Lock()
			if p.writeErr == nil {
				p.writeErr = fmt.Errorf("write to claude CLI stdin: %w", err)
			}
			cause := p.writeErr
			p.errMu.Unlock()
			p.startShutdown(cause)
			return
		}
	}
}
