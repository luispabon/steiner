package sandbox

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestParseSelftestAttestFrame(t *testing.T) {
	token := enforcementTestToken
	tests := []struct {
		name    string
		line    string
		token   string
		want    string
		wantErr string
	}{
		{
			name:  "valid",
			line:  enforcementTestFrame(token),
			token: token,
			want:  enforcementTestIdentity,
		},
		{
			name:    "foreign token",
			line:    enforcementTestFrame(strings.Repeat("0", selftestTokenLength)),
			token:   token,
			wantErr: "not this launch's token",
		},
		{
			name:    "no file field",
			line:    selftestAttestFramePrefix + token,
			token:   token,
			wantErr: "no file field",
		},
		{
			name:    "empty identity",
			line:    selftestAttestFramePrefix + token + selftestAttestFileField,
			token:   token,
			wantErr: "malformed",
		},
		{
			name:    "identity with a space",
			line:    selftestAttestFramePrefix + token + selftestAttestFileField + "0badc0de two",
			token:   token,
			wantErr: "malformed",
		},
		{
			name:    "diagnostic line",
			line:    "steiner sandbox-launch: refused",
			token:   token,
			wantErr: "does not start with",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseSelftestAttestFrame(tc.line, tc.token)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("parseSelftestAttestFrame() error = %v, want text %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseSelftestAttestFrame() error = %v", err)
			}
			if got != tc.want {
				t.Fatalf("parseSelftestAttestFrame() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSelftestAttestWriter(t *testing.T) {
	token := enforcementTestToken
	frame := enforcementTestFrame(token)
	tests := []struct {
		name       string
		writes     []string
		wantFrames []string
		wantDiag   string
		wantErr    string
	}{
		{
			name:       "diagnostics then frame",
			writes:     []string{"launcher: starting\n", frame + "\n", "trailing noise\n"},
			wantFrames: []string{frame},
			wantDiag:   "launcher: starting\ntrailing noise\n",
		},
		{
			name:       "frame split across writes",
			writes:     []string{frame[:9], frame[9:30], frame[30:] + "\n"},
			wantFrames: []string{frame},
		},
		{
			name:     "frame without newline is not accepted",
			writes:   []string{frame},
			wantDiag: "",
		},
		{
			name:       "second frame is a protocol error",
			writes:     []string{frame + "\n", frame + "\n"},
			wantFrames: []string{frame},
			wantErr:    "more than one",
		},
		{
			name:       "overlong diagnostic with a frame-shaped suffix is not accepted",
			writes:     []string{strings.Repeat("d", selftestAttestLineLimit) + frame[:10], frame[10:] + "\n", frame + "\n"},
			wantFrames: []string{frame},
			wantDiag:   strings.Repeat("d", selftestAttestLineLimit) + frame + "\n",
		},
		{
			name:       "frame on the next actual line after an overlong diagnostic",
			writes:     []string{strings.Repeat("d", selftestAttestLineLimit+5) + "\n", frame + "\n"},
			wantFrames: []string{frame},
			wantDiag:   strings.Repeat("d", selftestAttestLineLimit+5) + "\n",
		},
		{
			name:     "overlong line is drained as diagnostics",
			writes:   []string{strings.Repeat("d", selftestAttestLineLimit+40) + "\n"},
			wantDiag: strings.Repeat("d", selftestAttestLineLimit+40) + "\n",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			diag := &selftestBuffer{limit: 1024}
			var frames []string
			writer := &selftestAttestWriter{diag: diag, accept: func(f string) error {
				frames = append(frames, f)
				return nil
			}}
			for _, chunk := range tc.writes {
				n, err := writer.Write([]byte(chunk))
				if err != nil || n != len(chunk) {
					t.Fatalf("Write(%q) = %d, %v; the fixture stream must always drain", chunk, n, err)
				}
			}
			if len(frames) != len(tc.wantFrames) {
				t.Fatalf("frames = %q, want %q", frames, tc.wantFrames)
			}
			for i := range frames {
				if frames[i] != tc.wantFrames[i] {
					t.Fatalf("frame %d = %q, want %q", i, frames[i], tc.wantFrames[i])
				}
			}
			if got := diag.String(); got != tc.wantDiag {
				t.Fatalf("diagnostics = %q, want %q", got, tc.wantDiag)
			}
			if tc.wantErr != "" {
				if writer.err == nil || !strings.Contains(writer.err.Error(), tc.wantErr) {
					t.Fatalf("writer error = %v, want text %q", writer.err, tc.wantErr)
				}
			} else if writer.err != nil {
				t.Fatalf("writer error = %v, want none", writer.err)
			}
		})
	}
}

func TestSelftestAttestWriter_RepeatedFramesRecordOnce(t *testing.T) {
	frame := enforcementTestFrame(enforcementTestToken)
	diag := &selftestBuffer{limit: 1024}
	frames := 0
	writer := &selftestAttestWriter{diag: diag, accept: func(string) error {
		frames++
		return nil
	}}
	for range 100 {
		if _, err := writer.Write([]byte(frame + "\n")); err != nil {
			t.Fatalf("Write() error = %v", err)
		}
	}
	if frames != 1 {
		t.Fatalf("accepted frames = %d, want exactly the first", frames)
	}
	if writer.err == nil || strings.Count(writer.err.Error(), "more than one") != 1 {
		t.Fatalf("error = %v, want the duplicate frame recorded once", writer.err)
	}
	first := writer.err.Error()
	if _, err := writer.Write([]byte(frame + "\n")); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if writer.err.Error() != first {
		t.Fatalf("error = %v after another frame, want the same record %q", writer.err, first)
	}
	if diag.String() != "" {
		t.Fatalf("diagnostics = %q, want protocol lines excluded", diag.String())
	}
}

func TestSelftestAwaitAck(t *testing.T) {
	withDeadline := func(t *testing.T, d time.Duration) {
		t.Helper()
		previous := selftestAckDeadline
		selftestAckDeadline = d
		t.Cleanup(func() { selftestAckDeadline = previous })
	}

	t.Run("acknowledged", func(t *testing.T) {
		if err := selftestAwaitAck(strings.NewReader(string(selftestAckByte))); err != nil {
			t.Fatalf("selftestAwaitAck() error = %v", err)
		}
	})
	t.Run("closed stdin", func(t *testing.T) {
		err := selftestAwaitAck(strings.NewReader(""))
		if err == nil || !strings.Contains(err.Error(), "read acknowledgment") {
			t.Fatalf("selftestAwaitAck() error = %v, want the closed-stream failure", err)
		}
	})
	t.Run("wrong byte", func(t *testing.T) {
		err := selftestAwaitAck(strings.NewReader("0"))
		if err == nil || !strings.Contains(err.Error(), "not the expected") {
			t.Fatalf("selftestAwaitAck() error = %v, want the wrong-byte failure", err)
		}
	})
	t.Run("no stdin", func(t *testing.T) {
		if err := selftestAwaitAck(nil); err == nil {
			t.Fatal("selftestAwaitAck(nil) = nil, want a failure")
		}
	})
	t.Run("deadline expires", func(t *testing.T) {
		withDeadline(t, 10*time.Millisecond)
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("os.Pipe() error = %v", err)
		}
		t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
		err = selftestAwaitAck(r)
		if err == nil || !strings.Contains(err.Error(), "no acknowledgment") {
			t.Fatalf("selftestAwaitAck() error = %v, want the deadline failure", err)
		}
	})
}
